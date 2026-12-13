// Package controller reconciles namespaces: it derives Flux image objects
// from Deployment annotations and converges setter markers in Git
// (docs/spec/04-controller.md).
package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/imageref"
	"github.com/kingdonb/flux-retro/internal/status"
)

// Reasons the controller reports itself; the rest come from the packages
// that refuse (locate, yamledit, gitops, flux).
const (
	ReasonInvalidAnnotations = "InvalidAnnotations"
	ReasonNameConflict       = "NameConflict"
	ReasonWaitingForSync     = "WaitingForSync"
	ReasonGitError           = "GitError"
	ReasonCommitted          = "Committed"
)

const syncRequeue = 15 * time.Second

// gitRetry is how long to wait before trying again after Git failed
// (CTL-14). Nothing in the cluster changes when a clone or push fails, so
// without it no event would ever bring the workload back.
const gitRetry = 30 * time.Second

// Config is the controller's behaviour switches.
type Config struct {
	// ScanAll generates scanners for untracked workloads too (FLX-13).
	ScanAll           bool
	WatchNamespaces   []string
	ExcludeNamespaces []string
}

// Watches reports whether a namespace is in scope (CTL-2).
func (c Config) Watches(namespace string) bool {
	if slices.Contains(c.ExcludeNamespaces, namespace) {
		return false
	}
	return len(c.WatchNamespaces) == 0 || slices.Contains(c.WatchNamespaces, namespace)
}

// EventSink receives Kubernetes events about workloads.
type EventSink interface {
	Event(d *appsv1.Deployment, warning bool, reason, message string)
}

// Reconciler reconciles one namespace per request; the request's Name is the
// namespace.
type Reconciler struct {
	Client    client.Client
	APIReader client.Reader // uncached, for secrets and conflict checks
	Builder   flux.Builder
	Config    Config
	Writer    *gitops.Writer
	Status    *status.Store
	Events    EventSink
	// Helm says the cluster serves HelmReleases, so they can be watched.
	Helm bool

	mu sync.Mutex
	// fetched remembers, per ImageUpdateAutomation, the pushed commit that
	// has been dealt with, so that a fetch is asked for once (CTL-15).
	fetched map[types.NamespacedName]string
}

type workload struct {
	d         *appsv1.Deployment
	automated bool
	locked    bool              // ANN-16: no markers while locked
	selected  []string          // containers that get a policy
	images    map[string]string // live image by container
	source    *flux.Source      // set once discovered
	report    status.Workload
	committed string
}

// pass is the state of one reconcile.
type pass struct {
	ns       string
	policies map[string]*imagev1.ImagePolicy
	repos    map[string]*imagev1.ImageRepository
	autos    map[string]*autov1.ImageUpdateAutomation

	wantPolicies map[string]*imagev1.ImagePolicy
	wantRepos    map[string]*imagev1.ImageRepository
	wantAutos    map[string]*autov1.ImageUpdateAutomation
	policyOwner  map[string]*workload   // desired policy -> workload
	repoUsers    map[string][]*workload // desired repository -> workloads
	keep         map[string]bool        // policies to leave alone (ANN-2)
	conflicts    map[string]bool        // desired policies that are not ours
	invalid      bool                   // some workload has invalid annotations
	waiting      bool
	retry        bool // a Git operation failed; come back on our own (CTL-14)
}

