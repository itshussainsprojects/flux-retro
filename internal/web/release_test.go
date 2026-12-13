package web

import (
	"net/http"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

const releaseChartFile = "apps/release-chart.yaml"

// ledRelease is a HelmRelease releases/podinfo whose values name one image
// and whose chart is the OCIRepository default/podinfo-chart.
func ledRelease(tag string, ann ...string) string {
	return `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: podinfo
  namespace: releases
` + annotated(ann) + `spec:
  targetNamespace: default
  chartRef:
    kind: OCIRepository
    name: podinfo-chart
    namespace: default
  values:
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: ` + tag + `
`
}

func releaseChartManifest(ref string, ann ...string) string {
	return ociChart("default", "podinfo-chart", "oci://ghcr.io/stefanprodan/charts/podinfo", ref, ann...)
}

// newReleaseEnv is a cluster with that release, in Git and applied. It
// renders two Deployments: default/chart, whose image the values name, and
// default/sidecar, whose image is the chart's own.
func newReleaseEnv(t *testing.T, chart, release string) *env {
	t.Helper()
	e := newEnv(t)
	e.remote.Push("add a release and its chart", map[string]string{chartFile: release, releaseChartFile: chart})
	hr := fluxtest.HelmRelease(t, release)
	for _, o := range []client.Object{
		hr, fluxtest.Chart(t, chart),
		fluxtest.Rendered(t, hr, manifest("chart", "default", "ghcr.io/stefanprodan/podinfo:6.5.0")),
		fluxtest.Rendered(t, hr, manifest("sidecar", "default", "ghcr.io/acme/proxy:1.0.0")),
	} {
		if err := e.c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())
	return e
}

func (e *env) syncReleaseAndChart() {
	e.t.Helper()
	fluxtest.Sync(e.t, e.c, e.remote.SHA())
	fluxtest.SyncRelease(e.t, e.c, e.remote.SHA(), e.remote.File(chartFile))
	fluxtest.SyncChart(e.t, e.c, e.remote.SHA(), e.remote.File(releaseChartFile))
}

// Spec: WEB-19 WEB-20 WEB-21 — a HelmRelease is upgraded one way: through
// its chart or through an image tag in its values.
func TestReleaseIsUpgradedOneWay(t *testing.T) {
	const marker = `6.5.0 # {"$imagepolicy": "default:chart-app:tag"}`
	e := newReleaseEnv(t, releaseChartManifest(`tag: "6.5.0"`), ledRelease("6.5.0"))
	chartPath := ofKind(auto("podinfo-chart"), flux.KindChart)

	t.Run("WEB-19 a rendered Deployment names its release's chart and where its image is decided", func(t *testing.T) {
		w := e.workloads("jane")["default/chart"]
		if w.Chart == nil || w.Chart.Namespace != "default" || w.Chart.Name != "podinfo-chart" || w.Chart.Automated || w.Chart.Follows != "" {
			t.Fatalf("chart = %+v", w.Chart)
		}
		if w.Containers[0].ChartDefault {
			t.Error("the values name this image, and it reads as the chart's own")
		}
		if side := e.workloads("jane")["default/sidecar"]; side.Chart == nil || !side.Containers[0].ChartDefault {
			t.Errorf("an image the values do not name: %+v, chart %+v", side.Containers[0], side.Chart)
		}
		if plain := e.workloads("jane")["default/behind"]; plain.Chart != nil || plain.Containers[0].ChartDefault {
			t.Errorf("a Deployment no chart renders: %+v", plain)
		}
	})

	t.Run("WEB-20 with the chart not automated, an image tag may be", func(t *testing.T) {
		r := e.do("PUT", auto("chart"), "jane", map[string]any{"automated": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), ledRelease(marker, P+`automated: "true"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		e.syncReleaseAndChart()
	})

	t.Run("WEB-21 a release that cannot join the commit is named in the plan", func(t *testing.T) {
		// Cora may patch the chart and not the HelmRelease.
		r := e.do("PUT", chartPath+"&dryRun=true", "cora", map[string]any{"automated": true})
		if r.status != http.StatusOK {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		var out struct{ Plans []Plan }
		decodeInto(t, r, &out)
		if len(out.Plans) != 1 || len(out.Plans[0].Notes) != 1 || len(out.Plans[0].Workloads) != 1 {
			t.Fatalf("plans = %+v", out.Plans)
		}
		note := out.Plans[0].Notes[0]
		if !strings.Contains(note, "image tag of HelmRelease releases/podinfo stays automated") || !strings.Contains(note, "one way") {
			t.Errorf("note = %q", note)
		}
		if strings.Contains(out.Plans[0].Subject, "not the image tag") {
			t.Errorf("subject = %q", out.Plans[0].Subject)
		}
	})

	t.Run("WEB-21 automating the chart ends the image tag automation in the same commit", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("PUT", chartPath, "jane", map[string]any{"automated": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if e.remote.Commits() != n+1 {
			t.Fatalf("commits = %d, want one more than %d", e.remote.Commits(), n)
		}
		wantChart := releaseChartManifest(`tag: "6.5.0" # {"$imagepolicy": "default:podinfo-chart.chart:tag"}`, P+`automated: "true"`)
		if got := e.remote.File(releaseChartFile); got != wantChart {
			t.Fatalf("chart:\n%s", got)
		}
		if got, want := e.remote.File(chartFile), ledRelease("6.5.0", P+`automated: "false"`); got != want {
			t.Fatalf("release: the marker and the automation should be gone:\n%s", got)
		}
		msg := e.remote.Head().Message
		for _, want := range []string{
			"automate chart default/podinfo-chart, not the image tag of releases/podinfo",
			"Workload: OCIRepository default/podinfo-chart", "Workload: Deployment default/chart",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("message lacks %q:\n%s", want, msg)
			}
		}
		e.syncReleaseAndChart()
		w := e.workloads("jane")["default/chart"]
		if w.Automated || !w.Tracked || w.Chart == nil || !w.Chart.Automated {
			t.Fatalf("after: workload = %+v, chart = %+v", w, w.Chart)
		}
	})

	t.Run("WEB-20 with the chart automated, an image tag is not automated as well", func(t *testing.T) {
		n := e.remote.Commits()
		for _, name := range []string{"chart", "sidecar"} {
			r := e.do("PUT", auto(name), "jane", map[string]any{"automated": true})
			if r.status != http.StatusConflict || r.errorCode(t) != "ChartAutomated" {
				t.Fatalf("%s: status = %d: %s", name, r.status, r.body)
			}
			if !strings.Contains(string(r.body), "default/podinfo-chart is automated") {
				t.Errorf("%s: the refusal does not name the chart: %s", name, r.body)
			}
		}
		if e.remote.Commits() != n {
			t.Fatal("a commit was made")
		}
	})

	t.Run("WEB-20 what is there can still be changed and taken away", func(t *testing.T) {
		r := e.do("POST", image("chart"), "jane", map[string]any{"container": "app", "tag": "6.6.0"})
		if r.status != http.StatusAccepted {
			t.Fatalf("a tag by hand: status = %d: %s", r.status, r.body)
		}
		e.syncReleaseAndChart()
		r = e.do("DELETE", auto("chart"), "jane", nil)
		if r.status != http.StatusAccepted {
			t.Fatalf("untrack: status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), ledRelease("6.6.0"); got != want {
			t.Fatalf("release:\n%s", got)
		}
	})
}

// Spec: WEB-20 — a chart that follows a range upgrades its release already.
func TestReleaseWhoseChartFollowsARange(t *testing.T) {
	e := newReleaseEnv(t, releaseChartManifest(`semver: "6.x"`), ledRelease("6.5.0"))
	if w := e.workloads("jane")["default/chart"]; w.Chart == nil || w.Chart.Follows != "6.x" || w.Chart.Automated {
		t.Fatalf("WEB-19 chart = %+v", w.Chart)
	}
	r := e.do("PUT", auto("chart"), "jane", map[string]any{"automated": true})
	if r.status != http.StatusConflict || r.errorCode(t) != "ChartAutomated" || !strings.Contains(string(r.body), "follows the range 6.x") {
		t.Fatalf("status = %d: %s", r.status, r.body)
	}
	// Tracking only shows what is there; it is not refused.
	r = e.do("PUT", auto("chart"), "jane", map[string]any{"automated": false})
	if r.status != http.StatusAccepted {
		t.Fatalf("track: status = %d: %s", r.status, r.body)
	}
}
