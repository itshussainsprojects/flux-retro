package controller

import (
	"context"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kingdonb/flux-retro/internal/flux"
)

// wake asks an ImageUpdateAutomation that existed before this reconcile for
// a run, when a marker of a workload it serves has just been recorded as
// present (CTL-18). The policy of a workload that was tracked before does
// not change when it is automated, so nothing else would run the automation
// before its interval. Failing to ask costs only that wait, so it is logged
// and never fails the reconcile.
func (r *Reconciler) wake(ctx context.Context, p *pass, workloads []*workload, name string) {
	for _, w := range workloads {
		if !w.newlyMarked || w.source == nil || flux.AutomationName(w.source.GitRepository) != name {
			continue
		}
		key := types.NamespacedName{Namespace: p.ns, Name: name}
		if err := flux.RequestRun(ctx, r.Client, key); err != nil {
			log.FromContext(ctx).Info("could not request a run of the ImageUpdateAutomation", "automation", key.String(), "error", err.Error())
			return
		}
		log.FromContext(ctx).Info("asked the ImageUpdateAutomation for a run: a marker is new", "automation", key.String(), "workload", w.String())
		return // once for the automation, however many markers are new
	}
}