// Reconcile implements reconcile.Reconciler.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	ns := req.Name
	if !r.Config.Watches(ns) {
		return reconcile.Result{}, nil
	}
	p := &pass{
		ns:           ns,
		policies:     map[string]*imagev1.ImagePolicy{},
		repos:        map[string]*imagev1.ImageRepository{},
		autos:        map[string]*autov1.ImageUpdateAutomation{},
		wantPolicies: map[string]*imagev1.ImagePolicy{},
		wantRepos:    map[string]*imagev1.ImageRepository{},
		wantAutos:    map[string]*autov1.ImageUpdateAutomation{},
		policyOwner:  map[string]*workload{},
		repoUsers:    map[string][]*workload{},
		keep:         map[string]bool{},
		conflicts:    map[string]bool{},
	}
	if err := r.load(ctx, p); err != nil {
		return reconcile.Result{}, err
	}
	r.followPushes(ctx, p)

	var deps appsv1.DeploymentList
	if err := r.Client.List(ctx, &deps, client.InNamespace(ns)); err != nil {
		return reconcile.Result{}, err
	}
	sort.Slice(deps.Items, func(i, j int) bool { return deps.Items[i].Name < deps.Items[j].Name })

	var workloads []*workload
	for i := range deps.Items {
		if d := &deps.Items[i]; d.DeletionTimestamp == nil {
			w, err := r.desire(ctx, p, d)
			if err != nil {
				return reconcile.Result{}, err
			}
			workloads = append(workloads, w)
		}
	}

	if err := r.applyObjects(ctx, p); err != nil {
		return reconcile.Result{}, err
	}
	for _, w := range workloads {
		// One workload's trouble does not stop the others (CTL-9).
		if err := r.converge(ctx, p, w); err != nil {
			return reconcile.Result{}, err
		}
	}
	if err := r.applyAutomations(ctx, p, workloads); err != nil {
		return reconcile.Result{}, err
	}
	if err := r.prune(ctx, p); err != nil {
		return reconcile.Result{}, err
	}
	r.publish(p, workloads)

	switch {
	case p.waiting:
		return reconcile.Result{RequeueAfter: syncRequeue}, nil
	case p.retry:
		return reconcile.Result{RequeueAfter: gitRetry}, nil
	}
	return reconcile.Result{}, nil
}

func (r *Reconciler) load(ctx context.Context, p *pass) error {
	sel := []client.ListOption{client.InNamespace(p.ns), client.MatchingLabels(flux.ManagedLabels)}
	var policies imagev1.ImagePolicyList
	if err := r.Client.List(ctx, &policies, sel...); err != nil {
		return err
	}
	for i := range policies.Items {
		p.policies[policies.Items[i].Name] = &policies.Items[i]
	}
	var repos imagev1.ImageRepositoryList
	if err := r.Client.List(ctx, &repos, sel...); err != nil {
		return err
	}
	for i := range repos.Items {
		p.repos[repos.Items[i].Name] = &repos.Items[i]
	}
	var autos autov1.ImageUpdateAutomationList
	if err := r.Client.List(ctx, &autos, sel...); err != nil {
		return err
	}
	for i := range autos.Items {
		p.autos[autos.Items[i].Name] = &autos.Items[i]
	}
	return nil
}

// desire computes the objects one Deployment calls for. What is wanted is
// read from the Deployment's annotations, or from those of the HelmRelease
// that renders it. The returned error is for cluster API failures only.
func (r *Reconciler) desire(ctx context.Context, p *pass, d *appsv1.Deployment) (*workload, error) {
	w := &workload{d: d, images: map[string]string{}}
	var regular, init []string
	for _, c := range d.Spec.Template.Spec.Containers {
		regular = append(regular, c.Name)
		w.images[c.Name] = c.Image
	}
	for _, c := range d.Spec.Template.Spec.InitContainers {
		init = append(init, c.Name)
		w.images[c.Name] = c.Image
	}

	wanted, err := flux.Intent(ctx, r.Client, d)
	if err != nil {
		return nil, err
	}
	intent, err := r.Builder.Annotations.Parse(wanted)
	var selected []string
	if err == nil {
		selected, err = intent.Select(regular, init)
	}
	if err != nil {
		// ANN-2: report, and leave everything that exists for it untouched.
		w.report.Add("", ReasonInvalidAnnotations, err.Error())
		p.invalid = true
		for name, pol := range p.policies {
			if pol.Annotations[r.Builder.WorkloadKey()] == d.Name {
				p.keep[name] = true
			}
		}
		return w, nil
	}
	switch {
	case intent.Tracked:
		w.automated, w.locked = intent.Automated, intent.Locked
	case r.Config.ScanAll:
		selected = regular
	default:
		return w, nil
	}

	auth := flux.RegistryAuthFor(d)
	for _, c := range selected {
		ref := imageref.Parse(w.images[c])
		if ref.Name == "" {
			continue
		}
		policy := annotations.Policy{SemVer: "*"}
		if intent.Tracked {
			policy, _ = intent.PolicyFor(c) // validated by Parse
		}
		repo := r.Builder.ImageRepository(p.ns, ref.Name, auth)
		if _, ok := p.wantRepos[repo.Name]; !ok {
			p.wantRepos[repo.Name] = repo // first workload by name decides (FLX-4)
		}
		p.repoUsers[repo.Name] = append(p.repoUsers[repo.Name], w)
		pol := r.Builder.ImagePolicy(d, c, repo.Name, policy)
		p.wantPolicies[pol.Name] = pol
		p.policyOwner[pol.Name] = w
		if newest := r.Builder.NewestPolicy(d, c, repo.Name, policy); newest != nil {
			p.wantPolicies[newest.Name] = newest
			p.policyOwner[newest.Name] = w
		}
		w.selected = append(w.selected, c)
	}
	return w, nil
}

