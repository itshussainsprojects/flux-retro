package flux

import (
	"context"
	"fmt"
	"sort"
	"strings"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/imageref"
	"github.com/kingdonb/flux-retro/internal/locate"
)

// Kinds of workload. A pod workload (a Deployment, StatefulSet, DaemonSet or
// CronJob) has a version line per container (DSC-19). A chart (the
// OCIRepository a HelmRelease takes its chart from) and a FluxInstance have
// one line each (DSC-10, DSC-12).
const (
	KindDeployment  = locate.KindDeployment
	KindStatefulSet = locate.KindStatefulSet
	KindDaemonSet   = locate.KindDaemonSet
	KindCronJob     = locate.KindCronJob
	KindChart       = locate.KindOCIRepository
	KindInstance    = locate.KindFluxInstance

	LineChart = locate.LineChart
	LineFlux  = locate.LineFlux
)

// Reasons a chart or a FluxInstance has no version line to follow.
const (
	ReasonFollowsRange        = locate.ReasonFollowsRange
	ReasonDigestPinned        = locate.ReasonDigestPinned
	ReasonVersionUnset        = locate.ReasonVersionUnset
	ReasonUnsupportedRegistry = "UnsupportedRegistry"
)

// InstanceGVK is the Flux Operator's FluxInstance.
var InstanceGVK = schema.GroupVersionKind{Group: operatorGroup, Version: "v1", Kind: KindInstance}

// FluxRegistry is where Flux's own releases are published. A FluxInstance
// that installs from elsewhere (a mirror, the enterprise distribution) has
// no public list of versions for flux-retro to have scanned (DSC-12).
const FluxRegistry = "ghcr.io/fluxcd"

const helmChartMediaType = "helm.chart"

// Workload is something whose versions flux-retro follows.
type Workload struct {
	Kind   string
	Object client.Object

	// Regular and Init name the version lines: a Deployment's containers and
	// init containers, or the single line of a chart or FluxInstance.
	Regular, Init []string
	// Images is what each line asks for now, as "name:tag".
	Images map[string]string

	// Follows is the range a chart or FluxInstance follows by itself. Flux
	// is then already automating it and there is no pin to change (DSC-11).
	Follows string
	// Reason says why the line cannot be followed at all.
	Reason, Message string
	// Cap is the newest version a policy for the workload may select: for a
	// FluxInstance, the newest Flux its operator installs (FLX-19).
	Cap string

	auth RegistryAuth
}

func (w *Workload) Namespace() string { return w.Object.GetNamespace() }
func (w *Workload) Name() string      { return w.Object.GetName() }

// ID names the workload within its namespace: a Deployment by its name, as
// ever, and other kinds with their kind in front ("StatefulSet/web"), since
// a chart and the Deployment it renders often share a name, and a
// StatefulSet and a Deployment may.
func (w *Workload) ID() string { return WorkloadID(w.Kind, w.Name()) }

// WorkloadID is the ID of a workload of the given kind and name.
func WorkloadID(kind, name string) string {
	if kind == "" || kind == KindDeployment {
		return name
	}
	return kind + "/" + name
}

// String names the workload for people.
func (w *Workload) String() string {
	return fmt.Sprintf("%s %s/%s", w.Kind, w.Namespace(), w.Name())
}

// Label names the workload in a sentence such as a commit's subject. A
// Deployment goes by its name alone, as it always has; the other pod kinds
// by their word and name, such as "statefulset shop/db" (CTL-21).
func (w *Workload) Label() string {
	name := w.Namespace() + "/" + w.Name()
	switch w.Kind {
	case KindChart:
		return "chart " + name
	case KindInstance:
		return "Flux " + name
	case KindDeployment:
		return name
	}
	if k, ok := PodKindOf(w.Kind); ok {
		return k.Word + " " + name
	}
	return name
}

// LineWord is what one of the workload's version lines is called.
func (w *Workload) LineWord() string {
	if IsPodKind(w.Kind) {
		return "container"
	}
	return "version"
}

// Lines is every version line, regular ones first.
func (w *Workload) Lines() []string {
	return append(append([]string{}, w.Regular...), w.Init...)
}

// Pinned reports whether the workload has lines flux-retro can follow.
func (w *Workload) Pinned() bool { return w.Follows == "" && w.Reason == "" }

// RegistryAuth is how Flux should authenticate to list the versions (FLX-4,
// FLX-18).
func (w *Workload) RegistryAuth() RegistryAuth { return w.auth }

