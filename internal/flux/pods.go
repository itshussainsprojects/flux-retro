package flux

import (
	"context"
	"fmt"
	"sort"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// PodKind describes one kind of pod workload: an object with a pod template,
// whose containers are its version lines (DSC-19).
type PodKind struct {
	Kind string
	GVK  schema.GroupVersionKind
	// Resource is the plural the API serves the kind as, such as
	// "statefulsets": what RBAC and access reviews name.
	Resource string
	// Word names the kind in a sentence, in an address and at the end of a
	// policy's name: "deployment", "statefulset", "daemonset", "cronjob".
	Word string

	object func() client.Object
	list   func() client.ObjectList
}

// podKinds is the table every "has containers" question is answered from.
// Its order is the order workloads of one name are taken in (DSC-19,
// CTL-21).
var podKinds = []PodKind{
	{
		Kind: KindDeployment, GVK: appsv1.SchemeGroupVersion.WithKind(KindDeployment),
		Resource: "deployments", Word: "deployment",
		object: func() client.Object { return &appsv1.Deployment{} },
		list:   func() client.ObjectList { return &appsv1.DeploymentList{} },
	},
	{
		Kind: KindStatefulSet, GVK: appsv1.SchemeGroupVersion.WithKind(KindStatefulSet),
		Resource: "statefulsets", Word: "statefulset",
		object: func() client.Object { return &appsv1.StatefulSet{} },
		list:   func() client.ObjectList { return &appsv1.StatefulSetList{} },
	},
	{
		Kind: KindDaemonSet, GVK: appsv1.SchemeGroupVersion.WithKind(KindDaemonSet),
		Resource: "daemonsets", Word: "daemonset",
		object: func() client.Object { return &appsv1.DaemonSet{} },
		list:   func() client.ObjectList { return &appsv1.DaemonSetList{} },
	},
	{
		Kind: KindCronJob, GVK: batchv1.SchemeGroupVersion.WithKind(KindCronJob),
		Resource: "cronjobs", Word: "cronjob",
		object: func() client.Object { return &batchv1.CronJob{} },
		list:   func() client.ObjectList { return &batchv1.CronJobList{} },
	},
}

// PodKinds lists the kinds of pod workload, in the order workloads of one
// name are taken in: Deployment, StatefulSet, DaemonSet, CronJob.
var PodKinds = func() []string {
	kinds := make([]string, len(podKinds))
	for i, k := range podKinds {
		kinds[i] = k.Kind
	}
	return kinds
}()

// PodKindOf returns the table's entry for a kind. The kind is spelled as the
// API spells it; "" is not a kind.
func PodKindOf(kind string) (PodKind, bool) {
	for _, k := range podKinds {
		if k.Kind == kind {
			return k, true
		}
	}
	return PodKind{}, false
}

// IsPodKind reports whether a kind of workload has a pod template.
func IsPodKind(kind string) bool {
	_, ok := PodKindOf(kind)
	return ok
}

// New returns an empty object of the kind, to read into or to watch.
func (k PodKind) New() client.Object { return k.object() }

// kindRank orders kinds: pod kinds as the table has them, anything else
// after.
func kindRank(kind string) int {
	for i, k := range podKinds {
		if k.Kind == kind {
			return i
		}
	}
	return len(podKinds)
}

// PodSpecOf returns the pod spec of a pod workload's template, inside the
// object, or nil when the object is not a pod workload. A CronJob's is that
// of its job template (DSC-19).
func PodSpecOf(obj client.Object) *corev1.PodSpec {
	switch o := obj.(type) {
	case *appsv1.Deployment:
		return &o.Spec.Template.Spec
	case *appsv1.StatefulSet:
		return &o.Spec.Template.Spec
	case *appsv1.DaemonSet:
		return &o.Spec.Template.Spec
	case *batchv1.CronJob:
		return &o.Spec.JobTemplate.Spec.Template.Spec
	}
	return nil
}

// podKindOfObject is the kind of a pod workload's object, or "". The type
// decides: an object read through a typed client carries no kind.
func podKindOfObject(obj client.Object) string {
	switch obj.(type) {
	case *appsv1.Deployment:
		return KindDeployment
	case *appsv1.StatefulSet:
		return KindStatefulSet
	case *appsv1.DaemonSet:
		return KindDaemonSet
	case *batchv1.CronJob:
		return KindCronJob
	}
	return ""
}

// ForPods is a pod workload as a workload: a line per container of its pod
// template (DSC-19). It is nil for an object of any other kind.
func ForPods(obj client.Object) *Workload {
	spec := PodSpecOf(obj)
	if spec == nil {
		return nil
	}
	w := &Workload{Kind: podKindOfObject(obj), Object: obj, Images: map[string]string{}, auth: RegistryAuthFor(spec)}
	for _, c := range spec.Containers {
		w.Regular = append(w.Regular, c.Name)
		w.Images[c.Name] = c.Image
	}
	for _, c := range spec.InitContainers {
		w.Init = append(w.Init, c.Name)
		w.Images[c.Name] = c.Image
	}
	return w
}

// GetPods reads one pod workload of the given kind. The error is the API's,
// so a workload that does not exist is a NotFound.
func GetPods(ctx context.Context, c client.Reader, kind string, key types.NamespacedName) (*Workload, error) {
	k, ok := PodKindOf(kind)
	if !ok {
		return nil, fmt.Errorf("%q is not a kind of pod workload", kind)
	}
	obj := k.New()
	if err := c.Get(ctx, key, obj); err != nil {
		return nil, err
	}
	return ForPods(obj), nil
}

// ListPods lists the pod workloads of every kind in one namespace, or with
// "" in all, that carry the given labels (nil for any). Objects that are
// being deleted are left out. The order is fixed: by namespace, by name, and
// among those of one name Deployment, StatefulSet, DaemonSet, CronJob.
// What a FluxInstance's operator installed is not left out; a
// caller that wants that asks PartOfInstance.
func ListPods(ctx context.Context, c client.Reader, namespace string, labels client.MatchingLabels) ([]*Workload, error) {
	var opts []client.ListOption
	if namespace != "" {
		opts = append(opts, client.InNamespace(namespace))
	}
	if len(labels) > 0 {
		opts = append(opts, labels)
	}
	var out []*Workload
	for _, k := range podKinds {
		list := k.list()
		if err := c.List(ctx, list, opts...); err != nil {
			return nil, err
		}
		if err := apimeta.EachListItem(list, func(o runtime.Object) error {
			obj, ok := o.(client.Object)
			if !ok || obj.GetDeletionTimestamp() != nil {
				return nil
			}
			if w := ForPods(obj); w != nil {
				out = append(out, w)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return podsBefore(out[i], out[j]) })
	return out, nil
}

// podsBefore is the order of ListPods.
func podsBefore(a, b *Workload) bool {
	if a.Namespace() != b.Namespace() {
		return a.Namespace() < b.Namespace()
	}
	if a.Name() != b.Name() {
		return a.Name() < b.Name()
	}
	return kindRank(a.Kind) < kindRank(b.Kind)
}
