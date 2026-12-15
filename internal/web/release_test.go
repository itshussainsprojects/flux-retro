package web

import (
	"net/http"
	"strings"
	"testing"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/locate"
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
		madeFrom(t, hr),
	} {
		if err := e.c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())
	return e
}

// madeFrom is what an operator makes from a custom resource the release
// renders: it carries the release's labels and runs the chart's image, and
// sorts first, but the release did not render it (DSC-20).
func madeFrom(t *testing.T, hr *helmv2.HelmRelease) client.Object {
	t.Helper()
	controller := true
	d := fluxtest.Rendered(t, hr, manifest("alertmanager", "default", "ghcr.io/stefanprodan/podinfo:6.5.0"))
	d.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "monitoring.example.com/v1", Kind: "Alertmanager", Name: "main", UID: "uid-am", Controller: &controller}})
	return d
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

// unpinned is ledRelease with the tag taken out of its values.
func unpinned(ann ...string) string {
	return strings.Replace(ledRelease("GONE", ann...), "      tag: GONE\n", "", 1)
}

// Spec: WEB-22 GIT-18 — choosing the chart can take the image's tag out of
// the release's values, so that the chart decides the image.
func TestChartTakesTheImageOver(t *testing.T) {
	const marker = `6.5.0 # {"$imagepolicy": "default:chart-app:tag"}`
	e := newReleaseEnv(t, releaseChartManifest(`tag: "6.5.0"`), ledRelease("6.5.0"))
	chartPath := ofKind(auto("podinfo-chart"), flux.KindChart)
	both := map[string]any{"automated": true, "unpin": true}

	t.Run("WEB-19 the values say how they decide each tag", func(t *testing.T) {
		ws := e.workloads("jane")
		if c := ws["default/chart"].Containers[0]; c.Pin != "tag" || c.ChartDefault {
			t.Errorf("a tag of its own: %+v", c)
		}
		if c := ws["default/sidecar"].Containers[0]; c.Pin != "" || !c.ChartDefault {
			t.Errorf("an image the values do not name: %+v", c)
		}
	})

	t.Run("WEB-22 unpin goes with automating a chart, and nothing else", func(t *testing.T) {
		n := e.remote.Commits()
		for name, r := range map[string]response{
			"an image tag":           e.do("PUT", auto("chart"), "jane", both),
			"a chart only tracked":   e.do("PUT", chartPath, "jane", map[string]any{"automated": false, "unpin": true}),
			"a chart, as a dry run ": e.do("PUT", chartPath+"&dryRun=true", "jane", map[string]any{"automated": false, "unpin": true}),
		} {
			if r.status != http.StatusBadRequest {
				t.Errorf("%s: status = %d: %s", name, r.status, r.body)
			}
		}
		if e.remote.Commits() != n {
			t.Fatal("a commit was made")
		}
	})

	t.Run("WEB-22 the plan says the image will come from the chart", func(t *testing.T) {
		r := e.do("PUT", chartPath+"&dryRun=true", "jane", both)
		if r.status != http.StatusOK {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		var out struct{ Plans []Plan }
		decodeInto(t, r, &out)
		if len(out.Plans) != 1 {
			t.Fatalf("plans = %+v", out.Plans)
		}
		p := out.Plans[0]
		if want := "flux-retro: automate chart default/podinfo-chart and let it decide the image of releases/podinfo"; p.Subject != want {
			t.Errorf("subject = %q", p.Subject)
		}
		var handed *Rollout
		for i, ro := range p.Rollout {
			if ro.By == ByChart {
				handed = &p.Rollout[i]
			}
		}
		if handed == nil || handed.Workload != "default/chart" || handed.Container != "app" || handed.From != "6.5.0" || handed.To != "" {
			t.Errorf("rollout = %+v", p.Rollout)
		}
		removed := false
		for _, f := range p.Files {
			for _, l := range f.Lines {
				removed = removed || (f.Path == chartFile && l.Op == "-" && strings.TrimSpace(l.Text) == "tag: 6.5.0")
			}
		}
		if !removed {
			t.Errorf("the plan does not show the tag's line going: %+v", p.Files)
		}
	})

	t.Run("WEB-22 a release that cannot join keeps its tag, and the plan says so", func(t *testing.T) {
		// Cora may patch the chart and not the HelmRelease.
		r := e.do("PUT", chartPath+"&dryRun=true", "cora", both)
		if r.status != http.StatusOK {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		var out struct{ Plans []Plan }
		decodeInto(t, r, &out)
		if len(out.Plans) != 1 || len(out.Plans[0].Notes) != 1 || len(out.Plans[0].Workloads) != 1 {
			t.Fatalf("plans = %+v", out.Plans)
		}
		if note := out.Plans[0].Notes[0]; !strings.Contains(note, "values of HelmRelease releases/podinfo keep deciding the tag of ghcr.io/stefanprodan/podinfo") {
			t.Errorf("note = %q", note)
		}
		if strings.Contains(out.Plans[0].Subject, "decide") {
			t.Errorf("subject = %q", out.Plans[0].Subject)
		}
	})

	t.Run("WEB-22 GIT-18 one commit automates the chart, ends the image tag's automation and removes the tag", func(t *testing.T) {
		if r := e.do("PUT", auto("chart"), "jane", map[string]any{"automated": true}); r.status != http.StatusAccepted {
			t.Fatalf("automating the image tag first: status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), ledRelease(marker, P+`automated: "true"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		e.syncReleaseAndChart()

		n := e.remote.Commits()
		r := e.do("PUT", chartPath, "jane", both)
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
		// No tag is left for the release's own policy to follow, so its
		// annotations go as well.
		if got, want := e.remote.File(chartFile), unpinned(); got != want {
			t.Fatalf("release: the tag, its marker and flux-retro's annotations should be gone:\n%s", got)
		}
		msg := e.remote.Head().Message
		for _, want := range []string{
			"automate chart default/podinfo-chart and let it decide the image of releases/podinfo",
			"Workload: OCIRepository default/podinfo-chart", "Workload: Deployment default/chart",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("message lacks %q:\n%s", want, msg)
			}
		}
		e.syncReleaseAndChart()
		w := e.workloads("jane")["default/chart"]
		if w.Automated || w.Tracked || w.Chart == nil || !w.Chart.Automated || w.Containers[0].Pin != "" || !w.Containers[0].ChartDefault {
			t.Fatalf("after: workload = %+v, chart = %+v", w, w.Chart)
		}
	})

	t.Run("WEB-22 GIT-18 with nothing left to remove there is nothing to commit", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("PUT", chartPath, "jane", both)
		if r.status != http.StatusOK || e.remote.Commits() != n {
			t.Fatalf("status = %d, commits %d → %d: %s", r.status, n, e.remote.Commits(), r.body)
		}
	})

	t.Run("WEB-22 a tag left behind under an automated chart can be removed later", func(t *testing.T) {
		e.remote.Push("pin the image again, by hand", map[string]string{chartFile: ledRelease("6.5.0", P+`automated: "false"`)})
		e.syncReleaseAndChart()
		if c := e.workloads("jane")["default/chart"].Containers[0]; c.Pin != "tag" {
			t.Fatalf("pin = %q", c.Pin)
		}
		r := e.do("PUT", chartPath, "jane", both)
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), unpinned(); got != want {
			t.Fatalf("release:\n%s", got)
		}
		if msg := e.remote.Head().Message; !strings.HasPrefix(msg, "flux-retro: let chart default/podinfo-chart decide the image of releases/podinfo\n") {
			t.Errorf("message:\n%s", msg)
		}
	})
}

// Spec: WEB-22 GIT-18 — a tag that has no line of its own, and the tag of a
// locked release, stay where they are.
func TestImagesTheChartDoesNotTakeOver(t *testing.T) {
	chartPath := ofKind(auto("podinfo-chart"), flux.KindChart)
	both := map[string]any{"automated": true, "unpin": true}
	plan := func(t *testing.T, e *env) Plan {
		t.Helper()
		r := e.do("PUT", chartPath+"&dryRun=true", "jane", both)
		if r.status != http.StatusOK {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		var out struct{ Plans []Plan }
		decodeInto(t, r, &out)
		if len(out.Plans) != 1 || len(out.Plans[0].Notes) != 1 || len(out.Plans[0].Workloads) != 1 {
			t.Fatalf("plans = %+v", out.Plans)
		}
		for _, ro := range out.Plans[0].Rollout {
			if ro.By == ByChart {
				t.Errorf("rollout = %+v", out.Plans[0].Rollout)
			}
		}
		return out.Plans[0]
	}

	t.Run("one string", func(t *testing.T) {
		whole := strings.Replace(ledRelease("GONE"),
			"    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: GONE\n",
			"    app:\n      image: ghcr.io/stefanprodan/podinfo:6.5.0\n", 1)
		e := newReleaseEnv(t, releaseChartManifest(`tag: "6.5.0"`), whole)
		if c := e.workloads("jane")["default/chart"].Containers[0]; c.Pin != "image" || c.ChartDefault {
			t.Fatalf("WEB-19 container = %+v", c)
		}
		if note := plan(t, e).Notes[0]; !strings.Contains(note, "written as one string") {
			t.Errorf("note = %q", note)
		}
		// Asked of the writer all the same, it refuses and commits nothing.
		jane := auth.User{Username: "jane@example.com", Name: "Jane", Email: "jane@example.com"}
		sub, apiErr := e.s.lookup(t.Context(), jane, flux.KindDeployment, client.ObjectKey{Namespace: "default", Name: "chart"})
		if apiErr != nil {
			t.Fatal(apiErr.Message)
		}
		out, err := e.s.Writer.Check(t.Context(), sub.target, gitops.Edit{Unpin: []string{"app"}}, "")
		if err != nil || len(out.Problems) != 1 || out.Problems[0].Reason != locate.ReasonValuesTagNotSeparate {
			t.Fatalf("GIT-18 out = %+v, err = %v", out, err)
		}
	})

	t.Run("a locked release", func(t *testing.T) {
		e := newReleaseEnv(t, releaseChartManifest(`tag: "6.5.0"`), ledRelease("6.5.0", P+`locked: "true"`))
		if note := plan(t, e).Notes[0]; !strings.Contains(note, "locked") {
			t.Errorf("note = %q", note)
		}
	})
}

// Spec: WEB-27 — values that name an image in a shape flux-retro does not
// read are not the chart's own image.
func TestValuesInAShapeThatIsNotRead(t *testing.T) {
	// Only `tag:`, with no `repository` beside it.
	release := strings.Replace(ledRelease("6.5.0"), "      repository: ghcr.io/stefanprodan/podinfo\n", "", 1)
	if strings.Contains(release, "repository:") {
		t.Fatal("the release still names a repository")
	}
	e := newReleaseEnv(t, releaseChartManifest(`tag: "6.5.0"`), release)

	ws := e.workloads("jane")
	c := ws["default/chart"].Containers[0]
	if c.ChartDefault || c.Pin != "" {
		t.Errorf("named in the values, and it reads as the chart's own: %+v", c)
	}
	for _, want := range []string{"spec.values.image.tag", "in a shape flux-retro does not read", "`repository: ghcr.io/stefanprodan/podinfo`", "`tag: 6.5.0`"} {
		if !strings.Contains(c.ValuesHint, want) {
			t.Errorf("hint lacks %q: %s", want, c.ValuesHint)
		}
	}
	// The other side: values that say nothing about an image.
	if side := ws["default/sidecar"].Containers[0]; !side.ChartDefault || side.ValuesHint != "" {
		t.Errorf("an image the values do not name: %+v", side)
	}
	// Nor for a Deployment no chart renders.
	if plain := ws["default/behind"].Containers[0]; plain.ChartDefault || plain.ValuesHint != "" {
		t.Errorf("a Deployment no chart renders: %+v", plain)
	}

	// A change is refused in the same words, not with "the chart's defaults".
	n := e.remote.Commits()
	r := e.do("PUT", auto("chart"), "jane", map[string]any{"automated": true})
	if r.status != http.StatusUnprocessableEntity || r.errorCode(t) != "ValuesImageNotFound" || e.remote.Commits() != n {
		t.Fatalf("status %d: %s", r.status, r.body)
	}
	if !strings.Contains(string(r.body), "in a shape flux-retro does not read") || strings.Contains(string(r.body), "defaults decide") {
		t.Errorf("body = %s", r.body)
	}
}
