package web

import (
	"context"
	"strings"
	"time"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
)

// The steps a change passes through on its way to the cluster (WEB-24), in
// the order they can come.
const (
	// StepCommit: flux-retro wrote the commit and pushed it. Its parts are
	// StepClone, StepEdit and StepPush (GIT-20).
	StepCommit = "commit"
	StepClone  = "clone"
	StepEdit   = "edit"
	StepPush   = "push"
	// StepFetch: the GitRepository the workload is applied from holds the
	// commit.
	StepFetch = "fetch"
	// StepApply: the workload's Kustomization applied the commit. Its parts
	// are the Kustomizations it waits for, and itself.
	StepApply = "apply"
	// StepScan: Flux listed the tags of the image or chart.
	StepScan = "scan"
	// StepSelect: the policy chose a version.
	StepSelect = "select"
	// StepWrite: Flux's automation wrote that version to Git.
	StepWrite = "write"
	// StepRollout: the version runs. Its parts are the objects that have to
	// take it up.
	StepRollout = "rollout"
)

const (
	// NoteBefore: the step was done before the change was made, so the
	// change did not wait for it.
	NoteBefore = "before"
	// NoteNothing: there was nothing to do: Git already has the version.
	NoteNothing = "nothing"
	// NoteNextRun: a CronJob holds the version, and its next run uses it.
	// No run is waited for (WEB-28).
	NoteNextRun = "next-run"
	// NoteManual: the object holds the version and replaces no pod by
	// itself: its pods take the version when someone deletes them (WEB-28).
	NoteManual = "manual"

	// TrailLive: everything the change set in motion was seen to finish.
	TrailLive = "live"
	// TrailUnseen: flux-retro stopped watching before that.
	TrailUnseen     = "unseen"
	TrailFailed     = "failed"
	TrailSuperseded = "superseded"

	// A finished trail is kept this long, in memory.
	trailKeep = time.Hour
	trailTick = time.Second
)

// TrailStep is one step of a change, with when it began and ended.
type TrailStep struct {
	ID string `json:"id"`
	// Of names the object the step is about, as "Kind namespace/name".
	Of string `json:"of,omitempty"`
	// Commit is the commit the step is about: the one fetched, applied or
	// written.
	Commit string     `json:"commit,omitempty"`
	Start  time.Time  `json:"start"`
	End    *time.Time `json:"end,omitempty"`
	// Note is NoteBefore or NoteNothing, and the step then took no time; or,
	// on a part of the rollout, NoteNextRun or NoteManual.
	Note   string      `json:"note,omitempty"`
	Detail string      `json:"detail,omitempty"`
	Steps  []TrailStep `json:"steps,omitempty"`

	// waited says a look at the step found it not done.
	waited bool
}

// Trail is how a workload's last change went, step by step (WEB-24). The
// last step is the one under way until End is set.
type Trail struct {
	Action string     `json:"action"`
	Commit string     `json:"commit"`
	Start  time.Time  `json:"start"`
	End    *time.Time `json:"end,omitempty"`
	// Outcome is empty while the change is under way, then a Trail outcome.
	Outcome string      `json:"outcome,omitempty"`
	Steps   []TrailStep `json:"steps"`
}

type queued struct{ id, commit string }

// trail is a Trail with what is needed to follow it.
type trail struct {
	Trail
	key          types.NamespacedName
	src          flux.Source
	auto         types.NamespacedName // the ImageUpdateAutomation that writes for the workload
	done         func(Workload) bool
	changedLines []string
	canary       canaryTrail
	// queue is what comes after the step under way.
	queue []queued
	// wrote says the change hands the version to Flux's automation: it is
	// live when the version the policy selects runs.
	wrote bool
	// pushedBefore is the automation's last push when the change was made.
	pushedBefore string
	// not holds "<revision> <commit>" for revisions known not to contain a
	// commit, so that the Git log is asked once.
	not map[string]bool
}

