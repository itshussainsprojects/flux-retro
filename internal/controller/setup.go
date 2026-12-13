package controller

import (
	"context"

	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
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

// SetupWithManager registers the triggers of CTL-1.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	sameNamespace := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []reconcile.Request {
		return r.requestsFor(o.GetNamespace())
	})
	managed := predicate.NewPredicateFuncs(func(o client.Object) bool { return flux.IsManaged(o.GetLabels()) })
	// Status-only updates (replica counts, scan results) change nothing the
	// controller derives its output from.
	meaningful := predicate.Or(
		predicate.GenerationChangedPredicate{},
		predicate.AnnotationChangedPredicate{},
		predicate.LabelChangedPredicate{},
	)
	return ctrl.NewControllerManagedBy(mgr).
		Named("flux-retro").
		Watches(&appsv1.Deployment{}, sameNamespace, builder.WithPredicates(meaningful)).
		Watches(&imagev1.ImagePolicy{}, sameNamespace, builder.WithPredicates(managed, meaningful)).
		Watches(&imagev1.ImageRepository{}, sameNamespace, builder.WithPredicates(managed, meaningful)).
		// For an automation one status change does matter: a push (CTL-15).
		Watches(&autov1.ImageUpdateAutomation{}, sameNamespace,
			builder.WithPredicates(managed, predicate.Or(meaningful, predicate.Funcs{UpdateFunc: automationPushed}))).
		// A Kustomization's status is the sync signal, so no predicate here.
		Watches(&kustomizev1.Kustomization{}, handler.EnqueueRequestsFromMapFunc(r.forKustomization)).
		Complete(r)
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

// forKustomization maps a Kustomization to the namespaces of the Deployments
// it applies.
func (r *Reconciler) forKustomization(ctx context.Context, o client.Object) []reconcile.Request {
	var deps appsv1.DeploymentList
	if err := r.Client.List(ctx, &deps, client.MatchingLabels{
		flux.KustomizeNameLabel:      o.GetName(),
		flux.KustomizeNamespaceLabel: o.GetNamespace(),
	}); err != nil {
		return nil
	}
	namespaces := make([]string, 0, len(deps.Items))
	for i := range deps.Items {
		namespaces = append(namespaces, deps.Items[i].Namespace)
	}
	return r.requestsFor(namespaces...)
}