// applyObjects creates or updates ImageRepositories and ImagePolicies,
// writing only when something flux-retro sets has changed (CTL-3).
func (r *Reconciler) applyObjects(ctx context.Context, p *pass) error {
	for _, name := range sortedKeys(p.wantRepos) {
		want := p.wantRepos[name]
		have, ok := p.repos[name]
		if !ok {
			created, conflict, err := create(ctx, r, want, &imagev1.ImageRepository{})
			if err != nil {
				return err
			}
			if conflict {
				for _, w := range p.repoUsers[name] {
					w.report.Add("", ReasonNameConflict, fmt.Sprintf("an ImageRepository named %s exists and is not managed by flux-retro", name))
				}
				continue
			}
			p.repos[name] = created
			continue
		}
		upd := have.DeepCopy()
		upd.Spec.Image = want.Spec.Image
		upd.Spec.Interval = want.Spec.Interval
		upd.Spec.SecretRef = want.Spec.SecretRef
		upd.Spec.ServiceAccountName = want.Spec.ServiceAccountName
		if !equality.Semantic.DeepEqual(have.Spec, upd.Spec) {
			if err := r.Client.Update(ctx, upd); err != nil {
				return err
			}
			p.repos[name] = upd
		}
	}

	for _, name := range sortedKeys(p.wantPolicies) {
		want := p.wantPolicies[name]
		have, ok := p.policies[name]
		if !ok {
			created, conflict, err := create(ctx, r, want, &imagev1.ImagePolicy{})
			if err != nil {
				return err
			}
			if conflict {
				p.conflicts[name] = true
				p.policyOwner[name].report.Add(want.Annotations[r.Builder.ContainerKey()], ReasonNameConflict,
					fmt.Sprintf("an ImagePolicy named %s exists and is not managed by flux-retro", name))
				continue
			}
			p.policies[name] = created
			continue
		}
		upd := have.DeepCopy()
		upd.Spec.ImageRepositoryRef = want.Spec.ImageRepositoryRef
		upd.Spec.Policy = want.Spec.Policy
		upd.Spec.FilterTags = want.Spec.FilterTags
		upd.OwnerReferences = want.OwnerReferences
		if upd.Annotations == nil {
			upd.Annotations = map[string]string{}
		}
		for k, v := range want.Annotations {
			upd.Annotations[k] = v
		}
		if !equality.Semantic.DeepEqual(have.Spec, upd.Spec) ||
			!equality.Semantic.DeepEqual(have.OwnerReferences, upd.OwnerReferences) ||
			!equality.Semantic.DeepEqual(have.Annotations, upd.Annotations) {
			if err := r.Client.Update(ctx, upd); err != nil {
				return err
			}
			p.policies[name] = upd
		}
	}
	return nil
}

// create creates want. If an object of that name already exists it is either
// ours (the cache was behind) and returned, or someone else's: a conflict
// (FLX-8).
func create[T client.Object](ctx context.Context, r *Reconciler, want T, existing T) (obj T, conflict bool, err error) {
	err = r.Client.Create(ctx, want)
	if err == nil {
		return want, false, nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return obj, false, err
	}
	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(want), existing); err != nil {
		return obj, false, err
	}
	if !flux.IsManaged(existing.GetLabels()) {
		return obj, true, nil
	}
	return existing, false, nil
}

