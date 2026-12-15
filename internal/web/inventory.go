// Package web serves the HTTP API and the embedded UI
// (docs/spec/05-web.md).
package web

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/imageref"
	"github.com/kingdonb/flux-retro/internal/status"
)

// Container statuses (WEB-3).
const (
	StatusUntracked       = "untracked"
	StatusScanning        = "scanning"
	StatusError           = "error"
	StatusUpToDate        = "up-to-date"
	StatusUpdateAvailable = "update-available"
	StatusAutomated       = "automated"
)

// Workload is one row as the API presents it (WEB-2): a pod workload
// (DSC-19), or something with a single version line, a chart or a
// FluxInstance (WEB-17).
type Workload struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Kind is "Deployment", "StatefulSet", "DaemonSet", "CronJob",
	// "OCIRepository" (a chart) or "FluxInstance".
	Kind string `json:"kind"`
	// Follows is the range a chart or a FluxInstance follows by itself: Flux
	// upgrades it with no commit, and there is no pin to change (DSC-11).
	Follows string `json:"follows,omitempty"`
	// UsedBy names the HelmReleases that install a chart.
	UsedBy []string `json:"usedBy,omitempty"`
	// Chart is the chart of the HelmRelease that renders a pod workload: the
	// other way that release can be upgraded (WEB-19).
	Chart *ChartLine `json:"chart,omitempty"`
	// Flux says how a FluxInstance and its operator are installed (WEB-18).
	Flux       *FluxInfo       `json:"flux,omitempty"`
	Source     Source          `json:"source"`
	Tracked    bool            `json:"tracked"`
	Automated  bool            `json:"automated"`
	Locked     bool            `json:"locked"`
	LockedBy   string          `json:"lockedBy,omitempty"`
	LockedMsg  string          `json:"lockedMessage,omitempty"`
	InSync     bool            `json:"inSync"`
	CanWrite   bool            `json:"canWrite"`
	Invalid    string          `json:"invalid,omitempty"`
	Reasons    []status.Reason `json:"reasons,omitempty"`
	LastCommit string          `json:"lastCommit,omitempty"`
	Pending    *Pending        `json:"pending,omitempty"`
	// Trail is how the workload's last change went (WEB-24).
	Trail      *Trail      `json:"trail,omitempty"`
	Containers []Container `json:"containers"`
}