// policyBase starts the name of a line's policies, and suffix ends it. No
// two kinds can have a policy of one name:
//
//   - a Deployment's is "<name>-<container>", as it has always been. A
//     container's name cannot hold a dot, so the name ends in none of the
//     suffixes below;
//   - a StatefulSet's, DaemonSet's or CronJob's is that with ".statefulset",
//     ".daemonset" or ".cronjob" after it (FLX-22);
//   - a chart's or a FluxInstance's is "<object>.<line>", which ends in
//     ".chart" or ".flux" (FLX-18).
func policyBase(kind, name, line string) (base, suffix string) {
	switch {
	case kind == "" || kind == KindDeployment:
		return name + "-" + line, ""
	case IsPodKind(kind):
		k, _ := PodKindOf(kind)
		return name + "-" + line, "." + k.Word
	}
	return name + "." + line, ""
}

// PolicyNameFor is the ImagePolicy for one line of a workload of the given
// kind and name (FLX-5, FLX-18, FLX-22).
func PolicyNameFor(kind, name, line string) string {
	base, suffix := policyBase(kind, name, line)
	return clip(base+suffix, suffix)
}

// NewestPolicyNameFor is the policy that looks past the line's own (FLX-17).
func NewestPolicyNameFor(kind, name, line string) string {
	base, suffix := policyBase(kind, name, line)
	suffix += newestSuffix
	return clip(base+suffix, suffix)
}

// PolicyKind is the kind of pod workload a policy of this name is for, where
// the name says it: a StatefulSet's, DaemonSet's or CronJob's ends in the
// kind's word, before ".newest" if it has that (FLX-22). It is "" for any
// other name, a Deployment's among them.
func PolicyKind(policy string) string {
	policy = strings.TrimSuffix(policy, newestSuffix)
	for _, k := range podKinds {
		if k.Kind != KindDeployment && strings.HasSuffix(policy, "."+k.Word) {
			return k.Kind
		}
	}
	return ""
}

// PolicyName is the ImagePolicy for one line of the workload (FLX-5,
// FLX-18, FLX-22).
func (w *Workload) PolicyName(line string) string {
	return PolicyNameFor(w.Kind, w.Name(), line)
}

// NewestPolicyName is the policy that looks past the line's own (FLX-17).
func (w *Workload) NewestPolicyName(line string) string {
	return NewestPolicyNameFor(w.Kind, w.Name(), line)
}

// clip keeps a name within what Kubernetes allows. A name that is too long
// is cut and given a hash of the whole; its suffix, which says what kind of
// policy it is, is kept.
func clip(name, suffix string) string {
	if len(name) <= 253 {
		return name
	}
	return strings.TrimRight(name[:244-len(suffix)], "-.") + "-" + shortHash(name) + suffix
}

func (w *Workload) owner() metav1.OwnerReference {
	// An object read through a typed client carries no kind of its own.
	gvk := w.Object.GetObjectKind().GroupVersionKind()
	if k, ok := PodKindOf(w.Kind); ok {
		gvk = k.GVK
	} else if w.Kind == KindChart {
		gvk = sourcev1.GroupVersion.WithKind(sourcev1.OCIRepositoryKind)
	}
	return metav1.OwnerReference{
		APIVersion: gvk.GroupVersion().String(),
		Kind:       gvk.Kind,
		Name:       w.Name(),
		UID:        w.Object.GetUID(),
		Controller: ptr.To(true),
	}
}

// ForDeployment is a Deployment as a workload: a line per container.
func ForDeployment(d *appsv1.Deployment) *Workload { return ForPods(d) }

// revisionVersion is the version in an artifact revision such as
// "6.5.0@sha256:…".
func revisionVersion(revision string) string {
	v, _, _ := strings.Cut(revision, "@")
	return v
}

