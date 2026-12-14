package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

const chartFile = "apps/chart.yaml"

func chartRelease(tag string, ann ...string) string {
	a := ""
	if len(ann) > 0 {
		a = "  annotations:\n"
		for _, line := range ann {
			a += "    " + line + "\n"
		}
	}
	return `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: podinfo
  namespace: releases
` + a + `spec:
  targetNamespace: default
  values:
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: ` + tag + `
`
}

// newHelmEnv adds to the usual cluster a HelmRelease releases/podinfo, in
// Git and applied, whose chart renders the Deployment default/chart.
func newHelmEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	release := chartRelease("6.5.0")
	e.remote.Push("add a HelmRelease", map[string]string{chartFile: release})
	hr := fluxtest.HelmRelease(t, release)
	d := fluxtest.Rendered(t, hr, manifest("chart", "default", "ghcr.io/stefanprodan/podinfo:6.5.0"))
	if err := e.c.Create(t.Context(), hr); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Create(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())
	return e
}

func (e *env) syncChart() {
	e.t.Helper()
	fluxtest.SyncRelease(e.t, e.c, e.remote.SHA(), e.remote.File(chartFile))
}

// Spec: WEB-2 ANN-18 AUTHZ-5 — a workload a chart renders is listed with its
// HelmRelease, and changed through it.
func TestHelmReleaseWorkload(t *testing.T) {
	e := newHelmEnv(t)

	t.Run("WEB-2 the row is the Deployment and names its HelmRelease", func(t *testing.T) {
		w, ok := e.workloads("jane")["default/chart"]
		if !ok {
			t.Fatal("not listed")
		}
		if !w.Source.Writable || w.Source.HelmRelease != "releases/podinfo" || w.Source.Kustomization != "flux-system/apps" {
			t.Fatalf("source = %+v", w.Source)
		}
		if w.Tracked || !w.InSync || !w.CanWrite {
			t.Fatalf("workload = %+v", w)
		}
	})

	t.Run("AUTHZ-5 patching the Deployment is not enough: the HelmRelease is what changes", func(t *testing.T) {
		if w := e.workloads("dana")["default/chart"]; w.CanWrite {
			t.Fatal("dana may write")
		}
		if w := e.workloads("dana")["default/behind"]; !w.CanWrite {
			t.Fatal("dana may not write a plain Deployment")
		}
		n := e.remote.Commits()
		r := e.do("PUT", auto("chart"), "dana", map[string]any{"automated": false})
		if r.status != http.StatusForbidden || !strings.Contains(string(r.body), "HelmRelease releases/podinfo") {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if e.remote.Commits() != n {
			t.Fatal("a commit was made")
		}
	})

	t.Run("ANN-18 WEB-4 tracking writes the annotation on the HelmRelease", func(t *testing.T) {
		r := e.do("PUT", auto("chart"), "jane", map[string]any{"automated": false})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), chartRelease("6.5.0", P+`automated: "false"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		if msg := e.remote.Head().Message; !strings.Contains(msg, "Workload: Deployment default/chart") {
			t.Errorf("message = %q", msg)
		}
		e.syncChart()
		if w := e.workloads("jane")["default/chart"]; !w.Tracked || w.Automated {
			t.Fatalf("workload = %+v", w)
		}
	})

	t.Run("WEB-6 LOC-13 a chosen tag is written on the tag line of the values", func(t *testing.T) {
		r := e.do("POST", image("chart"), "jane", map[string]any{"container": "app", "tag": "6.6.0"})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), chartRelease("6.6.0", P+`automated: "false"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		e.syncChart()
		fluxtest.Run(t, e.c, types.NamespacedName{Namespace: "default", Name: "chart"}, "app", "ghcr.io/stefanprodan/podinfo:6.6.0")
	})

	t.Run("ANN-18 WEB-4 automating adds the marker; the lock is read from the HelmRelease", func(t *testing.T) {
		r := e.do("PUT", auto("chart"), "jane", map[string]any{"automated": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		want := chartRelease(`6.6.0 # {"$imagepolicy": "default:chart-app:tag"}`, P+`automated: "true"`)
		if got := e.remote.File(chartFile); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		e.syncChart()
		// Automated now, as the HelmRelease says: a tag by hand is refused.
		r = e.do("POST", image("chart"), "jane", map[string]any{"container": "app", "tag": "6.7.0"})
		if r.status != http.StatusConflict || r.errorCode(t) != "Automated" {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})

	t.Run("WEB-5 untracking clears the HelmRelease", func(t *testing.T) {
		r := e.do("DELETE", auto("chart"), "jane", nil)
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), chartRelease("6.6.0"); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
	})
}

// Spec: DSC-2 — a Helm release that is not a HelmRelease here stays as it
// was: shown, with a reason, and refused.
func TestHelmManagedWithoutHelmRelease(t *testing.T) {
	e := newHelmEnv(t)
	hr := fluxtest.HelmRelease(t, chartRelease("6.5.0"))
	if err := e.c.Delete(t.Context(), hr); err != nil {
		t.Fatal(err)
	}
	w := e.workloads("jane")["default/chart"]
	if w.Source.Writable || w.Source.Reason != "HelmManaged" {
		t.Fatalf("source = %+v", w.Source)
	}
	r := e.do("PUT", auto("chart"), "jane", map[string]any{"automated": true})
	if r.status != http.StatusConflict || r.errorCode(t) != "HelmManaged" {
		t.Fatalf("status = %d: %s", r.status, r.body)
	}
}

const (
	upgradeFailed = "Helm upgrade failed for release default/podinfo with chart podinfo@6.5.4: context deadline exceeded"
	rolledBack    = "Helm rollback to previous release default/podinfo.v3 with chart podinfo@6.5.4 succeeded"
)

// releaseReports plays helm-controller: it sets what the HelmRelease
// reports about its one generation.
func (e *env) releaseReports(conditions ...metav1.Condition) {
	e.t.Helper()
	ctx := context.Background()
	var hr helmv2.HelmRelease
	if err := e.c.Get(ctx, types.NamespacedName{Namespace: "releases", Name: "podinfo"}, &hr); err != nil {
		e.t.Fatal(err)
	}
	for i := range conditions {
		conditions[i].ObservedGeneration = hr.Generation
	}
	hr.Status.Conditions = conditions
	if err := e.c.Update(ctx, &hr); err != nil {
		e.t.Fatal(err)
	}
}

// Spec: DSC-16 CTL-17 — a release whose upgrade failed is told from one that
// is still being upgraded: the row and the plan say so, and a change is not
// refused for what runs.
func TestFailedRelease(t *testing.T) {
	// Git asks for 6.6.0 and Flux has applied that; the cluster runs 6.5.0.
	setup := func(t *testing.T) *env {
		e := newHelmEnv(t)
		e.remote.Push("upgrade podinfo", map[string]string{chartFile: chartRelease("6.6.0")})
		e.syncChart()
		return e
	}
	fail := func(e *env) {
		e.releaseReports(
			metav1.Condition{Type: helmv2.ReleasedCondition, Status: metav1.ConditionFalse, Reason: helmv2.UpgradeFailedReason, Message: upgradeFailed},
			metav1.Condition{Type: meta.ReadyCondition, Status: metav1.ConditionFalse, Reason: helmv2.RollbackSucceededReason, Message: rolledBack},
		)
	}
	notes := func(t *testing.T, r response) []string {
		t.Helper()
		if r.status != http.StatusOK {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		var got struct{ Plans []Plan }
		decodeInto(t, r, &got)
		if len(got.Plans) != 1 {
			t.Fatalf("plans = %+v", got.Plans)
		}
		return got.Plans[0].Notes
	}
	automate := map[string]any{"automated": true}

	t.Run("DSC-16 a release still being upgraded has not failed, and CTL-4 holds", func(t *testing.T) {
		e := setup(t)
		e.releaseReports(metav1.Condition{
			Type: meta.ReadyCondition, Status: metav1.ConditionUnknown, Reason: meta.ProgressingReason,
			Message: "Running 'upgrade' action with timeout of 5m0s",
		})
		w := e.workloads("jane")["default/chart"]
		if w.InSync || w.Source.ReleaseFailed != "" {
			t.Fatalf("inSync = %v, source = %+v", w.InSync, w.Source)
		}
		r := e.do("PUT", auto("chart")+"?dryRun=true", "jane", automate)
		if r.status != http.StatusUnprocessableEntity || r.errorCode(t) != "ImageMismatch" {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})

	t.Run("DSC-16 WEB-2 the row carries the failure and its message", func(t *testing.T) {
		e := setup(t)
		fail(e)
		w := e.workloads("jane")["default/chart"]
		if w.InSync {
			t.Fatal("a failed release is in sync")
		}
		for _, part := range []string{upgradeFailed, rolledBack} {
			if !strings.Contains(w.Source.ReleaseFailed, part) {
				t.Fatalf("releaseFailed %q does not say %q", w.Source.ReleaseFailed, part)
			}
		}
	})

	t.Run("DSC-16 WEB-12 the plan of a change says that the release failed, with the message", func(t *testing.T) {
		e := setup(t)
		if got := notes(t, e.do("POST", image("chart")+"?dryRun=true", "jane", map[string]any{"container": "app", "tag": "6.6.1"})); len(got) != 0 {
			t.Fatalf("notes for a release that has not failed: %q", got)
		}
		fail(e)
		for _, r := range []response{
			e.do("PUT", auto("chart")+"?dryRun=true", "jane", automate),
			e.do("POST", image("chart")+"?dryRun=true", "jane", map[string]any{"container": "app", "tag": "6.6.1"}),
		} {
			got := notes(t, r)
			if len(got) != 1 {
				t.Fatalf("notes = %q", got)
			}
			for _, part := range []string{"HelmRelease releases/podinfo has failed", upgradeFailed, rolledBack, "not held back"} {
				if !strings.Contains(got[0], part) {
					t.Fatalf("note %q does not say %q", got[0], part)
				}
			}
		}
	})

	t.Run("CTL-17 GIT-10 a marker is set although Git is ahead of what runs", func(t *testing.T) {
		e := setup(t)
		fail(e)
		r := e.do("PUT", auto("chart"), "jane", automate)
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		want := chartRelease(`6.6.0 # {"$imagepolicy": "default:chart-app:tag"}`, P+`automated: "true"`)
		if got := e.remote.File(chartFile); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
	})

	t.Run("DSC-16 WEB-6 a tag is written for a release that has failed", func(t *testing.T) {
		e := setup(t)
		fail(e)
		r := e.do("POST", image("chart"), "jane", map[string]any{"container": "app", "tag": "6.6.1"})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), chartRelease("6.6.1"); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		// The pending change does not hide the failure (WEB-9).
		w := e.workloads("jane")["default/chart"]
		if w.Pending == nil || w.Source.ReleaseFailed == "" {
			t.Fatalf("pending = %+v, source = %+v", w.Pending, w.Source)
		}
	})
}

// Spec: FLX-21 DSC-17 — the second Deployment of a release on one values
// line is shown with the first one's policy and changed through its marker.
func TestTwoDeploymentsOnOneValuesLine(t *testing.T) {
	const podinfo = "ghcr.io/stefanprodan/podinfo"
	e := newHelmEnv(t)
	hr := fluxtest.HelmRelease(t, chartRelease("6.5.0"))
	worker := fluxtest.Rendered(t, hr, manifest("chart-worker", "default", podinfo+":6.5.0"))
	if err := e.c.Create(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	app := func(t *testing.T, name string) Container {
		t.Helper()
		w, ok := e.workloads("jane")["default/"+name]
		if !ok || len(w.Containers) != 1 {
			t.Fatalf("workload %s = %+v", name, w)
		}
		return w.Containers[0]
	}
	marked := `6.5.0 # {"$imagepolicy": "default:chart-app:tag"}`

	t.Run("DSC-17 FLX-13 nothing is shared where no container gets a policy", func(t *testing.T) {
		if c := app(t, "chart-worker"); c.SharedWith != "" || c.Latest != "" {
			t.Fatalf("container = %+v", c)
		}
	})

	// The one policy of the line: the first Deployment's.
	p := policy("chart-app", "podinfo", "6.7.1", ready(metav1.ConditionTrue, "Succeeded", ""))
	p.Spec.Policy.SemVer = &imagev1.SemVerPolicy{Range: "*"}
	if err := e.c.Create(t.Context(), p); err != nil {
		t.Fatal(err)
	}

	t.Run("FLX-21 WEB-2 the second is shown with the first one's policy", func(t *testing.T) {
		if c := app(t, "chart"); c.SharedWith != "" || c.Latest != "6.7.1" {
			t.Fatalf("the holder = %+v", c)
		}
		c := app(t, "chart-worker")
		if c.SharedWith != "chart/app" || c.Latest != "6.7.1" || c.Status != StatusUpdateAvailable {
			t.Fatalf("container = %+v", c)
		}
		if len(c.Candidates) == 0 || c.Candidates[0] != "6.7.1" {
			t.Fatalf("candidates = %v", c.Candidates)
		}
	})

	t.Run("FLX-21 WEB-16 the plan names the version the first one's policy selects", func(t *testing.T) {
		r := e.do("PUT", auto("chart-worker")+"?dryRun=true", "jane", map[string]any{"automated": true})
		if r.status != http.StatusOK {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		var got struct{ Plans []Plan }
		decodeInto(t, r, &got)
		want := Rollout{Workload: "default/chart-worker", Container: "app", Image: podinfo, From: "6.5.0", To: "6.7.1", By: ByAutomation, Policy: "semver:*"}
		if len(got.Plans) != 1 || len(got.Plans[0].Rollout) != 1 || got.Plans[0].Rollout[0] != want {
			t.Fatalf("plans = %+v", got.Plans)
		}
	})

	t.Run("FLX-21 WEB-4 automating through the second sets the first one's marker", func(t *testing.T) {
		r := e.do("PUT", auto("chart-worker"), "jane", map[string]any{"automated": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), chartRelease(marked, P+`automated: "true"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		e.syncChart()
		c := app(t, "chart-worker")
		if c.SharedWith != "chart/app" || !c.Selected || c.Policy != "semver:*" || c.Status != StatusAutomated {
			t.Fatalf("container = %+v", c)
		}
	})

	t.Run("FLX-21 the marker is not someone else's, for either Deployment", func(t *testing.T) {
		n := e.remote.Commits()
		for _, name := range []string{"chart-worker", "chart"} {
			r := e.do("PUT", auto(name), "jane", map[string]any{"automated": true})
			if r.status != http.StatusOK || r.json(t)["changed"] != false {
				t.Fatalf("%s: status = %d: %s", name, r.status, r.body)
			}
		}
		if e.remote.Commits() != n {
			t.Fatal("a commit was made")
		}
	})

	t.Run("FLX-21 WEB-11 locking through the second takes the first one's marker away, unlocking sets it", func(t *testing.T) {
		r := e.do("PUT", lock("chart-worker"), "jane", map[string]any{"locked": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got := e.remote.File(chartFile); strings.Contains(got, "$imagepolicy") || !strings.Contains(got, "tag: 6.5.0\n") {
			t.Fatalf("remote file:\n%s", got)
		}
		e.syncChart()
		r = e.do("PUT", lock("chart-worker"), "jane", map[string]any{"locked": false})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), chartRelease(marked, P+`automated: "true"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		e.syncChart()
	})

	t.Run("FLX-21 WEB-5 untracking through the second removes it", func(t *testing.T) {
		r := e.do("DELETE", auto("chart-worker"), "jane", nil)
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), chartRelease("6.5.0"); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
	})

	t.Run("DSC-17 the same image at another tag does not share", func(t *testing.T) {
		fluxtest.Run(t, e.c, types.NamespacedName{Namespace: "default", Name: "chart-worker"}, "app", podinfo+":6.4.0")
		if c := app(t, "chart-worker"); c.SharedWith != "" {
			t.Fatalf("container = %+v", c)
		}
	})
}
