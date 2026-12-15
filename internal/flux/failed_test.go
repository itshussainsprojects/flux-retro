package flux_test

import (
	"context"
	"testing"

	"github.com/fluxcd/pkg/apis/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

// Messages as source-controller and the Flux Operator write them.
const (
	tagMissing = "failed to pull artifact from 'oci://ghcr.io/stefanprodan/charts/podinfo': GET https://ghcr.io/v2/stefanprodan/charts/podinfo/manifests/9.9.9: MANIFEST_UNKNOWN"
	noMatch    = "fetching version 2.99.x failed: no match found for 2.99.x"
)

// Spec: DSC-21 — a chart or FluxInstance that has failed is told from one
// that is still on its way, by what its controller says about it as it now
// stands.
func TestChartOrInstanceThatHasFailed(t *testing.T) {
	gr := fluxtest.GitRepository("https://example.com/fleet.git", sha)
	ks := fluxtest.Kustomization("./apps", sha)
	discover := func(t *testing.T, w *flux.Workload) flux.Source {
		t.Helper()
		c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(gr, ks).Build()
		src, err := w.Discover(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		return src
	}
	chart := func(generation int64, conditions ...metav1.Condition) *flux.Workload {
		o := fluxtest.Chart(t, ociRepository(`tag: "9.9.9"`))
		o.Generation = generation
		o.Status.Conditions = conditions
		return flux.ForChart(o)
	}
	instance := func(generation int64, ready map[string]any) *flux.Workload {
		u := fluxtest.Instance(t, fluxInstance("    version: \"2.99.x\"\n    registry: ghcr.io/fluxcd\n"), "v2.6.0")
		u.SetGeneration(generation)
		u.Object["status"].(map[string]any)["conditions"] = []any{ready}
		return flux.ForInstance(u)
	}

	t.Run("DSC-21 an OCIRepository that cannot fetch its tag, to be tried again", func(t *testing.T) {
		src := discover(t, chart(1,
			cond(meta.ReadyCondition, metav1.ConditionFalse, "OCIArtifactPullFailed", tagMissing, 1),
			cond(meta.ReconcilingCondition, metav1.ConditionTrue, meta.ProgressingWithRetryReason, "retrying", 1),
		))
		if src.InSync || !src.Applied() || src.Failed != tagMissing || src.ReleaseFailed != "" {
			t.Fatalf("src = %+v", src)
		}
	})
	t.Run("DSC-21 one that was given up, with its reason when it has no message", func(t *testing.T) {
		src := discover(t, chart(1,
			cond(meta.ReadyCondition, metav1.ConditionFalse, "AuthenticationFailed", "", 1),
			cond(meta.StalledCondition, metav1.ConditionTrue, "AuthenticationFailed", "", 1),
		))
		if src.Failed != "AuthenticationFailed" {
			t.Fatalf("failed = %q", src.Failed)
		}
	})
	t.Run("DSC-21 a FluxInstance asked for a version its operator does not ship", func(t *testing.T) {
		src := discover(t, instance(2, map[string]any{
			"type": meta.ReadyCondition, "status": "False", "reason": "ReconciliationFailed", "message": noMatch, "observedGeneration": int64(2),
		}))
		if src.InSync || src.Failed != noMatch {
			t.Fatalf("src = %+v", src)
		}
	})
	t.Run("DSC-21 still on its way is not failed", func(t *testing.T) {
		for name, w := range map[string]*flux.Workload{
			"a fetch under way":       chart(1, cond(meta.ReadyCondition, metav1.ConditionUnknown, meta.ProgressingReason, "reconciliation in progress", 1)),
			"progress, said False":    chart(1, cond(meta.ReadyCondition, metav1.ConditionFalse, meta.ProgressingReason, "reconciliation in progress", 1)),
			"a wait for a dependency": chart(1, cond(meta.ReadyCondition, metav1.ConditionFalse, "DependencyNotReady", "waiting", 1)),
			"not looked at yet":       chart(2, cond(meta.ReadyCondition, metav1.ConditionFalse, "OCIArtifactPullFailed", tagMissing, 1)),
			"an instance under way": instance(2, map[string]any{
				"type": meta.ReadyCondition, "status": "Unknown", "reason": meta.ProgressingReason, "message": "Reconciliation in progress", "observedGeneration": int64(2),
			}),
			"an instance not looked at yet": instance(2, map[string]any{
				"type": meta.ReadyCondition, "status": "False", "reason": "ReconciliationFailed", "message": noMatch, "observedGeneration": int64(1),
			}),
		} {
			if src := discover(t, w); src.InSync || src.Failed != "" {
				t.Errorf("%s: src = %+v", name, src)
			}
		}
	})
	t.Run("DSC-21 one that is ready has not failed", func(t *testing.T) {
		src := discover(t, chart(1, cond(meta.ReadyCondition, metav1.ConditionTrue, "Succeeded", "stored artifact", 1)))
		if !src.InSync || src.Failed != "" {
			t.Fatalf("src = %+v", src)
		}
	})
}