// ForChart is a chart's OCIRepository as a workload: its one line is the
// tag it pulls (DSC-10, DSC-11).
func ForChart(o *sourcev1.OCIRepository) *Workload {
	w := &Workload{Kind: KindChart, Object: o, Regular: []string{LineChart}, Images: map[string]string{}}
	if o.Spec.SecretRef != nil {
		w.auth.SecretName = o.Spec.SecretRef.Name
	} else {
		w.auth.ServiceAccount = o.Spec.ServiceAccountName
	}
	name := strings.TrimPrefix(o.Spec.URL, "oci://")
	running := ""
	if o.Status.Artifact != nil {
		running = revisionVersion(o.Status.Artifact.Revision)
	}
	ref := o.Spec.Reference
	switch {
	case ref != nil && ref.Digest != "":
		w.Reason, w.Message = ReasonDigestPinned, "pinned by spec.ref.digest"
	case ref != nil && ref.SemVer != "":
		w.Follows = ref.SemVer
	case ref == nil || ref.Tag == "":
		w.Reason, w.Message = ReasonVersionUnset, "has no spec.ref.tag, so it pulls `latest`"
	default:
		w.Images[LineChart] = name + ":" + ref.Tag
		return w
	}
	w.Images[LineChart] = name
	if running != "" && !strings.HasPrefix(running, "sha256:") {
		w.Images[LineChart] = name + ":" + running
	}
	return w
}

// ForInstance is a FluxInstance as a workload: its one line is the Flux
// version it asks for (DSC-12).
func ForInstance(u *unstructured.Unstructured) *Workload {
	w := &Workload{Kind: KindInstance, Object: u, Regular: []string{LineFlux}, Images: map[string]string{}}
	version, _, _ := unstructured.NestedString(u.Object, "spec", "distribution", "version")
	registry, _, _ := unstructured.NestedString(u.Object, "spec", "distribution", "registry")
	applied, _, _ := unstructured.NestedString(u.Object, "status", "lastAppliedRevision")
	registry = strings.TrimSuffix(registry, "/")
	name := registry + "/" + locate.FluxManifests
	switch {
	case registry != FluxRegistry:
		w.Reason = ReasonUnsupportedRegistry
		w.Message = fmt.Sprintf("installs Flux from %s; flux-retro follows Flux's releases only at %s", registry, FluxRegistry)
	case version == "":
		w.Reason, w.Message = ReasonVersionUnset, "has no spec.distribution.version"
	case !locate.ExactVersion(version):
		w.Follows = version
	default:
		w.Images[LineFlux] = name + ":" + version
		return w
	}
	w.Images[LineFlux] = name
	if running := revisionVersion(applied); running != "" {
		w.Images[LineFlux] = name + ":" + running
	}
	return w
}

// InstanceRunning is the Flux version a FluxInstance last applied, such as
// "v2.6.1", or "".
func InstanceRunning(u *unstructured.Unstructured) string {
	applied, _, _ := unstructured.NestedString(u.Object, "status", "lastAppliedRevision")
	return revisionVersion(applied)
}

// Release names the HelmRelease whose chart rendered the workload, by the
// labels helm-controller puts on what it renders (DSC-2). It is empty for
// anything that is not such a pod workload, and for one a controller made,
// which may carry labels copied from what the release did render (DSC-20).
func (w *Workload) Release() types.NamespacedName {
	if !IsPodKind(w.Kind) || metav1.GetControllerOf(w.Object) != nil {
		return types.NamespacedName{}
	}
	labels := w.Object.GetLabels()
	key := types.NamespacedName{Namespace: labels[HelmNamespaceLabel], Name: labels[HelmNameLabel]}
	if key.Name == "" || key.Namespace == "" {
		return types.NamespacedName{}
	}
	return key
}

// Holder is the line that holds a place in a HelmRelease's values: a
// container of a pod workload, whose ImagePolicy the marker there names
// (DSC-17).
type Holder struct {
	// Kind is the pod workload's kind; "" is a Deployment.
	Kind      string
	Name      string
	Container string
}

// String names the holder as FLX-21 has it: "<deployment>/<container>", and
// for another kind with its word in front, "statefulset <name>/<container>".
func (h Holder) String() string {
	if k, ok := PodKindOf(h.Kind); ok && h.Kind != KindDeployment {
		return k.Word + " " + h.Name + "/" + h.Container
	}
	return h.Name + "/" + h.Container
}

// PolicyName is the holder's ImagePolicy (FLX-5, FLX-22).
func (h Holder) PolicyName() string {
	return PolicyNameFor(h.Kind, h.Name, h.Container)
}

// NewestPolicyName is the holder's policy that looks past its own (FLX-17).
func (h Holder) NewestPolicyName() string {
	return NewestPolicyNameFor(h.Kind, h.Name, h.Container)
}