// Source is where a workload is declared.
type Source struct {
	Writable bool   `json:"writable"`
	Reason   string `json:"reason,omitempty"`
	Message  string `json:"message,omitempty"`
	// Undoable says that, though nothing else can be written, flux-retro's
	// annotations and markers can still be taken out (DSC-21).
	Undoable      bool   `json:"undoable,omitempty"`
	Kustomization string `json:"kustomization,omitempty"`
	GitRepository string `json:"gitRepository,omitempty"`
	// PushWith is the GitRepository whose credentials commits are pushed
	// with, when it is not the one the workload is applied from (DSC-15).
	PushWith string `json:"pushWith,omitempty"`
	// HelmRelease is set when a chart renders the workload: its tags are
	// then decided in that HelmRelease's values.
	HelmRelease string `json:"helmRelease,omitempty"`
	URL         string `json:"url,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Path        string `json:"path,omitempty"`
	// Applied is the commit the Kustomization last applied.
	Applied string `json:"applied,omitempty"`
	// Push is what the last check of the credentials commits are pushed
	// with found (WEB-26). It is absent when nothing can be written anyway.
	Push *PushVerdict `json:"push,omitempty"`
	// ReleaseFailed is helm-controller's message when the HelmRelease has
	// failed: its upgrade is over, and what runs may not be what Git says
	// (DSC-16).
	ReleaseFailed string `json:"releaseFailed,omitempty"`
	// Failed is the message of the chart's OCIRepository or the FluxInstance
	// when it has failed (DSC-22).
	Failed string `json:"failed,omitempty"`

	repo gitops.RepoRef
	src  flux.Source
}

// Container is one container of a workload.
type Container struct {
	Name            string `json:"name"`
	Init            bool   `json:"init,omitempty"`
	Image           string `json:"image"`
	Tag             string `json:"tag"`
	Digest          string `json:"digest,omitempty"`
	Selected        bool   `json:"selected"`
	Policy          string `json:"policy,omitempty"`
	PolicyDefaulted bool   `json:"policyDefaulted,omitempty"`
	Latest          string `json:"latest,omitempty"`
	// Newest is a later version than Latest that the registry has and the
	// policy's range does not select (WEB-3).
	Newest string `json:"newest,omitempty"`
	// SharedWith names the container this one shares its place in the
	// values of a HelmRelease with, as <deployment>/<container>, or with
	// the kind's word in front for another kind: the policy and what it
	// reports are that container's (FLX-21).
	SharedWith string `json:"sharedWith,omitempty"`
	// NeedsCredentials says the scan failed because the registry will not
	// list this image's tags to Flux as it is set up (WEB-3).
	NeedsCredentials bool     `json:"needsCredentials,omitempty"`
	Candidates       []string `json:"candidates,omitempty"`
	// Pin says how the values of the HelmRelease that renders the container
	// decide its tag: locate.PinTag, PinImage or PinOther (WEB-19).
	Pin string `json:"pin,omitempty"`
	// ChartDefault says those values set no tag for the image: the chart
	// decides it (WEB-19).
	ChartDefault bool       `json:"chartDefault,omitempty"`
	Status       string     `json:"status"`
	Message      string     `json:"message,omitempty"`
	LastScan     *time.Time `json:"lastScan,omitempty"`
	// ValuesHint says those values name the image in a shape flux-retro
	// does not read, and the way out (WEB-27). ChartDefault is not set then.
	ValuesHint string `json:"valuesHint,omitempty"`
}

// Pending is a change that was committed but is not live yet (WEB-9).
type Pending struct {
	Action string    `json:"action"`
	Commit string    `json:"commit"`
	Since  time.Time `json:"since"`
}

// Inventory builds Workload views from the cluster cache.
type Inventory struct {
	Reader      client.Reader
	Annotations annotations.Config
	Watches     func(namespace string) bool
	Status      *status.Store
	// APIs says which Flux kinds the cluster serves; kinds that are not
	// served are not asked for (CTL-13).
	APIs APIs
}

// List returns every workload in the watched namespaces that view allows.
// view is asked once for each kind and namespace (AUTHZ-1, AUTHZ-7).
func (inv *Inventory) List(ctx context.Context, view func(kind, namespace string) bool) ([]Workload, error) {
	pods, err := flux.ListPods(ctx, inv.Reader, "", nil)
	if err != nil {
		return nil, err
	}
	var others []*flux.Workload
	users := map[types.NamespacedName][]types.NamespacedName{}
	if inv.APIs.Flux {
		if others, users, err = flux.Others(ctx, inv.Reader, inv.APIs, ""); err != nil {
			return nil, err
		}
	}
	var policies imagev1.ImagePolicyList
	var repos imagev1.ImageRepositoryList
	if inv.APIs.Images {
		if err := inv.Reader.List(ctx, &policies, client.MatchingLabels(flux.ManagedLabels)); err != nil {
			return nil, err
		}
		if err := inv.Reader.List(ctx, &repos, client.MatchingLabels(flux.ManagedLabels)); err != nil {
			return nil, err
		}
	}
	policyByKey := map[types.NamespacedName]*imagev1.ImagePolicy{}
	for i := range policies.Items {
		policyByKey[client.ObjectKeyFromObject(&policies.Items[i])] = &policies.Items[i]
	}
	repoByKey := map[types.NamespacedName]*imagev1.ImageRepository{}
	for i := range repos.Items {
		repoByKey[client.ObjectKeyFromObject(&repos.Items[i])] = &repos.Items[i]
	}

	visible := map[[2]string]bool{}
	shown := func(kind, namespace string) bool {
		if inv.Watches != nil && !inv.Watches(namespace) {
			return false
		}
		ok, asked := visible[[2]string{kind, namespace}]
		if !asked {
			ok = view(kind, namespace)
			visible[[2]string{kind, namespace}] = ok
		}
		return ok
	}
	var out []Workload
	// components lists, per FluxInstance, the Deployments its operator
	// installed. What it installed is not a row, of whatever kind: its
	// version is the FluxInstance's.
	components := map[types.NamespacedName][]string{}
	var rows, all []*flux.Workload
	inView := map[string]bool{}
	for _, wl := range pods {
		if part := flux.PartOfInstance(wl.Object.GetLabels()); inv.APIs.Instances && part.Name != "" {
			if wl.Kind == flux.KindDeployment {
				components[part] = append(components[part], wl.Name())
			}
			continue
		}
		all = append(all, wl)
		if !shown(wl.Kind, wl.Namespace()) {
			continue
		}
		rows = append(rows, wl)
		inView[wl.Namespace()] = true
	}
	// Lines of one HelmRelease that lead to one place in its values have
	// one policy between them (DSC-17). Which line holds the place is
	// worked out as the controller does it, from every pod workload of the
	// namespace: a holder of a kind the user may not list is still the
	// holder (AUTHZ-7).
	shared := map[*flux.Workload]map[string]flux.Holder{}
	if inv.APIs.Flux {
		var rendered []*flux.Workload
		for _, wl := range all {
			if inView[wl.Namespace()] {
				rendered = append(rendered, wl)
			}
		}
		var failed error
		shared = flux.SharedLines(rendered, func(wl *flux.Workload) []string {
			wanted, err := wl.Intent(ctx, inv.Reader)
			if err != nil {
				failed = err
				return nil
			}
			return policyLines(inv.Annotations, wanted, wl)
		})
		if failed != nil {
			return nil, failed
		}
	}
	for _, wl := range rows {
		w, err := inv.build(ctx, wl, policyByKey, repoByKey, shared[wl])
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	var operator *flux.Operator
	for _, wl := range others {
		if !shown(wl.Kind, wl.Namespace()) {
			continue
		}
		w, err := inv.build(ctx, wl, policyByKey, repoByKey, nil)
		if err != nil {
			return nil, err
		}
		key := client.ObjectKeyFromObject(wl.Object)
		for _, user := range users[key] {
			w.UsedBy = append(w.UsedBy, user.String())
		}
		if wl.Kind == flux.KindInstance {
			if operator == nil {
				op, err := flux.FindOperator(ctx, inv.Reader, inv.APIs)
				if err != nil {
					return nil, err
				}
				operator = &op
			}
			w.Flux = inv.fluxInfo(wl, *operator, w.Source.src, components[key], policyByKey)
		}
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Kind < out[j].Kind
	})
	return out, nil
}

// styled returns a function that spells a version the way pin is spelled:
// with a leading "v" or without. A FluxInstance takes either, Flux's
// releases are tagged with it, and one version should not look like two.
func styled(pin string) func(string) string {
	withV := strings.HasPrefix(pin, "v")
	return func(tag string) string {
		bare := strings.TrimPrefix(tag, "v")
		if _, err := semver.StrictNewVersion(bare); err != nil {
			return tag
		}
		if withV {
			return "v" + bare
		}
		return bare
	}
}

// policyLines returns the lines of a workload that get a policy where its
// annotations are wanted (DSC-17): those a tracked workload selects, every
// regular container of one that is not tracked, which has a policy in scan
// mode "all" only (FLX-13), and none where the annotations are invalid.
func policyLines(cfg annotations.Config, wanted map[string]string, wl *flux.Workload) []string {
	intent, err := cfg.Parse(wanted)
	if err != nil {
		return nil
	}
	selected, err := intent.Select(wl.Regular, wl.Init)
	if err != nil {
		return nil
	}
	if !intent.Tracked {
		return wl.Regular
	}
	return selected
}

// build makes the row of one workload. shares names, for each line that
// shares its place in a HelmRelease's values, the line that holds it.
func (inv *Inventory) build(ctx context.Context, wl *flux.Workload,
	policies map[types.NamespacedName]*imagev1.ImagePolicy, repos map[types.NamespacedName]*imagev1.ImageRepository,
	shares map[string]flux.Holder) (Workload, error) {

	d := wl.Object
	src := flux.Source{Reason: flux.ReasonUnmanaged, Message: "Flux is not installed"}
	if inv.APIs.Flux {
		var err error
		if src, err = wl.Discover(ctx, inv.Reader); err != nil {
			return Workload{}, err
		}
	}
	if wl.Reason != "" && src.Writable() {
		// In Git, but with no version there for flux-retro to change (DSC-11).
		src.Reason, src.Message = wl.Reason, wl.String()+" "+wl.Message
	}
	w := Workload{
		Namespace: wl.Namespace(), Name: wl.Name(), Kind: wl.Kind, Follows: wl.Follows, InSync: src.InSync,
		Source: Source{
			Writable: src.Writable(), Reason: src.Reason, Message: src.Message, Undoable: src.Undoable,
			URL: gitops.Redact(src.URL), Branch: src.Branch, Path: src.Locate.Path, Applied: src.AppliedSHA,
			ReleaseFailed: src.ReleaseFailed, Failed: src.Failed, repo: src.RepoRef(), src: src,
		},
	}
	if src.URL == "" {
		w.Source.URL = ""
	}
	if src.Kustomization.Name != "" {
		w.Source.Kustomization = src.Kustomization.String()
	}
	if src.GitRepository.Name != "" {
		w.Source.GitRepository = src.GitRepository.String()
	}
	if src.PushRepository.Name != "" {
		w.Source.PushWith = src.PushRepository.String()
	}
	if src.HelmRelease.Name != "" {
		w.Source.HelmRelease = src.HelmRelease.String()
	}
	if inv.Status != nil {
		st := inv.Status.Get(types.NamespacedName{Namespace: wl.Namespace(), Name: wl.ID()})
		w.Reasons, w.LastCommit = st.Reasons, st.LastCommit
	}

	selected := map[string]bool{}
	wanted := d.GetAnnotations()
	if inv.APIs.Flux {
		var err error
		if wanted, err = wl.Intent(ctx, inv.Reader); err != nil {
			return Workload{}, err
		}
	}
	intent, err := inv.Annotations.Parse(wanted)
	if err == nil {
		var names []string
		if names, err = intent.Select(wl.Regular, wl.Init); err == nil && intent.Tracked {
			for _, n := range names {
				selected[n] = true
			}
		}
	}
	if err != nil {
		w.Invalid = err.Error()
	} else {
		// What an operator made is never written, so nothing releases a
		// tag to it, whatever its own annotations say (DSC-20).
		w.Tracked, w.Automated = intent.Tracked, intent.Automated && metav1.GetControllerOf(d) == nil
		w.Locked, w.LockedBy, w.LockedMsg = intent.Locked, intent.LockedUser, intent.LockedMessage
	}

	add := func(name, image string, isInit bool) {
		ref := imageref.Parse(image)
		c := Container{
			Name: name, Init: isInit, Image: ref.Name, Tag: ref.Tag, Digest: ref.Digest,
			Selected: selected[name], Status: StatusUntracked,
		}
		// The policy is the line's own, or that of the line it shares its
		// place in the values with (FLX-21).
		line, own, newest := name, wl.PolicyName(name), wl.NewestPolicyName(name)
		holder, shared := shares[name]
		if shared {
			line, own, newest = holder.Container, holder.PolicyName(), holder.NewestPolicyName()
		}
		if w.Invalid == "" && w.Tracked {
			c.Policy, c.PolicyDefaulted = intent.PolicyExpr(line)
		}
		style := func(tag string) string { return tag }
		if wl.Kind == flux.KindInstance {
			style = styled(c.Tag)
		}
		pol := policies[types.NamespacedName{Namespace: w.Namespace, Name: own}]
		if shared && (pol != nil || c.Selected) {
			c.SharedWith = holder.String()
		}
		switch {
		case pol != nil:
			repo := repos[types.NamespacedName{Namespace: w.Namespace, Name: pol.Spec.ImageRepositoryRef.Name}]
			// What follows a range by itself has no marker: nothing is
			// automated through Git (DSC-11).
			describe(&c, pol, repo, w.Automated && !w.Locked && c.Selected && wl.Pinned(), style)
			if past := policies[types.NamespacedName{Namespace: w.Namespace, Name: newest}]; past != nil {
				lookPast(&c, past, style)
			}
		case c.Selected:
			c.Status = StatusScanning // the controller has not created the policy yet
		}
		w.Containers = append(w.Containers, c)
	}
	for _, name := range wl.Regular {
		add(name, wl.Images[name], false)
	}
	for _, name := range wl.Init {
		add(name, wl.Images[name], true)
	}
	if flux.IsPodKind(wl.Kind) && src.HelmRelease.Name != "" {
		if err := inv.describeRelease(ctx, &w, wl.Images); err != nil {
			return Workload{}, err
		}
	}
	return w, nil
}

// lookPast fills in the newest version when the container's own policy does
// not select it (WEB-3, FLX-17).
func lookPast(c *Container, past *imagev1.ImagePolicy, style func(string) string) {
	if past.Status.LatestRef == nil {
		return
	}
	tag := style(past.Status.LatestRef.Tag)
	if tag == "" || tag == c.Latest || !later(tag, c.Latest) {
		return
	}
	c.Newest = tag
	rest := []string{tag}
	for _, t := range c.Candidates {
		if t != tag {
			rest = append(rest, t)
		}
	}
	c.Candidates = rest
}

// later reports whether tag a is a later version than tag b. Tags that are
// not versions (a policy that extracts one from a longer tag) cannot be
// ordered here; a differing tag then counts as later, since the open-ranged
// policy chose it.
func later(a, b string) bool {
	if b == "" {
		return true
	}
	va, errA := semver.NewVersion(a)
	vb, errB := semver.NewVersion(b)
	if errA != nil || errB != nil {
		return true
	}
	return va.GreaterThan(vb)
}

// describe fills in what Flux reports for a container (WEB-3).
func describe(c *Container, pol *imagev1.ImagePolicy, repo *imagev1.ImageRepository, automated bool, style func(string) string) {
	if pol.Status.LatestRef != nil {
		c.Latest = style(pol.Status.LatestRef.Tag)
	}
	if c.Latest != "" {
		c.Candidates = append(c.Candidates, c.Latest)
	}
	if repo != nil && repo.Status.LastScanResult != nil {
		t := repo.Status.LastScanResult.ScanTime.Time
		if !t.IsZero() {
			c.LastScan = &t
		}
		for _, tag := range repo.Status.LastScanResult.LatestTags {
			// A repository flux-retro did not make may still list what is
			// attached to the image; that is nothing to release (FLX-20).
			if !flux.IsVersionTag(tag) {
				continue
			}
			if tag = style(tag); tag != c.Latest {
				c.Candidates = append(c.Candidates, tag)
			}
		}
	}

	// A failing repository explains a failing policy better than the policy.
	if repo != nil {
		if msg, failed := failure(repo.Status.Conditions); failed {
			c.Status, c.Message = StatusError, msg
			c.NeedsCredentials = refused(repo.Status.Conditions)
			return
		}
	}
	if msg, failed := failure(pol.Status.Conditions); failed {
		c.Status, c.Message = StatusError, msg
		return
	}
	switch {
	case c.Latest == "":
		c.Status = StatusScanning
	case automated:
		c.Status = StatusAutomated
	case c.Latest == c.Tag:
		c.Status = StatusUpToDate
	default:
		c.Status = StatusUpdateAvailable
	}
}

// failure reports a Ready=False condition that is a real failure rather than
// work in progress.
// registryRefusal matches what a registry, or Flux on its behalf, says when tags
// cannot be listed without (other) credentials.
var registryRefusal = regexp.MustCompile(`(?i)unauthori[sz]ed|authentication required|access denied|denied:|forbidden|no basic auth credentials|\b40[13]\b`)

// refused reports whether a failed scan failed for want of credentials.
func refused(conditions []metav1.Condition) bool {
	ready := apimeta.FindStatusCondition(conditions, "Ready")
	return ready != nil && (ready.Reason == imagev1.AuthenticationFailedReason || registryRefusal.MatchString(ready.Message))
}

func failure(conditions []metav1.Condition) (string, bool) {
	ready := apimeta.FindStatusCondition(conditions, "Ready")
	if ready == nil || ready.Status != metav1.ConditionFalse {
		return "", false
	}
	if strings.Contains(ready.Reason, "Progress") || ready.Reason == "DependencyNotReady" {
		return "", false
	}
	return ready.Message, true
}
