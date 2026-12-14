package web

import (
	"net/http"
	"strings"
	"testing"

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