// end closes a step at the time an object reports, when that lies between
// the step's start and now. An object's own time is to the second, so one
// that is less than a second early counts as the start; an older one says
// nothing about this change, and the step ends now.
func (st *TrailStep) end(at, now time.Time) {
	e := now
	switch {
	case at.IsZero() || at.After(now):
	case !at.Before(st.Start):
		e = at
	case st.Start.Sub(at) < time.Second:
		e = st.Start
	}
	st.End = &e
}

// part returns the index of the step's part about an object, adding it.
func (st *TrailStep) part(id, of string) int {
	for i := range st.Steps {
		if st.Steps[i].Of == of {
			return i
		}
	}
	st.Steps = append(st.Steps, TrailStep{ID: id, Of: of, Start: st.Start})
	return len(st.Steps) - 1
}

func (t *Trail) clone() *Trail {
	out := *t
	out.Steps = cloneSteps(t.Steps)
	return &out
}

func cloneSteps(in []TrailStep) []TrailStep {
	if in == nil {
		return nil
	}
	out := make([]TrailStep, len(in))
	for i, s := range in {
		s.Steps = cloneSteps(s.Steps)
		out[i] = s
	}
	return out
}

// flowOf is what follows the first apply of a change to one workload. A
// marker hands the version to Flux: it scans, selects and writes. A tag set
// or taken out by the commit only has to roll out. Tracking scans and
// selects. Anything else is done once it is applied.
func flowOf(action string, e gitops.Edit) (steps []string, wrote bool) {
	for _, m := range e.Markers {
		if m.Present {
			return []string{StepScan, StepSelect, StepWrite}, true
		}
	}
	switch {
	case e.Tag != nil || len(e.Unpin) > 0:
		return []string{StepRollout}, false
	case action == "track":
		return []string{StepScan, StepSelect}, false
	}
	return nil, false
}

// startTrail begins the trail of a change that was just pushed (WEB-24).
func (s *Server) startTrail(ctx context.Context, it changeItem, action, commit string, started time.Time, took gitops.Took) {
	end := s.clock()
	if sum := started.Add(took.Fetch + took.Edit + took.Push); sum.After(end) {
		end = sum
	}
	first := TrailStep{ID: StepCommit, Commit: commit, Start: started, End: &end}
	at := started
	for _, p := range []struct {
		id string
		d  time.Duration
	}{{StepClone, took.Fetch}, {StepEdit, took.Edit}, {StepPush, took.Push}} {
		if p.d <= 0 {
			continue
		}
		e := at.Add(p.d)
		first.Steps = append(first.Steps, TrailStep{ID: p.id, Start: at, End: &e})
		at = e
	}

	src := it.sub.src
	t := &trail{
		Trail: Trail{Action: action, Commit: commit, Start: started, Steps: []TrailStep{first}},
		key:   it.sub.key(),
		src:   src,
		auto:  types.NamespacedName{Namespace: it.sub.w.Namespace(), Name: flux.AutomationName(src.GitRepository)},
		done:  it.done,
		not:   map[string]bool{},
	}
	if it.edit.Tag != nil {
		t.changedLines = []string{it.edit.Tag.Container}
	} else {
		t.changedLines = append([]string(nil), it.edit.Unpin...)
	}
	t.queue = []queued{{StepApply, commit}}
	flow, wrote := flowOf(action, it.edit)
	for _, id := range flow {
		t.queue = append(t.queue, queued{id: id})
	}
	t.wrote = wrote
	var auto autov1.ImageUpdateAutomation
	if err := s.Reader.Get(ctx, t.auto, &auto); err == nil {
		t.pushedBefore = auto.Status.LastPushCommit
	}
	// Nothing on the cluster can hold a commit that was pushed just now.
	for _, sha := range s.held(ctx, src) {
		t.not[sha+" "+commit] = true
	}
	t.open(queued{StepFetch, commit}, end)

	s.trailMu.Lock()
	defer s.trailMu.Unlock()
	if s.trails == nil {
		s.trails = map[types.NamespacedName]*trail{}
	}
	s.trails[t.key] = t
}