// converge makes the workload's markers in Git agree with its annotations
// (CTL-4..CTL-7). The returned error is for cluster API failures only.
func (r *Reconciler) converge(ctx context.Context, p *pass, w *workload) error {
	wantMarked := map[string]bool{}
	var changes []gitops.MarkerChange
	if w.automated && !w.locked { // CTL-12
		for _, c := range w.selected {
			name := flux.ImagePolicyName(w.d.Name, c)
			if p.conflicts[name] {
				continue
			}
			wantMarked[name] = true
			changes = append(changes, gitops.MarkerChange{Container: c, Policy: name, Present: true})
		}
	}
	for _, name := range sortedKeys(p.policies) {
		pol := p.policies[name]
		if pol.Annotations[r.Builder.WorkloadKey()] == w.d.Name &&
			pol.Annotations[r.Builder.MarkedKey()] == "true" && !wantMarked[name] && !p.keep[name] {
			changes = append(changes, gitops.MarkerChange{
				Container: pol.Annotations[r.Builder.ContainerKey()], Policy: name, Present: false,
			})
		}
	}
	if len(changes) == 0 {
		return nil // CTL-7: nothing to look up in Git
	}

	src, err := flux.Discover(ctx, r.Client, w.d)
	if err != nil {
		return err
	}
	w.source = &src
	if !src.Writable() {
		w.report.Add("", src.Reason, src.Message)
		return nil
	}
	if !src.InSync {
		waitingOn := fmt.Sprintf("Kustomization %s has not yet applied %s", src.Kustomization, orUnknown(src.Revision))
		if src.HelmRelease.Name != "" && src.AppliedSHA == src.SHA {
			waitingOn = fmt.Sprintf("HelmRelease %s has not yet finished upgrading to %s", src.HelmRelease, orUnknown(src.Revision))
		}
		w.report.Wait(ReasonWaitingForSync, waitingOn)
		p.waiting = true
		return nil
	}
	creds, err := flux.LoadCredentials(ctx, r.APIReader, src)
	if err != nil {
		w.report.Add("", ReasonGitError, err.Error())
		log.FromContext(ctx).Info("git operation failed; will retry", "workload", w.d.Namespace+"/"+w.d.Name, "error", err.Error())
		p.retry = true
		return nil
	}

	target := src.Target(creds, w.d)
	edit := gitops.Edit{Markers: changes, LiveImages: map[string]string{}}
	for _, ch := range changes {
		if ch.Present {
			edit.LiveImages[ch.Container] = w.images[ch.Container]
		}
	}

	out, err := r.Writer.Check(ctx, target, edit, src.SHA)
	if err != nil {
		w.report.Add("", ReasonGitError, err.Error())
		log.FromContext(ctx).Info("git operation failed; will retry", "workload", w.d.Namespace+"/"+w.d.Name, "error", err.Error())
		p.retry = true
		return nil
	}
	if out.Head != src.SHA {
		// CTL-5: the branch has moved past what Flux has applied.
		w.report.Wait(ReasonWaitingForSync, fmt.Sprintf("%s is at %s but Flux has applied %s", src.Branch, short(out.Head), short(src.SHA)))
		p.waiting = true
		return nil
	}
	if out.Changed && len(out.Problems) == 0 {
		subject := fmt.Sprintf("stop automating %s/%s", w.d.Namespace, w.d.Name)
		if w.automated && !w.locked {
			subject = fmt.Sprintf("automate %s/%s", w.d.Namespace, w.d.Name)
		}
		out, err = r.Writer.Apply(ctx, target, edit, gitops.Commit{
			Subject: subject,
			Body:    []string{fmt.Sprintf("Workload: Deployment %s/%s", w.d.Namespace, w.d.Name)},
			Parent:  src.SHA, // CTL-5: never build on a revision Flux has not applied
		})
		if errors.Is(err, gitops.ErrBranchMoved) {
			w.report.Wait(ReasonWaitingForSync, fmt.Sprintf("%s is at %s but Flux has applied %s", src.Branch, short(out.Head), short(src.SHA)))
			p.waiting = true
			return nil
		}
		if err != nil {
			w.report.Add("", ReasonGitError, err.Error())
			log.FromContext(ctx).Info("git operation failed; will retry", "workload", w.d.Namespace+"/"+w.d.Name, "error", err.Error())
			p.retry = true
			return nil
		}
		if out.Changed {
			log.FromContext(ctx).Info("committed", "workload", w.d.Namespace+"/"+w.d.Name, "subject", subject, "commit", out.Head)
			w.committed = out.Head
			w.report.LastCommit, w.report.LastCommitTime = out.Head, time.Now()
			if err := flux.RequestReconcile(ctx, r.Client, src.GitRepository); err != nil {
				log.FromContext(ctx).Info("could not request a GitRepository reconcile", "error", err.Error())
			}
		}
	}
	if len(out.Problems) > 0 {
		for _, pr := range out.Problems {
			w.report.Add(pr.Container, pr.Reason, pr.Message)
		}
		return nil
	}

	// Markers are now as wanted; record it on the policies (CTL-6).
	for _, ch := range changes {
		pol, ok := p.policies[ch.Policy]
		if !ok {
			continue
		}
		if (pol.Annotations[r.Builder.MarkedKey()] == "true") == ch.Present {
			continue
		}
		patch := client.MergeFrom(pol.DeepCopy())
		if ch.Present {
			if pol.Annotations == nil {
				pol.Annotations = map[string]string{}
			}
			pol.Annotations[r.Builder.MarkedKey()] = "true"
		} else {
			delete(pol.Annotations, r.Builder.MarkedKey())
		}
		if err := r.Client.Patch(ctx, pol, patch); err != nil {
			return err
		}
	}
	return nil
}

