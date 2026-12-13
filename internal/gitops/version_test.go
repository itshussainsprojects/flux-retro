package gitops

import (
	"context"
	"strings"
	"testing"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/locate"
)

const chartSource = `# The Podinfo chart. Exact-version pin.
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: podinfo
  namespace: apps
spec:
  interval: 1h
  url: oci://ghcr.io/stefanprodan/charts/podinfo
  ref:
    tag: "6.5.0"
  layerSelector:
    mediaType: "application/vnd.cncf.helm.chart.content.v1.tar+gzip"
    operation: copy
`

const fluxInstance = `apiVersion: fluxcd.controlplane.io/v1
kind: FluxInstance
metadata:
  name: flux
  namespace: flux-system
spec:
  distribution:
    # renovate: datasource=github-releases depName=fluxcd/flux2
    version: "2.6.1"
    registry: ghcr.io/fluxcd
`

// Spec: LOC-17, LOC-18 — the version line of a chart and of a FluxInstance is
// marked and changed like a container's tag.
func TestVersionLines(t *testing.T) {
	ctx := context.Background()
	files := map[string]string{"apps/source.yaml": chartSource, "apps/flux/instance.yaml": fluxInstance}
	chart := func(r *remote) Target {
		return Target{Repo: ref(r), Source: locate.Source{Path: "./apps"}, Kind: locate.KindOCIRepository, Namespace: "apps", Name: "podinfo"}
	}
	flux := func(r *remote) Target {
		return Target{Repo: ref(r), Source: locate.Source{Path: "./apps"}, Kind: locate.KindFluxInstance, Namespace: "flux-system", Name: "flux"}
	}

	t.Run("LOC-17 a chart is automated on its tag line, and annotated on its own document", func(t *testing.T) {
		r, w := newRemote(t, files), newWriter(t)
		ann := annotations.Config{}.Render(true, nil)
		out, err := w.Apply(ctx, chart(r), Edit{
			Annotations: &ann,
			Markers:     []MarkerChange{{Container: locate.LineChart, Policy: "podinfo.chart", Present: true}},
			LiveImages:  map[string]string{locate.LineChart: "ghcr.io/stefanprodan/charts/podinfo:6.5.0"},
		}, Commit{Subject: "automate chart apps/podinfo"})
		if err != nil || !out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		got := r.File("apps/source.yaml")
		if !strings.Contains(got, `    tag: "6.5.0" # {"$imagepolicy": "apps:podinfo.chart:tag"}`+"\n") ||
			!strings.Contains(got, `    image-automation.fluxcd.io/automated: "true"`) ||
			!strings.HasPrefix(got, "# The Podinfo chart. Exact-version pin.\n") {
			t.Fatalf("remote file:\n%s", got)
		}
		if r.File("apps/flux/instance.yaml") != fluxInstance {
			t.Fatal("another document was touched")
		}
	})
	t.Run("LOC-17 CTL-4 a chart the cluster does not pull at that version is not marked", func(t *testing.T) {
		r, w := newRemote(t, files), newWriter(t)
		out, err := w.Check(ctx, chart(r), Edit{
			Markers:    []MarkerChange{{Container: locate.LineChart, Policy: "podinfo.chart", Present: true}},
			LiveImages: map[string]string{locate.LineChart: "ghcr.io/stefanprodan/charts/podinfo:6.4.0"},
		}, "")
		if err != nil || len(out.Problems) != 1 || out.Problems[0].Reason != ReasonImageMismatch {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	})
	t.Run("LOC-17 a chart version is set in place", func(t *testing.T) {
		r, w := newRemote(t, files), newWriter(t)
		out, err := w.Apply(ctx, chart(r), Edit{Tag: &TagChange{Container: locate.LineChart, Tag: "6.7.1"}}, Commit{Subject: "update chart"})
		if err != nil || !out.Changed {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if got := r.File("apps/source.yaml"); got != strings.Replace(chartSource, `"6.5.0"`, `"6.7.1"`, 1) {
			t.Fatalf("remote file:\n%s", got)
		}
	})
	t.Run("LOC-18 the Flux version is marked on its line, and the marker comes off again", func(t *testing.T) {
		r, w := newRemote(t, files), newWriter(t)
		add := Edit{
			Markers:    []MarkerChange{{Container: locate.LineFlux, Policy: "flux.flux", Present: true}},
			LiveImages: map[string]string{locate.LineFlux: "ghcr.io/fluxcd/flux-manifests:2.6.1"},
		}
		out, err := w.Apply(ctx, flux(r), add, Commit{Subject: "automate Flux"})
		if err != nil || !out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		want := strings.Replace(fluxInstance, `version: "2.6.1"`, `version: "2.6.1" # {"$imagepolicy": "flux-system:flux.flux:tag"}`, 1)
		if got := r.File("apps/flux/instance.yaml"); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		add.Markers[0].Present = false
		if out, err = w.Apply(ctx, flux(r), add, Commit{Subject: "stop automating Flux"}); err != nil || !out.Changed {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if got := r.File("apps/flux/instance.yaml"); got != fluxInstance {
			t.Fatalf("remote file:\n%s", got)
		}
	})
	t.Run("LOC-17 a chart that follows a range has no line to mark", func(t *testing.T) {
		ranged := map[string]string{"apps/source.yaml": strings.Replace(chartSource, `tag: "6.5.0"`, `semver: "6.x"`, 1)}
		r, w := newRemote(t, ranged), newWriter(t)
		out, err := w.Check(ctx, chart(r), Edit{Markers: []MarkerChange{{Container: locate.LineChart, Policy: "podinfo.chart", Present: true}}}, "")
		if err != nil || len(out.Problems) != 1 || out.Problems[0].Reason != locate.ReasonFollowsRange {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	})
}