// open begins the next step where the last one ended.
func (t *trail) open(q queued, at time.Time) {
	st := TrailStep{ID: q.id, Commit: q.commit, Start: at}
	switch q.id {
	case StepFetch:
		st.Of = "GitRepository " + t.src.GitRepository.String()
	case StepApply:
		st.Of = "Kustomization " + t.src.Kustomization.String()
	case StepWrite:
		st.Of = "ImageUpdateAutomation " + t.auto.String()
	}
	t.Steps = append(t.Steps, st)
}

// held lists the revisions the workload's GitRepository and the
// Kustomizations on its way hold now.
func (s *Server) held(ctx context.Context, src flux.Source) []string {
	var out []string
	var gr sourcev1.GitRepository
	if err := s.Reader.Get(ctx, src.GitRepository, &gr); err == nil && gr.Status.Artifact != nil {
		out = append(out, flux.RevisionSHA(gr.Status.Artifact.Revision))
	}
	for _, l := range s.chain(ctx, src.Kustomization, src.GitRepository) {
		if sha := flux.RevisionSHA(l.ks.Status.LastAppliedRevision); sha != "" {
			out = append(out, sha)
		}
	}
	return out
}

// trailFor returns a copy of a workload's trail.
func (s *Server) trailFor(key types.NamespacedName) *Trail {
	s.trailMu.Lock()
	defer s.trailMu.Unlock()
	if t, ok := s.trails[key]; ok {
		return t.Trail.clone()
	}
	return nil
}

func (s *Server) trailsOpen() bool {
	s.trailMu.Lock()
	defer s.trailMu.Unlock()
	for _, t := range s.trails {
		if t.End == nil {
			return true
		}
	}
	return false
}

// follow moves every trail under way as far as the cluster has got, and
// forgets those that ended long ago. rows are the workloads as they are
// now; a trail whose workload is not among them waits.
func (s *Server) follow(ctx context.Context, rows []Workload) {
	now := s.clock()
	byKey := make(map[types.NamespacedName]*Workload, len(rows))
	for i := range rows {
		w := &rows[i]
		byKey[types.NamespacedName{Namespace: w.Namespace, Name: flux.WorkloadID(w.Kind, w.Name)}] = w
	}
	s.trailMu.Lock()
	defer s.trailMu.Unlock()
	for key, t := range s.trails {
		if t.End != nil {
			if now.Sub(*t.End) > trailKeep {
				delete(s.trails, key)
			}
			continue
		}
		s.advance(ctx, t, byKey[key], now)
	}
}

// watchTrails follows the trails under way while nobody is looking, so that
// a step's time is when it happened and not when the page was next loaded.
func (s *Server) watchTrails(ctx context.Context) {
	tick := time.NewTicker(trailTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !s.trailsOpen() {
				continue
			}
			rows, err := s.inventory(ctx).List(ctx, func(string, string) bool { return true })
			if err == nil {
				s.follow(ctx, rows)
			}
		}
	}
}

// advance ends the step under way if it is done, begins the next, and so
// on until one is not done. A change that has not finished after
// pendingTTL is no longer watched.
func (s *Server) advance(ctx context.Context, t *trail, row *Workload, now time.Time) {
	for t.End == nil {
		last := len(t.Steps) - 1
		if !s.check(ctx, t, &t.Steps[last], row, now) {
			t.Steps[last].waited = true
			break
		}
		ended := *t.Steps[last].End
		if len(t.queue) == 0 {
			t.End, t.Outcome = &ended, TrailLive
			return
		}
		next := t.queue[0]
		t.queue = t.queue[1:]
		t.open(next, ended)
	}
	deadlineStart := t.Start
	if t.canary.lastHeld.After(deadlineStart) {
		deadlineStart = t.canary.lastHeld
	}
	if t.End == nil && !t.canary.held && now.Sub(deadlineStart) > pendingTTL {
		t.End, t.Outcome = &now, TrailUnseen
	}
}

