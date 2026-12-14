package gitops

import (
	"context"
	"strings"
	"testing"

	"github.com/kingdonb/flux-retro/internal/locate"
)

const baseRelease = `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: podinfo
spec:
  chartRef:
    kind: OCIRepository
    name: podinfo
  values:
    replicaCount: 1
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0
`

const overlayKustomization = `namespace: apps
resources:
  - ../../base
patches:
  - path: podinfo-values.yaml
    target:
      kind: HelmRelease
      name: podinfo
`

// What the production cluster sets: more replicas, and its own tag.
const overlayPatch = `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: podinfo
spec:
  values:
    replicaCount: 3
    image:
      tag: 6.6.0 # held back on production
`

// Spec: DSC-18 — where an overlay's patch file sets the tag of a HelmRelease's
// image, the marker and a tag change go into the patch file.
func TestValuesInAnOverlayPatch(t *testing.T) {
	ctx := context.Background()
	files := map[string]string{
		"base/kustomization.yaml":              "resources:\n  - release.yaml\n",
		"base/release.yaml":                    baseRelease,
		"clusters/prod/kustomization.yaml":     overlayKustomization,
		"clusters/prod/podinfo-values.yaml":    overlayPatch,
		"clusters/staging/kustomization.yaml":  "namespace: apps\nresources:\n  - ../../base\n",
		"clusters/staging/unrelated-file.yaml": "kind: ConfigMap\n",
	}
	const patchFile = "clusters/prod/podinfo-values.yaml"
	prod := func(r *remote, running string) Target {
		return Target{
			Repo: ref(r), Source: locate.Source{Path: "./clusters/prod"}, Namespace: "apps", Name: "podinfo",
			Release: &Release{Namespace: "apps", Name: "podinfo", Images: map[string]string{"podinfod": running}},
		}
	}
	marked := []MarkerChange{{Container: "podinfod", Policy: "podinfo-podinfod", Present: true}}
	const running = "ghcr.io/stefanprodan/podinfo:6.6.0"

	t.Run("DSC-18 the marker goes on the patch's line, with its comment kept", func(t *testing.T) {
		r, w := newRemote(t, files), newWriter(t)
		out, err := w.Apply(ctx, prod(r, running), Edit{Markers: marked, LiveImages: map[string]string{"podinfod": running}},
			Commit{Subject: "automate apps/podinfo"})
		if err != nil || !out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		want := strings.Replace(overlayPatch, "      tag: 6.6.0 # held back on production\n",
			"      # held back on production\n      tag: 6.6.0 # {\"$imagepolicy\": \"apps:podinfo-podinfod:tag\"}\n", 1)
		if got := r.File(patchFile); got != want {
			t.Fatalf("patch file:\n%s", got)
		}
		if r.File("base/release.yaml") != baseRelease {
			t.Fatal("the base was touched")
		}
	})

	t.Run("DSC-18 CTL-4 the tag compared with the cluster is the patch's", func(t *testing.T) {
		r, w := newRemote(t, files), newWriter(t)
		// What the base says runs on no cluster that this overlay is for.
		const fromBase = "ghcr.io/stefanprodan/podinfo:6.5.0"
		out, err := w.Check(ctx, prod(r, fromBase), Edit{Markers: marked, LiveImages: map[string]string{"podinfod": fromBase}}, "")
		if err != nil || len(out.Problems) != 1 || out.Problems[0].Reason != ReasonImageMismatch ||
			!strings.Contains(out.Problems[0].Message, patchFile) {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	})

	t.Run("DSC-18 GIT-11 a tag change goes into the patch file", func(t *testing.T) {
		r, w := newRemote(t, files), newWriter(t)
		out, err := w.Apply(ctx, prod(r, running), Edit{Tag: &TagChange{Container: "podinfod", Tag: "6.7.0"}},
			Commit{Subject: "update apps/podinfo"})
		if err != nil || !out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if got, want := r.File(patchFile), strings.Replace(overlayPatch, "tag: 6.6.0", "tag: 6.7.0", 1); got != want {
			t.Fatalf("patch file:\n%s", got)
		}
		if r.File("base/release.yaml") != baseRelease {
			t.Fatal("the base was touched")
		}
	})

	t.Run("DSC-18 GIT-18 a tag that stands over the base's is not taken out", func(t *testing.T) {
		r, w := newRemote(t, files), newWriter(t)
		out, err := w.Check(ctx, prod(r, running), Edit{Unpin: []string{"podinfod"}}, "")
		if err != nil || len(out.Problems) != 1 || out.Problems[0].Reason != locate.ReasonUnsupportedPatch {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		for _, part := range []string{patchFile, "base/release.yaml", "in force"} {
			if !strings.Contains(out.Problems[0].Message, part) {
				t.Fatalf("message %q does not say %q", out.Problems[0].Message, part)
			}
		}
	})

	t.Run("DSC-18 GIT-18 a tag only the patch sets is taken out of the patch", func(t *testing.T) {
		alone := map[string]string{}
		for name, content := range files {
			alone[name] = content
		}
		alone["base/release.yaml"] = strings.Replace(baseRelease, "      tag: 6.5.0\n", "", 1)
		r, w := newRemote(t, alone), newWriter(t)
		out, err := w.Apply(ctx, prod(r, running), Edit{Unpin: []string{"podinfod"}}, Commit{Subject: "let the chart decide"})
		if err != nil || !out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if got := r.File(patchFile); strings.Contains(got, "tag:") || !strings.Contains(got, "replicaCount: 3") {
			t.Fatalf("patch file:\n%s", got)
		}
	})
}
