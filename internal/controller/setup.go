package controller

import (
	"context"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlevent "sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kingdonb/flux-retro/internal/flux"
)

// meaningful lets through a change of an object's spec, annotations or
// labels. Status-only updates (replica counts, the pods a DaemonSet has
// scheduled, a CronJob's last run, scan results) change nothing the
// controller derives its output from.
var meaningful = predicate.Or(
	predicate.GenerationChangedPredicate{},
	predicate.AnnotationChangedPredicate{},
	predicate.LabelChangedPredicate{},
)

// SetupWithManager registers the triggers of CTL-1.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	sameNamespace := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []reconcile.Request {
		return r.requestsFor(o.GetNamespace())
	})
	managed := predicate.NewPredicateFuncs(func(o client.Object) bool { return flux.IsManaged(o.GetLabels()) })
	b := ctrl.NewControllerManagedBy(mgr).Named("flux-retro")
	// CTL-1, CTL-21: a pod workload of any kind, when what flux-retro reads
	// of it changes.
	for _, kind := range flux.PodKinds {
		k, _ := flux.PodKindOf(kind)
		b = b.Watches(k.New(), sameNamespace, builder.WithPredicates(meaningful))
	}
	b = b.Watches(&imagev1.ImagePolicy{}, sameNamespace, builder.WithPredicates(managed, meaningful)).
		Watches(&imagev1.ImageRepository{}, sameNamespace, builder.WithPredicates(managed, meaningful)).
		// For an automation one status change does matter: a push (CTL-15).
		Watches(&autov1.ImageUpdateAutomation{}, sameNamespace,
			builder.WithPredicates(managed, predicate.Or(meaningful, predicate.Funcs{UpdateFunc: automationPushed}))).
		// A Kustomization's status is the sync signal, so no predicate here.
		Watches(&kustomizev1.Kustomization{}, handler.EnqueueRequestsFromMapFunc(r.forKustomization))
	if r.Helm {
		// A HelmRelease carries the annotations of the workloads it renders,
		// and its status is the other half of their sync signal (DSC-9).
		b = b.Watches(&helmv2.HelmRelease{}, handler.EnqueueRequestsFromMapFunc(r.forHelmRelease))
	}
	// A chart and a FluxInstance are workloads themselves, and their status
	// says whether their controller is done with them (CTL-16, DSC-13).
	if r.Charts {
		b = b.Watches(&sourcev1.OCIRepository{}, sameNamespace)
	}
	if r.Instances {
		instance := &unstructured.Unstructured{}
		instance.SetGroupVersionKind(flux.InstanceGVK)
		b = b.Watches(instance, sameNamespace)
	}
	return b.Complete(r)
}

// automationPushed reports an update in which an ImageUpdateAutomation's
// status names a commit it had not pushed before.
func automationPushed(e ctrlevent.UpdateEvent) bool {
	was, ok := e.ObjectOld.(*autov1.ImageUpdateAutomation)
	if !ok {
		return false
	}
	is, ok := e.ObjectNew.(*autov1.ImageUpdateAutomation)
	return ok && is.Status.LastPushCommit != "" && is.Status.LastPushCommit != was.Status.LastPushCommit
}

func (r *Reconciler) requestsFor(namespaces ...string) []reconcile.Request {
	var reqs []reconcile.Request
	seen := map[string]bool{}
	for _, ns := range namespaces {
		if ns == "" || seen[ns] || !r.Config.Watches(ns) {
			continue
		}
		seen[ns] = true
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: ns}})
	}
	return reqs
}

// forKustomization maps a Kustomization to the namespaces of the workloads
// it applies, itself or by way of a HelmRelease.
func (r *Reconciler) forKustomization(ctx context.Context, o client.Object) []reconcile.Request {
	applied := client.MatchingLabels{
		flux.KustomizeNameLabel:      o.GetName(),
		flux.KustomizeNamespaceLabel: o.GetNamespace(),
	}
	pods, err := flux.ListPods(ctx, r.Client, "", applied)
	if err != nil {
		return nil
	}
	namespaces := make([]string, 0, len(pods))
	for _, wl := range pods {
		namespaces = append(namespaces, wl.Namespace())
	}
	if r.Helm {
		var releases helmv2.HelmReleaseList
		if err := r.Client.List(ctx, &releases, applied); err == nil {
			for i := range releases.Items {
				namespaces = append(namespaces, r.renderedBy(ctx, &releases.Items[i])...)
			}
		}
	}
	if r.Charts {
		var repos sourcev1.OCIRepositoryList
		if err := r.Client.List(ctx, &repos, applied); err == nil {
			for i := range repos.Items {
				namespaces = append(namespaces, repos.Items[i].Namespace)
			}
		}
	}
	if r.Instances {
		instances := &unstructured.UnstructuredList{}
		instances.SetGroupVersionKind(flux.InstanceGVK.GroupVersion().WithKind(flux.KindInstance + "List"))
		if err := r.Client.List(ctx, instances, applied); err == nil {
			for i := range instances.Items {
				namespaces = append(namespaces, instances.Items[i].GetNamespace())
			}
		}
	}
	return r.requestsFor(namespaces...)
}

// forHelmRelease maps a HelmRelease to the namespaces of the pod workloads
// its chart renders, and to that of the OCIRepository it takes its chart from:
// being used by a HelmRelease is what makes that a chart (DSC-10).
func (r *Reconciler) forHelmRelease(ctx context.Context, o client.Object) []reconcile.Request {
	namespaces := r.renderedBy(ctx, o)
	if hr, ok := o.(*helmv2.HelmRelease); ok && hr.Spec.ChartRef != nil {
		ns := hr.Spec.ChartRef.Namespace
		if ns == "" {
			ns = hr.Namespace
		}
		namespaces = append(namespaces, ns)
	}
	return r.requestsFor(namespaces...)
}

func (r *Reconciler) renderedBy(ctx context.Context, release client.Object) []string {
	pods, err := flux.ListPods(ctx, r.Client, "", client.MatchingLabels{
		flux.HelmNameLabel:      release.GetName(),
		flux.HelmNamespaceLabel: release.GetNamespace(),
	})
	if err != nil {
		return nil
	}
	namespaces := make([]string, 0, len(pods))
	for _, wl := range pods {
		namespaces = append(namespaces, wl.Namespace())
	}
	return namespaces
}