// check reports whether a step is done, and ends it if so.
func (s *Server) check(ctx context.Context, t *trail, st *TrailStep, row *Workload, now time.Time) bool {
	switch st.ID {
	case StepFetch:
		return s.checkFetch(ctx, t, st, now)
	case StepApply:
		return s.checkApply(ctx, t, st, now)
	case StepScan:
		return checkScan(t, st, row, now)
	case StepSelect:
		return checkSelect(t, st, row, now)
	case StepWrite:
		return s.checkWrite(ctx, t, st, row, now)
	case StepRollout:
		return s.checkRollout(ctx, t, st, row, now)
	}
	st.end(now, now)
	return true
}

// holds reports whether revision have contains commit want: it is that
// commit, or a later one of the branch.
func (s *Server) holds(ctx context.Context, t *trail, have, want string) bool {
	if have == "" || want == "" {
		return false
	}
	if have == want {
		return true
	}
	if t.not[have+" "+want] {
		return false
	}
	entries, err := s.log(ctx, t.src)
	if err != nil {
		return false
	}
	at := func(sha string) int {
		for i, e := range entries {
			if e.SHA == sha {
				return i
			}
		}
		return -1
	}
	// Newest first: have contains want when it is not after it in the list.
	h, w := at(have), at(want)
	if h >= 0 && w >= 0 && h <= w {
		return true
	}
	if h >= 0 {
		t.not[have+" "+want] = true
	}
	return false
}

func (s *Server) checkFetch(ctx context.Context, t *trail, st *TrailStep, now time.Time) bool {
	var gr sourcev1.GitRepository
	if err := s.Reader.Get(ctx, t.src.GitRepository, &gr); err != nil || gr.Status.Artifact == nil {
		return false
	}
	art := gr.Status.Artifact
	if !s.holds(ctx, t, flux.RevisionSHA(art.Revision), st.Commit) {
		return false
	}
	st.end(art.LastUpdateTime.Time, now)
	return true
}

// link is a Kustomization on a workload's way, with what it waits for.
type link struct {
	key  types.NamespacedName
	deps []types.NamespacedName
	ks   kustomizev1.Kustomization
}

// chain lists a Kustomization and everything it depends on that applies
// from the same GitRepository, dependencies first.
func (s *Server) chain(ctx context.Context, root, repo types.NamespacedName) []link {
	var out []link
	seen := map[types.NamespacedName]bool{}
	var visit func(key types.NamespacedName)
	visit = func(key types.NamespacedName) {
		if seen[key] || len(seen) >= 64 {
			return
		}
		seen[key] = true
		l := link{key: key}
		if err := s.Reader.Get(ctx, key, &l.ks); err != nil {
			return
		}
		ref := l.ks.Spec.SourceRef
		from := types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}
		if from.Namespace == "" {
			from.Namespace = key.Namespace
		}
		if ref.Kind != sourcev1.GitRepositoryKind || from != repo {
			return
		}
		for _, d := range l.ks.Spec.DependsOn {
			dep := types.NamespacedName{Namespace: d.Namespace, Name: d.Name}
			if dep.Namespace == "" {
				dep.Namespace = key.Namespace
			}
			l.deps = append(l.deps, dep)
			visit(dep)
		}
		out = append(out, l)
	}
	visit(root)
	return out
}

func readyAt(conditions []metav1.Condition) time.Time {
	for _, c := range conditions {
		if c.Type == "Ready" && c.Status == metav1.ConditionTrue {
			return c.LastTransitionTime.Time
		}
	}
	return time.Time{}
}

