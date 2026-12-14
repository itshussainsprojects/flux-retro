package flux_test

import (
	"reflect"
	"strings"
	"testing"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	"github.com/fluxcd/pkg/apis/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

// Messages as helm-controller writes them.
const (
	upgradeFailed = "Helm upgrade failed for release default/podinfo with chart podinfo@6.5.4: context deadline exceeded"
	rolledBack    = "Helm rollback to previous release default/podinfo.v3 with chart podinfo@6.5.4 succeeded"
)

// cond is a condition helm-controller set for the given generation.
func cond(kind string, status metav1.ConditionStatus, reason, message string, generation int64) metav1.Condition {
	return metav1.Condition{Type: kind, Status: status, Reason: reason, Message: message, ObservedGeneration: generation}
}

// Spec: DSC-16 — a release that has failed is told from one that is still
// being upgraded, by what helm-controller says about it as it now stands.
func TestReleaseThatHasFailed(t *testing.T) {
	gr := fluxtest.GitRepository("https://example.com/fleet.git", sha)
	ks := fluxtest.Kustomization("./releases", sha)
	with := func(generation int64, conditions ...metav1.Condition) *helmv2.HelmRelease {
		hr := fluxtest.HelmRelease(t, releaseManifest)
		hr.Generation = generation
		hr.Status.Conditions = conditions
		return hr
	}
	d := fluxtest.Rendered(t, with(1), manifest)

	t.Run("DSC-16 an upgrade that failed and was rolled back", func(t *testing.T) {
		hr := with(2,
			cond(helmv2.ReleasedCondition, metav1.ConditionFalse, helmv2.UpgradeFailedReason, upgradeFailed, 2),
			cond(helmv2.RemediatedCondition, metav1.ConditionTrue, helmv2.RollbackSucceededReason, rolledBack, 2),
			cond(meta.ReadyCondition, metav1.ConditionFalse, helmv2.RollbackSucceededReason, rolledBack, 2),
			cond(meta.ReconcilingCondition, metav1.ConditionTrue, meta.ProgressingWithRetryReason, "retrying", 2),
		)
		// helm-controller has not finished with it, and will try again.
		hr.Status.ObservedGeneration = 1
		src := discover(t, d, hr, gr, ks)
		if src.InSync || !src.Applied() || !src.Writable() {
			t.Fatalf("src = %+v", src)
		}
		// Why it failed, then what became of it.
		if want := upgradeFailed + ". " + rolledBack; src.ReleaseFailed != want {
			t.Fatalf("message = %q, want %q", src.ReleaseFailed, want)
		}
	})

	t.Run("DSC-16 one that was given up, with nothing rolled back", func(t *testing.T) {
		hr := with(2,
			cond(helmv2.ReleasedCondition, metav1.ConditionFalse, helmv2.UpgradeFailedReason, upgradeFailed, 2),
			cond(meta.ReadyCondition, metav1.ConditionFalse, helmv2.UpgradeFailedReason, upgradeFailed, 2),
			cond(meta.StalledCondition, metav1.ConditionTrue, "RetriesExceeded", "Failed to upgrade after 1 attempt(s)", 2),
		)
		hr.Status.ObservedGeneration = 2
		if src := discover(t, d, hr, gr, ks); src.InSync || src.ReleaseFailed != upgradeFailed {
			t.Fatalf("src = %+v", src)
		}
	})

	t.Run("DSC-16 Ready alone says it, with its reason when it has no message", func(t *testing.T) {
		hr := with(1, cond(meta.ReadyCondition, metav1.ConditionFalse, helmv2.ArtifactFailedReason, "", 1))
		if got := flux.ReleaseFailure(hr); got != helmv2.ArtifactFailedReason {
			t.Fatalf("message = %q", got)
		}
		hr = with(1, cond(meta.ReadyCondition, metav1.ConditionFalse, helmv2.TestFailedReason, "Helm test failed", 1))
		if got := flux.ReleaseFailure(hr); got != "Helm test failed" {
			t.Fatalf("message = %q", got)
		}
	})

	t.Run("DSC-16 still upgrading is not failed", func(t *testing.T) {
		for name, hr := range map[string]*helmv2.HelmRelease{
			"an upgrade under way": with(2,
				cond(meta.ReadyCondition, metav1.ConditionUnknown, meta.ProgressingReason, "Running 'upgrade' action with timeout of 5m0s", 2),
				cond(meta.ReconcilingCondition, metav1.ConditionTrue, meta.ProgressingReason, "Running 'upgrade' action with timeout of 5m0s", 2)),
			// What it says is about the generation before: it has not looked yet.
			"a failure of an earlier generation": with(3,
				cond(helmv2.ReleasedCondition, metav1.ConditionFalse, helmv2.UpgradeFailedReason, upgradeFailed, 2),
				cond(meta.ReadyCondition, metav1.ConditionFalse, helmv2.UpgradeFailedReason, upgradeFailed, 2)),
			"an attempt announced": with(2,
				cond(meta.ReadyCondition, metav1.ConditionFalse, meta.ProgressingWithRetryReason, "retrying", 2)),
			"a wait for a dependency": with(2,
				cond(meta.ReadyCondition, metav1.ConditionFalse, meta.DependencyNotReadyReason, "dependency 'default/redis' is not ready", 2)),
			"a wait for the chart": with(2,
				cond(meta.ReadyCondition, metav1.ConditionFalse, "SourceNotReady", "OCIRepository 'default/podinfo' is not ready", 2)),
			"no conditions yet": with(1),
		} {
			src := discover(t, d, hr, gr, ks)
			if src.InSync || src.ReleaseFailed != "" {
				t.Errorf("%s: in sync %v, failed %q", name, src.InSync, src.ReleaseFailed)
			}
		}
	})

	t.Run("DSC-16 a release that is in sync has not failed", func(t *testing.T) {
		if src := discover(t, d, fluxtest.HelmRelease(t, releaseManifest), gr, ks); !src.InSync || src.ReleaseFailed != "" {
			t.Fatalf("src = %+v", src)
		}
	})

	t.Run("DSC-16 a failed release the Kustomization is behind on has not been applied", func(t *testing.T) {
		hr := with(1, cond(meta.ReadyCondition, metav1.ConditionFalse, helmv2.UpgradeFailedReason, upgradeFailed, 1))
		behind := ks.DeepCopy()
		behind.Status.LastAppliedRevision = "main@sha1:older"
		if src := discover(t, d, hr, gr, behind); src.Applied() || src.ReleaseFailed == "" {
			t.Fatalf("src = %+v", src)
		}
	})
}

const twoContainers = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: NAME
  namespace: default
spec:
  template:
    spec:
      initContainers:
        - name: migrate
          image: ghcr.io/stefanprodan/podinfo:6.5.0
      containers:
        - name: app
          image: ghcr.io/stefanprodan/podinfo:6.5.0
        - name: cache
          image: redis:7.2.0
`

// Spec: DSC-17 — containers that one HelmRelease renders and that run the
// same image have one place in its values; the first holds it.
func TestSharedLines(t *testing.T) {
	hr := fluxtest.HelmRelease(t, releaseManifest)
	rendered := func(name string, edit ...func(string) string) *flux.Workload {
		m := strings.Replace(twoContainers, "NAME", name, 1)
		for _, e := range edit {
			m = e(m)
		}
		return flux.ForDeployment(fluxtest.Rendered(t, hr, m))
	}
	regular := func(w *flux.Workload) []string { return w.Regular }
	all := func(w *flux.Workload) []string { return w.Lines() }
	want := func(t *testing.T, got map[*flux.Workload]map[string]flux.Holder, w *flux.Workload, shares map[string]flux.Holder) {
		t.Helper()
		if !reflect.DeepEqual(got[w], shares) {
			t.Fatalf("%s shares %v, want %v", w.Name(), got[w], shares)
		}
	}

	t.Run("DSC-17 the first Deployment by name holds, whatever the order given", func(t *testing.T) {
		web, worker := rendered("web"), rendered("worker")
		got := flux.SharedLines([]*flux.Workload{worker, web}, regular)
		want(t, got, web, nil)
		want(t, got, worker, map[string]flux.Holder{
			"app":   {Kind: "Deployment", Name: "web", Container: "app"},
			"cache": {Kind: "Deployment", Name: "web", Container: "cache"},
		})
		if h := got[worker]["app"]; h.PolicyName() != "web-app" || h.String() != "web/app" {
			t.Fatalf("holder = %+v, policy %s", h, h.PolicyName())
		}
	})

	t.Run("DSC-17 two containers of one Deployment share too, in the order they are selected", func(t *testing.T) {
		web := rendered("web")
		got := flux.SharedLines([]*flux.Workload{web}, all)
		want(t, got, web, map[string]flux.Holder{"migrate": {Kind: "Deployment", Name: "web", Container: "app"}})
	})

	t.Run("DSC-17 only containers that get a policy hold or share", func(t *testing.T) {
		web, worker := rendered("web"), rendered("worker")
		// The annotations select the cache alone.
		got := flux.SharedLines([]*flux.Workload{web, worker}, func(w *flux.Workload) []string { return []string{"cache"} })
		want(t, got, worker, map[string]flux.Holder{"cache": {Kind: "Deployment", Name: "web", Container: "cache"}})
		// Nothing of web is selected: worker holds its own.
		got = flux.SharedLines([]*flux.Workload{web, worker}, func(w *flux.Workload) []string {
			if w.Name() == "web" {
				return nil
			}
			return w.Regular
		})
		want(t, got, worker, nil)
	})

	t.Run("DSC-17 another tag, another release, another namespace or no release is another place", func(t *testing.T) {
		web := rendered("web")
		older := rendered("worker", func(m string) string {
			return strings.Replace(m, "- name: app\n          image: ghcr.io/stefanprodan/podinfo:6.5.0", "- name: app\n          image: ghcr.io/stefanprodan/podinfo:6.4.0", 1)
		})
		got := flux.SharedLines([]*flux.Workload{web, older}, regular)
		want(t, got, older, map[string]flux.Holder{"cache": {Kind: "Deployment", Name: "web", Container: "cache"}})

		other := rendered("worker")
		other.Object.GetLabels()[flux.HelmNameLabel] = "another"
		elsewhere := rendered("worker", func(m string) string { return strings.Replace(m, "namespace: default", "namespace: staging", 1) })
		plain := flux.ForDeployment(fluxtest.Deployment(t, strings.Replace(twoContainers, "NAME", "worker", 1)))
		for name, w := range map[string]*flux.Workload{"another release": other, "another namespace": elsewhere, "not rendered": plain} {
			if got := flux.SharedLines([]*flux.Workload{web, w}, regular); len(got) != 0 {
				t.Errorf("%s: shares %v", name, got)
			}
		}
		if plain.Release().Name != "" || web.Release().String() != "releases/podinfo" {
			t.Fatalf("releases: %v, %v", plain.Release(), web.Release())
		}
	})
}