// SharedLines says which lines share their place in a HelmRelease's values
// with a line that comes before them (DSC-17). A HelmRelease's values are
// searched by image, so containers that one release renders into one
// namespace and that run the same image at the same tag lead to one place.
// The first holds it, with workloads taken by name, those of one name by
// kind (as ListPods has them) and the lines of one in the order given; the
// others share it. lines gives, for a workload, the
// lines that get a policy. The result holds, for each workload that shares,
// its sharing lines and the holder of each.
func SharedLines(workloads []*Workload, lines func(*Workload) []string) map[*Workload]map[string]Holder {
	type place struct {
		namespace string
		release   types.NamespacedName
		image     imageref.Ref
	}
	var rendered []*Workload
	for _, w := range workloads {
		// Nothing is generated for a workload that is being deleted.
		if w.Release().Name != "" && w.Object.GetDeletionTimestamp() == nil {
			rendered = append(rendered, w)
		}
	}
	sort.SliceStable(rendered, func(i, j int) bool { return podsBefore(rendered[i], rendered[j]) })
	held := map[place]Holder{}
	out := map[*Workload]map[string]Holder{}
	for _, w := range rendered {
		for _, line := range lines(w) {
			ref := imageref.Parse(w.Images[line])
			if ref.Name == "" {
				continue
			}
			at := place{namespace: w.Namespace(), release: w.Release(), image: imageref.Ref{Name: ref.Name, Tag: ref.Tag}}
			holder, taken := held[at]
			if !taken {
				held[at] = Holder{Kind: w.Kind, Name: w.Name(), Container: line}
				continue
			}
			if out[w] == nil {
				out[w] = map[string]Holder{}
			}
			out[w][line] = holder
		}
	}
	return out
}

// Intent returns the annotations that say what is wanted for the workload
// (ANN-18, ANN-19).
func (w *Workload) Intent(ctx context.Context, c client.Reader) (map[string]string, error) {
	if IsPodKind(w.Kind) {
		return Intent(ctx, c, w.Object)
	}
	return w.Object.GetAnnotations(), nil
}

// settled reports whether the controller of a chart or FluxInstance has
// finished with the object as it now stands (DSC-13).
func (w *Workload) settled() bool {
	switch o := w.Object.(type) {
	case *sourcev1.OCIRepository:
		return o.Status.ObservedGeneration == o.Generation && apimeta.IsStatusConditionTrue(o.Status.Conditions, meta.ReadyCondition)
	case *unstructured.Unstructured:
		conditions, _, _ := unstructured.NestedSlice(o.Object, "status", "conditions")
		for _, raw := range conditions {
			cond, _ := raw.(map[string]any)
			if cond["type"] != meta.ReadyCondition {
				continue
			}
			observed, _, _ := unstructured.NestedInt64(cond, "observedGeneration")
			return cond["status"] == string(metav1.ConditionTrue) && (observed == 0 || observed == o.GetGeneration())
		}
		return false
	}
	return true
}

// failure returns the message of a chart's OCIRepository or a FluxInstance
// that has failed, and "" when it is ready or still on its way (DSC-22).
// Only a Ready condition of the current generation counts.
func (w *Workload) failure() string {
	var ready *metav1.Condition
	switch o := w.Object.(type) {
	case *sourcev1.OCIRepository:
		ready = apimeta.FindStatusCondition(o.Status.Conditions, meta.ReadyCondition)
	case *unstructured.Unstructured:
		conditions, _, _ := unstructured.NestedSlice(o.Object, "status", "conditions")
		for _, raw := range conditions {
			cond, _ := raw.(map[string]any)
			if cond["type"] != meta.ReadyCondition {
				continue
			}
			ready = &metav1.Condition{Type: meta.ReadyCondition}
			status, _, _ := unstructured.NestedString(cond, "status")
			ready.Status = metav1.ConditionStatus(status)
			ready.Reason, _, _ = unstructured.NestedString(cond, "reason")
			ready.Message, _, _ = unstructured.NestedString(cond, "message")
			ready.ObservedGeneration, _, _ = unstructured.NestedInt64(cond, "observedGeneration")
			break
		}
	}
	if ready == nil || ready.ObservedGeneration != w.Object.GetGeneration() || !failedReady(ready) {
		return ""
	}
	if ready.Message != "" {
		return ready.Message
	}
	return ready.Reason
}

// Discover traces the workload to its Kustomization and GitRepository
// (DSC-1, DSC-2, DSC-10, DSC-20).
func (w *Workload) Discover(ctx context.Context, c client.Reader) (Source, error) {
	if IsPodKind(w.Kind) {
		return Discover(ctx, c, w.Object)
	}
	s, err := trace(ctx, c, Source{}, w.Object.GetLabels(), w.settled())
	if err == nil && !s.InSync {
		s.Failed = w.failure()
	}
	return s, err
}