// checkApply follows the commit through the Kustomizations on the
// workload's way. Each is a part of the step, and begins when the last of
// what it depends on was done: Flux does not start it before.
func (s *Server) checkApply(ctx context.Context, t *trail, st *TrailStep, now time.Time) bool {
	chain := s.chain(ctx, t.src.Kustomization, t.src.GitRepository)
	if len(chain) <= 1 {
		// Nothing to wait for: the step has no parts.
		var ks kustomizev1.Kustomization
		if err := s.Reader.Get(ctx, t.src.Kustomization, &ks); err != nil ||
			!s.holds(ctx, t, flux.RevisionSHA(ks.Status.LastAppliedRevision), st.Commit) {
			return false
		}
		st.end(readyAt(ks.Status.Conditions), now)
		return true
	}
	name := func(key types.NamespacedName) string { return "Kustomization " + key.String() }
	for _, l := range chain {
		st.part(StepApply, name(l.key))
	}
	for _, l := range chain {
		p := &st.Steps[st.part(StepApply, name(l.key))]
		if p.End != nil {
			continue
		}
		// It begins where the last of what it waits for ended.
		for _, d := range l.deps {
			for i := range st.Steps {
				if dep := &st.Steps[i]; dep.Of == name(d) && dep.End != nil && dep.End.After(p.Start) {
					p.Start = *dep.End
				}
			}
		}
		if s.holds(ctx, t, flux.RevisionSHA(l.ks.Status.LastAppliedRevision), st.Commit) {
			p.end(readyAt(l.ks.Status.Conditions), now)
		}
	}
	for i := range st.Steps {
		if own := &st.Steps[i]; own.Of == st.Of && own.End != nil {
			e := *own.End
			st.End = &e
			return true
		}
	}
	return false
}

// lines are the containers of a row that Flux follows.
func lines(row *Workload) []Container {
	var out []Container
	if row == nil {
		return nil
	}
	for _, c := range row.Containers {
		if c.Selected {
			out = append(out, c)
		}
	}
	return out
}

func checkScan(t *trail, st *TrailStep, row *Workload, now time.Time) bool {
	ls := lines(row)
	if len(ls) == 0 {
		return false
	}
	var last time.Time
	for _, c := range ls {
		if c.LastScan == nil {
			return false
		}
		if c.LastScan.After(last) {
			last = *c.LastScan
		}
	}
	if t.Start.Sub(last) >= time.Second {
		// Scanned before the change was made: it did not wait for this.
		st.Note = NoteBefore
		e := st.Start
		st.End = &e
		return true
	}
	st.end(last, now)
	return true
}

func checkSelect(t *trail, st *TrailStep, row *Workload, now time.Time) bool {
	ls := lines(row)
	if len(ls) == 0 {
		return false
	}
	for _, c := range ls {
		if c.Latest == "" {
			return false
		}
	}
	// A policy that had its answer when the scan was already old was there
	// before the change too.
	if prev := t.Steps[len(t.Steps)-2]; prev.Note == NoteBefore && !st.waited {
		st.Note = NoteBefore
		e := st.Start
		st.End = &e
		return true
	}
	st.end(now, now)
	return true
}

// current reports whether the row runs what its policies select.
func current(row *Workload) bool {
	ls := lines(row)
	for _, c := range ls {
		if c.Latest == "" || c.Tag != c.Latest {
			return false
		}
	}
	return len(ls) > 0
}

// checkWrite waits for the automation's next push. Where Git already has
// the version the policy selects there is none to wait for, and the change
// is done.
func (s *Server) checkWrite(ctx context.Context, t *trail, st *TrailStep, row *Workload, now time.Time) bool {
	var auto autov1.ImageUpdateAutomation
	if err := s.Reader.Get(ctx, t.auto, &auto); err == nil {
		as := auto.Status
		if as.LastPushCommit != "" && as.LastPushCommit != t.pushedBefore && as.LastPushTime != nil &&
			!as.LastPushTime.Time.Before(t.Start.Truncate(time.Second)) {
			st.Commit = as.LastPushCommit
			st.end(as.LastPushTime.Time, now)
			// What holds the first commit and nothing newer does not hold this one.
			for _, sha := range s.held(ctx, t.src) {
				if sha == t.Commit {
					t.not[sha+" "+st.Commit] = true
				}
			}
			t.queue = []queued{{StepFetch, st.Commit}, {StepApply, st.Commit}, {id: StepRollout}}
			return true
		}
	}
	if row != nil && t.done(*row) && current(row) {
		// Current at the first look: there was nothing to write. Current
		// after a wait: something wrote it, and the automation did not say.
		if !st.waited {
			st.Note = NoteNothing
		}
		st.end(now, now)
		t.queue = nil
		reader := s.APIReader
		if reader == nil {
			reader = s.Reader
		}
		key := types.NamespacedName{Namespace: row.Namespace, Name: row.Name}
		if c, err := canaryFor(ctx, reader, row.Kind, key); c != nil || err != nil {
			t.queue = []queued{{id: StepRollout}}
		}
		return true
	}
	return false
}

