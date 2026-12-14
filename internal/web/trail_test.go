package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

// The helpers below play Flux's parts one at a time, each at a time of the
// test's choosing, so that a trail can be followed step by step.

// fetched: source-controller holds sha since at.
func (e *env) fetched(sha string, at time.Time) {
	e.t.Helper()
	var gr sourcev1.GitRepository
	if err := e.c.Get(context.Background(), fluxtest.GitRepositoryKey, &gr); err != nil {
		e.t.Fatal(err)
	}
	gr.Status.Artifact = &meta.Artifact{Revision: fluxtest.Revision(sha), LastUpdateTime: metav1.NewTime(at)}
	if err := e.c.Update(context.Background(), &gr); err != nil {
		e.t.Fatal(err)
	}
}

// applied: the Kustomization applied sha and has been Ready since at.
func (e *env) applied(name, sha string, at time.Time) {
	e.t.Helper()
	var ks kustomizev1.Kustomization
	key := types.NamespacedName{Namespace: fluxtest.KustomizationKey.Namespace, Name: name}
	if err := e.c.Get(context.Background(), key, &ks); err != nil {
		e.t.Fatal(err)
	}
	ks.Status.LastAppliedRevision = fluxtest.Revision(sha)
	ks.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Reason: "ReconciliationSucceeded", LastTransitionTime: metav1.NewTime(at)}}
	if err := e.c.Update(context.Background(), &ks); err != nil {
		e.t.Fatal(err)
	}
}

// live: the Deployment on the cluster is what the file in Git says.
func (e *env) live(path string) {
	e.t.Helper()
	want := fluxtest.Deployment(e.t, e.remote.File(path))
	var d appsv1.Deployment
	if err := e.c.Get(context.Background(), types.NamespacedName{Namespace: want.Namespace, Name: want.Name}, &d); err != nil {
		e.t.Fatal(err)
	}
	d.Annotations = want.Annotations
	d.Spec.Template.Spec = want.Spec.Template.Spec
	if err := e.c.Update(context.Background(), &d); err != nil {
		e.t.Fatal(err)
	}
}

// rolled: every replica of the Deployment runs its template since at.
func (e *env) rolled(name string, at time.Time) {
	e.t.Helper()
	var d appsv1.Deployment
	if err := e.c.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: name}, &d); err != nil {
		e.t.Fatal(err)
	}
	d.Status = appsv1.DeploymentStatus{
		ObservedGeneration: d.Generation, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
		Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Reason: "NewReplicaSetAvailable", LastUpdateTime: metav1.NewTime(at)}},
	}
	if err := e.c.Status().Update(context.Background(), &d); err != nil {
		e.t.Fatal(err)
	}
}

// upgraded: Helm began to deploy the chart version at began, and the release
// turned Ready at done. A zero done is a release still upgrading.
func (e *env) upgraded(key types.NamespacedName, version string, began, done time.Time) {
	e.t.Helper()
	var hr helmv2.HelmRelease
	if err := e.c.Get(context.Background(), key, &hr); err != nil {
		e.t.Fatal(err)
	}
	hr.Status.ObservedGeneration = hr.Generation
	hr.Status.History = helmv2.Snapshots{{ChartVersion: version, Status: "deployed", LastDeployed: metav1.NewTime(began)}}
	hr.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionUnknown, Reason: "Progressing", LastTransitionTime: metav1.NewTime(began)}}
	if !done.IsZero() {
		hr.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Reason: "UpgradeSucceeded", LastTransitionTime: metav1.NewTime(done)}}
	}
	if err := e.c.Update(context.Background(), &hr); err != nil {
		e.t.Fatal(err)
	}
}

// trailOf reads a workload's trail at the given time.
func (e *env) trailOf(name string, at time.Time) *Trail {
	e.t.Helper()
	e.now = at
	return e.workloads("jane")["default/"+name].Trail
}

// shape writes a trail's steps as "id[part part]" with "…" for one under
// way and "(note)" for one that took no time.
func shape(t *Trail) string {
	var one func(steps []TrailStep) []string
	one = func(steps []TrailStep) []string {
		var out []string
		for _, s := range steps {
			w := s.ID
			if s.Note != "" {
				w += "(" + s.Note + ")"
			}
			if len(s.Steps) > 0 {
				w += "[" + strings.Join(one(s.Steps), " ") + "]"
			}
			if s.End == nil {
				w += "…"
			}
			out = append(out, w)
		}
		return out
	}
	if t == nil {
		return "<none>"
	}
	return strings.Join(one(t.Steps), " ")
}

func took(s TrailStep) time.Duration {
	if s.End == nil {
		return -1
	}
	return s.End.Sub(s.Start)
}