// TargetFor is what the Git writer needs to find the workload's lines in
// this source: the workload's own document, or for a pod workload that a
// chart renders the HelmRelease, together with the images its containers
// run (LOC-12, LOC-13).
func (s Source) TargetFor(creds gitops.Credentials, w *Workload) gitops.Target {
	t := gitops.Target{Repo: s.RepoRef(), Creds: creds, Source: s.Locate, Namespace: w.Namespace(), Name: w.Name()}
	if w.Kind != KindDeployment {
		// A Deployment is what the locator looks for when no kind is named.
		t.Kind = w.Kind
	}
	if IsPodKind(w.Kind) && s.HelmRelease.Name != "" {
		rel := &gitops.Release{Namespace: s.HelmRelease.Namespace, Name: s.HelmRelease.Name, Images: map[string]string{}}
		for line, image := range w.Images {
			rel.Images[line] = image
		}
		t.Release = rel
	}
	return t
}

// IsChart reports whether an OCIRepository holds a Helm chart: a HelmRelease
// takes its chart from it, or its layer selector says so (DSC-10).
func IsChart(o *sourcev1.OCIRepository, charts map[types.NamespacedName][]types.NamespacedName) bool {
	if len(charts[client.ObjectKeyFromObject(o)]) > 0 {
		return true
	}
	return o.Spec.LayerSelector != nil && strings.Contains(o.Spec.LayerSelector.MediaType, helmChartMediaType)
}

// ChartOf names the OCIRepository a HelmRelease takes its chart from, if it
// takes it from one (DSC-10).
func ChartOf(hr *helmv2.HelmRelease) (types.NamespacedName, bool) {
	ref := hr.Spec.ChartRef
	if ref == nil || ref.Kind != sourcev1.OCIRepositoryKind {
		return types.NamespacedName{}, false
	}
	key := types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}
	if key.Namespace == "" {
		key.Namespace = hr.Namespace
	}
	return key, true
}

// ChartUsers maps each OCIRepository that a HelmRelease takes its chart from
// to those HelmReleases (DSC-10).
func ChartUsers(releases []helmv2.HelmRelease) map[types.NamespacedName][]types.NamespacedName {
	out := map[types.NamespacedName][]types.NamespacedName{}
	for i := range releases {
		hr := &releases[i]
		key, ok := ChartOf(hr)
		if !ok {
			continue
		}
		out[key] = append(out[key], client.ObjectKeyFromObject(hr))
	}
	for _, users := range out {
		sort.Slice(users, func(i, j int) bool { return users[i].String() < users[j].String() })
	}
	return out
}

// Others lists the workloads that are not Deployments: charts and
// FluxInstances, in one namespace or (with "") in all. Kinds the cluster
// does not serve are not asked for.
func Others(ctx context.Context, c client.Reader, apis APIs, namespace string) ([]*Workload, map[types.NamespacedName][]types.NamespacedName, error) {
	var in []client.ListOption
	if namespace != "" {
		in = append(in, client.InNamespace(namespace))
	}
	var out []*Workload
	users := map[types.NamespacedName][]types.NamespacedName{}
	if apis.Charts {
		if apis.Helm {
			// A chart may be used from another namespace, so every release counts.
			var releases helmv2.HelmReleaseList
			if err := c.List(ctx, &releases); err != nil {
				return nil, nil, err
			}
			users = ChartUsers(releases.Items)
		}
		var repos sourcev1.OCIRepositoryList
		if err := c.List(ctx, &repos, in...); err != nil {
			return nil, nil, err
		}
		for i := range repos.Items {
			if o := &repos.Items[i]; o.DeletionTimestamp == nil && IsChart(o, users) {
				out = append(out, ForChart(o))
			}
		}
	}
	if apis.Instances {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(InstanceGVK.GroupVersion().WithKind(KindInstance + "List"))
		if err := c.List(ctx, list, in...); err != nil {
			return nil, nil, err
		}
		for i := range list.Items {
			if u := &list.Items[i]; u.GetDeletionTimestamp() == nil {
				out = append(out, ForInstance(u))
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace() != out[j].Namespace() {
			return out[i].Namespace() < out[j].Namespace()
		}
		return out[i].ID() < out[j].ID()
	})
	return out, users, nil
}