// checkRollout waits for the version to run: for the objects that take it
// up, each a part of the step, and for the row to show it.
func (s *Server) checkRollout(ctx context.Context, t *trail, st *TrailStep, row *Workload, now time.Time) bool {
	if row == nil {
		return false
	}
	since := t.Start.Truncate(time.Second)
	canaryPromoted := false
	t.canary.held = false
	upgraded := func(key types.NamespacedName, version string) {
		p := &st.Steps[st.part(StepRollout, "HelmRelease "+key.String())]
		var hr helmv2.HelmRelease
		if p.End != nil || s.Reader.Get(ctx, key, &hr) != nil || len(hr.Status.History) == 0 {
			return
		}
		h := hr.Status.History[0]
		if h.Status != "deployed" || h.LastDeployed.Time.Before(since) {
			return
		}
		// A chart from an OCIRepository is recorded as <version>+<digest>.
		if version != "" && h.ChartVersion != version && !strings.HasPrefix(h.ChartVersion, version+"+") {
			return
		}
		if version == "" && hr.Status.ObservedGeneration != hr.Generation {
			return
		}
		// lastDeployed is when Helm began. The release turns Ready when the
		// upgrade is over, its wait for the pods included: that is the end.
		done := readyAt(hr.Status.Conditions)
		if done.IsZero() {
			return
		}
		p.end(done, now)
	}
	switch row.Kind {
	case flux.KindChart:
		if len(row.Containers) == 0 {
			break
		}
		version := row.Containers[0].Tag
		key := types.NamespacedName{Namespace: row.Namespace, Name: row.Name}
		p := &st.Steps[st.part(StepRollout, "OCIRepository "+key.String())]
		var repo sourcev1.OCIRepository
		if p.End == nil && s.Reader.Get(ctx, key, &repo) == nil && repo.Status.Artifact != nil {
			if v, _, _ := strings.Cut(repo.Status.Artifact.Revision, "@"); v == version {
				p.end(repo.Status.Artifact.LastUpdateTime.Time, now)
			}
		}
		for _, user := range row.UsedBy {
			if ns, name, ok := strings.Cut(user, "/"); ok {
				upgraded(types.NamespacedName{Namespace: ns, Name: name}, version)
			}
		}
	case flux.KindDeployment, flux.KindStatefulSet, flux.KindDaemonSet, flux.KindCronJob:
		// A workload that was rolled out before the change still says so
		// until something changes it. It is looked at once it runs what was
		// asked for, and after the release that renders it has upgraded.
		ready := t.done(*row) && (!t.wrote || current(row))
		if ns, name, ok := strings.Cut(row.Source.HelmRelease, "/"); ok {
			release := types.NamespacedName{Namespace: ns, Name: name}
			upgraded(release, "")
			ready = ready && st.Steps[st.part(StepRollout, "HelmRelease "+release.String())].End != nil
		}
		key := types.NamespacedName{Namespace: row.Namespace, Name: row.Name}
		p := &st.Steps[st.part(StepRollout, row.Kind+" "+key.String())]
		reader := s.APIReader
		if reader == nil {
			reader = s.Reader
		}
		canary, err := canaryFor(ctx, reader, row.Kind, key)
		if err != nil {
			st.Detail = "Cannot verify Flagger promotion"
			s.Log.Error(err, "failed to read Canary for rollout", "target", key.String())
			return false
		}
		st.Detail = ""
		if canary != nil {
			// The target's template can be current while the old primary
			// still serves traffic. The target part precedes promotion.
			if p.End == nil && ready {
				p.Detail = "Flagger target holds the requested image"
				p.end(now, now)
			}
			primary := &st.Steps[st.part(StepRollout, row.Kind+" "+key.String()+"-primary")]
			canaryPromoted = s.observeCanary(ctx, t, primary, row, key, canary, ready, now)
			st.Detail = primary.Detail
			if !canaryPromoted {
				return false
			}
			p = &st.Steps[st.part(StepRollout, row.Kind+" "+key.String())]
			if p.End == nil {
				// A version already on the stable primary may be selected
				// directly (Flagger's manual rollback path).
				p.End = primary.End
			}
		} else if p.End == nil && ready {
			if wl, err := flux.GetPods(ctx, s.Reader, row.Kind, key); err == nil {
				if at, note, ok := rolledOut(wl.Object); ok {
					p.Note = note
					p.end(at, now)
				}
			}
		}
	}
	if !canaryPromoted && (!t.done(*row) || (t.wrote && !current(row))) {
		return false
	}
	end := st.Start
	for _, p := range st.Steps {
		if p.End == nil {
			return false
		}
		if p.End.After(end) {
			end = *p.End
		}
	}
	if len(st.Steps) == 0 {
		end = now
	}
	st.End = &end
	return true
}