// followPushes asks source-controller to fetch what Flux's automation has
// pushed (CTL-15). flux-retro asks after its own commits (CTL-11); without
// this, the commit that bumps a tag waits out the source interval. Failing to
// ask costs only that wait, so it is logged and never fails the reconcile.
func (r *Reconciler) followPushes(ctx context.Context, p *pass) {
	for _, name := range sortedKeys(p.autos) {
		auto := p.autos[name]
		commit := auto.Status.LastPushCommit
		if commit == "" || auto.Spec.SourceRef.Kind != sourcev1.GitRepositoryKind {
			continue
		}
		key := client.ObjectKeyFromObject(auto)
		r.mu.Lock()
		done := r.fetched[key] == commit
		r.mu.Unlock()
		if done {
			continue
		}
		repo := types.NamespacedName{Namespace: auto.Spec.SourceRef.Namespace, Name: auto.Spec.SourceRef.Name}
		if repo.Namespace == "" {
			repo.Namespace = auto.Namespace
		}
		var gr sourcev1.GitRepository
		if err := r.Client.Get(ctx, repo, &gr); err != nil {
			log.FromContext(ctx).Info("could not read the GitRepository an automation pushed to", "automation", key.String(), "error", err.Error())
			continue
		}
		held := false
		if art := gr.Status.Artifact; art != nil {
			pushedAt := auto.Status.LastPushTime
			held = flux.RevisionSHA(art.Revision) == commit || (pushedAt != nil && art.LastUpdateTime.After(pushedAt.Time))
		}
		if !held {
			if err := flux.RequestReconcile(ctx, r.Client, repo); err != nil {
				log.FromContext(ctx).Info("could not request a GitRepository reconcile", "error", err.Error())
				continue
			}
			log.FromContext(ctx).Info("asked for a fetch of the commit Flux's automation pushed", "automation", key.String(), "commit", commit)
		}
		r.mu.Lock()
		if r.fetched == nil {
			r.fetched = map[types.NamespacedName]string{}
		}
		r.fetched[key] = commit
		r.mu.Unlock()
	}
}