// Spec: WEB-24 GIT-20 — a change leaves a trail: each step it went through
// on its way to the cluster, with when it began and ended.
func TestTrail(t *testing.T) {
	ctx := context.Background()
	sec := func(base time.Time, n int) time.Time { return base.Add(time.Duration(n) * time.Second) }

	t.Run("WEB-24 automating is followed through Flux's own commit to the rollout", func(t *testing.T) {
		e := newEnv(t)
		// apps waits for infra, as on a cluster with layers.
		infra := fluxtest.Kustomization("./infra", e.remote.SHA())
		infra.Name = "infra"
		if err := e.c.Create(ctx, infra); err != nil {
			t.Fatal(err)
		}
		var apps kustomizev1.Kustomization
		if err := e.c.Get(ctx, fluxtest.KustomizationKey, &apps); err != nil {
			t.Fatal(err)
		}
		apps.Spec.DependsOn = []kustomizev1.DependencyReference{{Name: "infra"}}
		if err := e.c.Update(ctx, &apps); err != nil {
			t.Fatal(err)
		}
		// The image was scanned a minute before anyone asked.
		base := e.now.Add(time.Minute).Truncate(time.Second)
		e.now = base

		if r := e.do("PUT", auto("behind"), "jane", map[string]any{"automated": true}); r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		first := e.remote.SHA()
		tr := e.trailOf("behind", base)
		if tr == nil || tr.Action != "automate" || tr.Commit != first || tr.End != nil || tr.Outcome != "" || !tr.Start.Equal(base) {
			t.Fatalf("trail = %+v", tr)
		}
		if got := shape(tr); got != "commit[clone edit push] fetch…" {
			t.Fatalf("steps = %s", got)
		}
		// GIT-20: the commit's parts follow one another and fill the step.
		commit := tr.Steps[0]
		if commit.Commit != first || took(commit) <= 0 || !commit.Steps[0].Start.Equal(base) || !commit.Steps[2].End.Equal(*commit.End) ||
			!commit.Steps[1].Start.Equal(*commit.Steps[0].End) || took(commit.Steps[2]) <= 0 {
			t.Fatalf("commit = %+v", commit)
		}
		if f := tr.Steps[1]; f.Of != "GitRepository flux-system/fleet" || f.Commit != first || !f.Start.Equal(*commit.End) {
			t.Fatalf("fetch = %+v", f)
		}

		// source-controller fetches; the step ends when the artifact says.
		e.fetched(first, sec(base, 1))
		tr = e.trailOf("behind", sec(base, 3))
		if got := shape(tr); got != "commit[clone edit push] fetch apply[apply… apply…]…" {
			t.Fatalf("steps = %s", got)
		}
		if f := tr.Steps[1]; !f.End.Equal(sec(base, 1)) {
			t.Fatalf("fetch ended %v, want the artifact's time", f.End)
		}
		ap := tr.Steps[2]
		if ap.Of != "Kustomization flux-system/apps" || ap.Steps[0].Of != "Kustomization flux-system/infra" || ap.Steps[1].Of != ap.Of {
			t.Fatalf("apply = %+v", ap)
		}

		// infra applies first; apps is not started by Flux before that.
		e.applied("infra", first, sec(base, 2))
		if got := shape(e.trailOf("behind", sec(base, 3))); !strings.HasSuffix(got, "apply[apply apply…]…") {
			t.Fatalf("steps = %s", got)
		}
		e.live("apps/behind.yaml")
		e.applied("apps", first, sec(base, 7))
		tr = e.trailOf("behind", sec(base, 8))
		// The policy and its scan were there before: those steps took no time.
		if got := shape(tr); got != "commit[clone edit push] fetch apply[apply apply] scan(before) select(before) write…" {
			t.Fatalf("steps = %s", got)
		}
		ap = tr.Steps[2]
		if took(ap) != 6*time.Second || took(ap.Steps[0]) != time.Second || took(ap.Steps[1]) != 5*time.Second || !ap.Steps[1].Start.Equal(sec(base, 2)) {
			t.Fatalf("apply took %v: infra %v, apps %v from %v", took(ap), took(ap.Steps[0]), took(ap.Steps[1]), ap.Steps[1].Start)
		}
		if took(tr.Steps[3]) != 0 || took(tr.Steps[4]) != 0 || !strings.HasPrefix(tr.Steps[5].Of, "ImageUpdateAutomation default/") {
			t.Fatalf("scan %+v, select %+v, write %+v", tr.Steps[3], tr.Steps[4], tr.Steps[5])
		}
		if w := e.workloads("jane")["default/behind"]; w.Pending != nil || !w.Automated {
			t.Fatalf("row = %+v", w)
		}

		// image-automation-controller writes the tag the policy selects.
		second := e.remote.Push("flux-retro: update images", map[string]string{
			"apps/behind.yaml": strings.Replace(e.remote.File("apps/behind.yaml"), ":6.5.0", ":6.7.1", 1),
		})
		pushed := metav1.NewTime(sec(base, 10))
		if err := e.c.Create(ctx, &autov1.ImageUpdateAutomation{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: flux.AutomationName(fluxtest.GitRepositoryKey)},
			Status:     autov1.ImageUpdateAutomationStatus{LastPushCommit: second, LastPushTime: &pushed},
		}); err != nil {
			t.Fatal(err)
		}
		tr = e.trailOf("behind", sec(base, 10))
		if got := shape(tr); !strings.HasSuffix(got, "write fetch…") {
			t.Fatalf("steps = %s", got)
		}
		if w, f := tr.Steps[5], tr.Steps[6]; w.Commit != second || took(w) != 3*time.Second || f.Commit != second {
			t.Fatalf("write = %+v, fetch = %+v", w, f)
		}

		// The same way again for that commit, and then the Deployment.
		e.fetched(second, sec(base, 11))
		e.applied("infra", second, sec(base, 12))
		e.live("apps/behind.yaml")
		e.applied("apps", second, sec(base, 17))
		tr = e.trailOf("behind", sec(base, 18))
		if got := shape(tr); !strings.HasSuffix(got, "write fetch apply[apply apply] rollout[rollout…]…") {
			t.Fatalf("steps = %s", got)
		}
		if r := tr.Steps[8]; r.Steps[0].Of != "Deployment default/behind" || tr.End != nil {
			t.Fatalf("rollout = %+v", r)
		}
		e.rolled("behind", sec(base, 20))
		tr = e.trailOf("behind", sec(base, 25))
		if got := shape(tr); !strings.HasSuffix(got, "rollout[rollout]") {
			t.Fatalf("steps = %s", got)
		}
		if tr.Outcome != TrailLive || tr.End == nil || !tr.End.Equal(sec(base, 20)) || took(tr.Steps[8]) != 3*time.Second {
			t.Fatalf("trail ended %v (%s), rollout took %v", tr.End, tr.Outcome, took(tr.Steps[8]))
		}
		// Every step begins where the one before it ended.
		for i := 1; i < len(tr.Steps); i++ {
			if !tr.Steps[i].Start.Equal(*tr.Steps[i-1].End) {
				t.Errorf("step %d (%s) starts %v, the one before ended %v", i, tr.Steps[i].ID, tr.Steps[i].Start, tr.Steps[i-1].End)
			}
		}

		// It is kept for an hour, and every viewer sees it.
		if e.now = sec(base, 3000); e.workloads("bob")["default/behind"].Trail == nil {
			t.Fatal("the trail is gone, or hidden from a viewer")
		}
		if tr := e.trailOf("behind", base.Add(2*time.Hour)); tr != nil {
			t.Fatalf("still kept: %s", shape(tr))
		}
	})

	t.Run("WEB-24 a later revision holds the commit, and a change nobody saw finish says so", func(t *testing.T) {
		e := newEnv(t)
		base := e.now.Add(time.Minute).Truncate(time.Second)
		e.now = base
		lock := func(name string) string {
			r := e.do("PUT", "/api/v1/workloads/default/"+name+"/lock", "jane", map[string]any{"locked": true, "message": "freeze"})
			if r.status != http.StatusAccepted {
				t.Fatalf("status = %d: %s", r.status, r.body)
			}
			return e.remote.SHA()
		}
		ours := lock("auto")
		// Someone else's commit lands before Flux fetches: it fetches that.
		later := e.remote.Push("someone else", map[string]string{"apps/other.yaml": "# nothing\n"})
		if later == ours {
			t.Fatal("the fixture made no commit")
		}
		e.fetched(later, sec(base, 1))
		if got := shape(e.trailOf("auto", sec(base, 2))); got != "commit[clone edit push] fetch apply…" {
			t.Fatalf("steps = %s", got)
		}
		// One Kustomization with nothing to wait for has no parts, and
		// a lock is done once it is applied.
		e.live("apps/auto.yaml")
		e.applied("apps", later, sec(base, 3))
		tr := e.trailOf("auto", sec(base, 4))
		if got := shape(tr); got != "commit[clone edit push] fetch apply" || tr.Outcome != TrailLive || !tr.End.Equal(sec(base, 3)) {
			t.Fatalf("steps = %s, outcome %q, end %v", got, tr.Outcome, tr.End)
		}

		// A revision from before the commit does not hold it, whatever its time.
		ours = lock("behind")
		e.fetched(later, sec(base, 6))
		if got := shape(e.trailOf("behind", sec(base, 7))); got != "commit[clone edit push] fetch…" {
			t.Fatalf("steps = %s", got)
		}
		// Flux never gets to it. After ten minutes flux-retro stops watching.
		tr = e.trailOf("behind", base.Add(11*time.Minute))
		if tr.Outcome != TrailUnseen || tr.End == nil || shape(tr) != "commit[clone edit push] fetch…" || tr.Commit != ours {
			t.Fatalf("outcome %q, end %v, steps %s", tr.Outcome, tr.End, shape(tr))
		}
	})

	t.Run("WEB-24 where Git already has the version there is no commit to wait for", func(t *testing.T) {
		e := newEnv(t)
		base := e.now.Add(time.Minute).Truncate(time.Second)
		e.now = base
		if r := e.do("PUT", auto("current"), "jane", map[string]any{"automated": true}); r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		sha := e.remote.SHA()
		e.fetched(sha, sec(base, 1))
		e.live("apps/current.yaml")
		e.applied("apps", sha, sec(base, 2))
		tr := e.trailOf("current", sec(base, 3))
		if got := shape(tr); got != "commit[clone edit push] fetch apply scan(before) select(before) write(nothing)" || tr.Outcome != TrailLive {
			t.Fatalf("steps = %s, outcome %q", got, tr.Outcome)
		}

		// A version that arrives after a wait was written by something,
		// though no automation said so: the step ends, and claims nothing.
		if r := e.do("PUT", auto("behind"), "jane", map[string]any{"automated": true}); r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		sha = e.remote.SHA()
		e.fetched(sha, sec(base, 4))
		e.live("apps/behind.yaml")
		e.applied("apps", sha, sec(base, 5))
		if got := shape(e.trailOf("behind", sec(base, 6))); !strings.HasSuffix(got, "select(before) write…") {
			t.Fatalf("steps = %s", got)
		}
		e.remote.Push("by hand", map[string]string{"apps/behind.yaml": strings.Replace(e.remote.File("apps/behind.yaml"), ":6.5.0", ":6.7.1", 1)})
		e.live("apps/behind.yaml")
		tr = e.trailOf("behind", sec(base, 9))
		if got := shape(tr); !strings.HasSuffix(got, "select(before) write") || tr.Outcome != TrailLive || took(tr.Steps[5]) != 4*time.Second {
			t.Fatalf("steps = %s, outcome %q, write took %v", got, tr.Outcome, took(tr.Steps[5]))
		}
	})

	t.Run("WEB-24 a chart's version is followed to the releases that install it", func(t *testing.T) {
		e := newChartEnv(t, podinfoChart(`tag: "6.5.0"`))
		base := e.now.Add(time.Minute).Truncate(time.Second)
		e.now = base
		const kind = flux.KindChart
		r := e.do("POST", ofKind(image("podinfo"), kind), "jane", map[string]any{"container": "chart", "tag": "6.6.0"})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		sha := e.remote.SHA()
		row := func(at time.Time) *Trail {
			e.now = at
			w, _ := e.row("jane", kind, "default", "podinfo")
			return w.Trail
		}
		e.fetched(sha, sec(base, 1))
		fluxtest.SyncChart(t, e.c, sha, e.remote.File(podinfoChartFile))
		e.applied("apps", sha, sec(base, 2))
		// The chart is pulled; the release has not been upgraded yet.
		tr := row(sec(base, 3))
		if got := shape(tr); got != "commit[clone edit push] fetch apply rollout[rollout rollout…]…" {
			t.Fatalf("steps = %s", got)
		}
		parts := tr.Steps[3].Steps
		if parts[0].Of != "OCIRepository default/podinfo" || parts[1].Of != "HelmRelease default/podinfo-release" {
			t.Fatalf("parts = %+v", parts)
		}
		// helm-controller records the chart as <version>+<digest>. A release
		// of the version before does not count.
		key := types.NamespacedName{Namespace: "default", Name: "podinfo-release"}
		e.upgraded(key, "6.5.0+0000", sec(base, 4), sec(base, 4))
		if got := shape(row(sec(base, 4))); !strings.HasSuffix(got, "rollout[rollout rollout…]…") {
			t.Fatalf("steps = %s", got)
		}
		// Helm records when it began. The release is not done until it says
		// so, and that is when the part ends.
		e.upgraded(key, "6.6.0+0000", sec(base, 5), time.Time{})
		if got := shape(row(sec(base, 6))); !strings.HasSuffix(got, "rollout[rollout rollout…]…") {
			t.Fatalf("ended while the release was still upgrading: %s", got)
		}
		e.upgraded(key, "6.6.0+0000", sec(base, 5), sec(base, 9))
		tr = row(sec(base, 10))
		if got := shape(tr); !strings.HasSuffix(got, "rollout[rollout rollout]") || tr.Outcome != TrailLive || !tr.End.Equal(sec(base, 9)) {
			t.Fatalf("steps = %s, outcome %q, end %v", got, tr.Outcome, tr.End)
		}
	})

	t.Run("WEB-24 a Deployment a chart renders is rolled out after its release has upgraded it", func(t *testing.T) {
		e := newHelmEnv(t)
		if err := e.c.Create(ctx, policy("chart-app", "podinfo", "6.7.1", ready(metav1.ConditionTrue, "Succeeded", ""))); err != nil {
			t.Fatal(err)
		}
		base := e.now.Add(time.Minute).Truncate(time.Second)
		e.now = base
		// The Deployment has run its pods since long before anyone asked.
		e.rolled("chart", base.Add(-time.Hour))
		release := types.NamespacedName{Namespace: "releases", Name: "podinfo"}
		e.upgraded(release, "6.5.0", base.Add(-time.Hour), base.Add(-time.Hour))

		if r := e.do("PUT", auto("chart"), "jane", map[string]any{"automated": true}); r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		first := e.remote.SHA()
		e.syncChart()
		e.fetched(first, sec(base, 1))
		e.applied("apps", first, sec(base, 2))
		if got := shape(e.trailOf("chart", sec(base, 3))); !strings.HasSuffix(got, "write…") {
			t.Fatalf("steps = %s", got)
		}

		// image-automation-controller writes the tag into the values.
		second := e.remote.Push("flux-retro: update images", map[string]string{
			chartFile: strings.Replace(e.remote.File(chartFile), "tag: 6.5.0", "tag: 6.7.1", 1),
		})
		pushed := metav1.NewTime(sec(base, 5))
		if err := e.c.Create(ctx, &autov1.ImageUpdateAutomation{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: flux.AutomationName(fluxtest.GitRepositoryKey)},
			Status:     autov1.ImageUpdateAutomationStatus{LastPushCommit: second, LastPushTime: &pushed},
		}); err != nil {
			t.Fatal(err)
		}
		e.trailOf("chart", sec(base, 5))
		e.syncChart()
		e.fetched(second, sec(base, 6))
		e.applied("apps", second, sec(base, 7))

		// Applied: the HelmRelease has the tag, and Helm has not begun. The
		// Deployment is the old one, rolled out an hour ago. Neither part
		// may end on that.
		tr := e.trailOf("chart", sec(base, 8))
		if got := shape(tr); !strings.HasSuffix(got, "apply rollout[rollout… rollout…]…") {
			t.Fatalf("steps = %s", got)
		}
		parts := tr.Steps[len(tr.Steps)-1].Steps
		if parts[0].Of != "HelmRelease releases/podinfo" || parts[1].Of != "Deployment default/chart" {
			t.Fatalf("parts = %+v", parts)
		}

		// Helm begins, changes the Deployment, and waits for its pods.
		e.upgraded(release, "6.5.0", sec(base, 8), time.Time{})
		fluxtest.Run(t, e.c, types.NamespacedName{Namespace: "default", Name: "chart"}, "app", "ghcr.io/stefanprodan/podinfo:6.7.1")
		if got := shape(e.trailOf("chart", sec(base, 9))); !strings.HasSuffix(got, "rollout[rollout… rollout…]…") {
			t.Fatalf("a part ended before the release said it was done: %s", got)
		}
		e.rolled("chart", sec(base, 11))
		e.upgraded(release, "6.5.0", sec(base, 8), sec(base, 12))
		tr = e.trailOf("chart", sec(base, 14))
		rollout := tr.Steps[len(tr.Steps)-1]
		if got := shape(tr); !strings.HasSuffix(got, "rollout[rollout rollout]") || tr.Outcome != TrailLive {
			t.Fatalf("steps = %s, outcome %q", got, tr.Outcome)
		}
		if !rollout.Steps[0].End.Equal(sec(base, 12)) || !rollout.Steps[1].End.Equal(sec(base, 11)) || !tr.End.Equal(sec(base, 12)) || took(rollout) != 5*time.Second {
			t.Fatalf("release ended %v, Deployment %v, trail %v, rollout took %v", rollout.Steps[0].End, rollout.Steps[1].End, tr.End, took(rollout))
		}
	})
}