// rolledOut reports whether a pod workload's part of the rollout is over, as
// `kubectl rollout status` would have it (WEB-28), and when Kubernetes said
// so. Only a Deployment reports that time. The note is NoteNextRun for a
// CronJob and NoteManual for an object that replaces no pod by itself: the
// part is then over as soon as the object holds the version.
func rolledOut(obj client.Object) (at time.Time, note string, done bool) {
	replicas := func(asked *int32) int32 {
		if asked != nil {
			return *asked
		}
		return 1
	}
	switch o := obj.(type) {
	case *appsv1.Deployment:
		want, ds := replicas(o.Spec.Replicas), o.Status
		if ds.ObservedGeneration < o.Generation || ds.UpdatedReplicas < want || ds.AvailableReplicas < want || ds.Replicas != ds.UpdatedReplicas {
			return time.Time{}, "", false
		}
		for _, c := range ds.Conditions {
			if c.Type == appsv1.DeploymentProgressing && c.Reason == "NewReplicaSetAvailable" {
				return c.LastUpdateTime.Time, "", true
			}
		}
		return time.Time{}, "", true
	case *appsv1.StatefulSet:
		us := o.Spec.UpdateStrategy
		if us.Type == appsv1.OnDeleteStatefulSetStrategyType ||
			(us.RollingUpdate != nil && us.RollingUpdate.Partition != nil && *us.RollingUpdate.Partition > 0) {
			return time.Time{}, NoteManual, true
		}
		ss := o.Status
		return time.Time{}, "", ss.ObservedGeneration >= o.Generation && ss.ReadyReplicas >= replicas(o.Spec.Replicas) &&
			ss.UpdateRevision == ss.CurrentRevision
	case *appsv1.DaemonSet:
		if o.Spec.UpdateStrategy.Type == appsv1.OnDeleteDaemonSetStrategyType {
			return time.Time{}, NoteManual, true
		}
		ds := o.Status
		return time.Time{}, "", ds.ObservedGeneration >= o.Generation &&
			ds.UpdatedNumberScheduled == ds.DesiredNumberScheduled && ds.NumberAvailable == ds.DesiredNumberScheduled
	case *batchv1.CronJob:
		return time.Time{}, NoteNextRun, true
	}
	return time.Time{}, "", false
}