// applyAutomations ensures an ImageUpdateAutomation per source with at least
// one confirmed marker (FLX-9, CTL-8).
func (r *Reconciler) applyAutomations(ctx context.Context, p *pass, workloads []*workload) error {
	for _, w := range workloads {
		if !w.automated || w.locked || w.source == nil || !w.source.Writable() {
			continue
		}
		marked := false
		for _, c := range w.selected {
			if pol, ok := p.policies[flux.ImagePolicyName(w.d.Name, c)]; ok && pol.Annotations[r.Builder.MarkedKey()] == "true" {
				marked = true
			}
		}
		if marked {
			auto := r.Builder.Automation(p.ns, *w.source)
			p.wantAutos[auto.Name] = auto
		}
	}
	for _, name := range sortedKeys(p.wantAutos) {
		want := p.wantAutos[name]
		have, ok := p.autos[name]
		if !ok {
			created, conflict, err := create(ctx, r, want, &autov1.ImageUpdateAutomation{})
			if err != nil {
				return err
			}
			if conflict {
				for _, w := range workloads {
					if w.automated && w.source != nil && flux.AutomationName(w.source.GitRepository) == name {
						w.report.Add("", ReasonNameConflict, fmt.Sprintf("an ImageUpdateAutomation named %s exists and is not managed by flux-retro", name))
					}
				}
				continue
			}
			p.autos[name] = created
			continue
		}
		upd := have.DeepCopy()
		upd.Spec.Interval = want.Spec.Interval
		upd.Spec.SourceRef.Kind = want.Spec.SourceRef.Kind
		upd.Spec.SourceRef.Name = want.Spec.SourceRef.Name
		upd.Spec.SourceRef.Namespace = want.Spec.SourceRef.Namespace
		upd.Spec.GitSpec = want.Spec.GitSpec
		upd.Spec.PolicySelector = want.Spec.PolicySelector
		if upd.Spec.Update == nil {
			upd.Spec.Update = want.Spec.Update
		} else {
			upd.Spec.Update.Strategy = want.Spec.Update.Strategy
		}
		if !equality.Semantic.DeepEqual(have.Spec, upd.Spec) {
			if err := r.Client.Update(ctx, upd); err != nil {
				return err
			}
			p.autos[name] = upd
		}
	}
	return nil
}

// prune deletes managed objects that are no longer wanted (FLX-14).
func (r *Reconciler) prune(ctx context.Context, p *pass) error {
	usedRepos := map[string]bool{}
	for _, name := range sortedKeys(p.policies) {
		pol := p.policies[name]
		_, wanted := p.wantPolicies[name]
		stillMarked := pol.Annotations[r.Builder.MarkedKey()] == "true"
		if wanted || p.keep[name] || stillMarked {
			usedRepos[pol.Spec.ImageRepositoryRef.Name] = true
			continue
		}
		if err := r.Client.Delete(ctx, pol); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	for _, name := range sortedKeys(p.repos) {
		if _, wanted := p.wantRepos[name]; wanted || usedRepos[name] {
			continue
		}
		if err := r.Client.Delete(ctx, p.repos[name]); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	for _, name := range sortedKeys(p.autos) {
		// An invalid workload may be what an automation exists for; without
		// knowing, leave automations alone (ANN-2).
		if _, wanted := p.wantAutos[name]; wanted || p.invalid {
			continue
		}
		if err := r.Client.Delete(ctx, p.autos[name]); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	return nil
}

// publish stores findings and emits events when they change (CTL-10).
func (r *Reconciler) publish(p *pass, workloads []*workload) {
	keep := map[string]bool{}
	for _, w := range workloads {
		keep[w.d.Name] = true
		key := types.NamespacedName{Namespace: p.ns, Name: w.d.Name}
		previous := r.Status.Set(key, w.report)
		if r.Events == nil {
			continue
		}
		if w.committed != "" {
			r.Events.Event(w.d, false, ReasonCommitted, "pushed commit "+short(w.committed))
		}
		if previous.Signature() != w.report.Signature() {
			for _, reason := range w.report.Reasons {
				msg := reason.Message
				if reason.Container != "" {
					msg = "container " + reason.Container + ": " + msg
				}
				r.Events.Event(w.d, !reason.Waiting, reason.Reason, msg)
			}
		}
	}
	r.Status.Retain(p.ns, keep)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return orUnknown(sha)
}

func orUnknown(s string) string {
	if s == "" {
		return "(unknown)"
	}
	return s
}
