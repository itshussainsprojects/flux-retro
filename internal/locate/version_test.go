package locate

import (
	"strings"
	"testing"

	"github.com/kingdonb/flux-retro/internal/yamledit"
)

// ociRepository is a chart's OCIRepository with the given spec.ref.
func ociRepository(name, namespace, ref string) string {
	return `apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: ` + name + `
  namespace: ` + namespace + `
spec:
  interval: 1h
  url: oci://ghcr.io/stefanprodan/charts/podinfo
  ref:
` + ref
}

// fluxInstance is a FluxInstance asking for the given version.
func fluxInstance(version string) string {
	return `apiVersion: fluxcd.controlplane.io/v1
kind: FluxInstance
metadata:
  name: flux
  namespace: flux-system
spec:
  distribution:
    # renovate: datasource=github-releases depName=fluxcd/flux2
    version: ` + version + `
    registry: ghcr.io/fluxcd
  components:
    - source-controller
`
}

var (
	podinfoChartSource = Workload{Kind: KindOCIRepository, Namespace: "apps", Name: "podinfo", Containers: []string{LineChart}}
	fluxItself         = Workload{Kind: KindFluxInstance, Namespace: "flux-system", Name: "flux", Containers: []string{LineFlux}}
)

func versionErr(t *testing.T, files map[string]string, src Source, w Workload) *Error {
	t.Helper()
	res := find(t, files, src, w)
	if site, ok := res.Sites[w.Containers[0]]; ok {
		t.Fatalf("there is a site %+v, want a refusal", site)
	}
	return res.Errors[w.Containers[0]]
}

func TestChartVersionLine(t *testing.T) {
	t.Run("LOC-17 the line is spec.ref.tag of the OCIRepository's own document", func(t *testing.T) {
		files := map[string]string{
			"apps/source.yaml": ociRepository("podinfo", "apps", `    tag: "6.5.0"`+"\n"),
			// Other kinds of the same name are not the chart.
			"apps/release.yaml": release("podinfo", "apps", ""),
			"apps/deploy.yaml":  deploy("podinfo", "apps", "nginx:1.25.0"),
		}
		res := find(t, files, Source{Path: "apps"}, podinfoChartSource)
		site := res.Sites[LineChart]
		if res.File != "apps/source.yaml" || site.File != "apps/source.yaml" || !site.TagOnly ||
			site.Image != "ghcr.io/stefanprodan/charts/podinfo" || site.Tag != "6.5.0" {
			t.Fatalf("result = %+v, site = %+v", res, site)
		}
		got, err := yamledit.ReadScalar([]byte(files["apps/source.yaml"]), site.Doc, site.Path)
		if err != nil || got.Value != "6.5.0" {
			t.Fatalf("the path reads %+v, %v", got, err)
		}
	})
	t.Run("LOC-17 what is not a pinned tag is refused, each with its reason", func(t *testing.T) {
		for name, c := range map[string]struct{ ref, reason, says string }{
			"a range":      {`    semver: "6.x"` + "\n", ReasonFollowsRange, `follows the range "6.x" by itself`},
			"range + tag":  {`    semver: ">=6.0.0"` + "\n" + `    tag: 6.5.0` + "\n", ReasonFollowsRange, "spec.ref.semver"},
			"a digest":     {`    digest: sha256:0123` + "\n" + `    tag: 6.5.0` + "\n", ReasonDigestPinned, "spec.ref.digest"},
			"no tag":       {`    {}` + "\n", ReasonVersionUnset, "pulls `latest`"},
			"substitution": {`    tag: ${CHART_VERSION}` + "\n", ReasonSubstituted, "${CHART_VERSION}"},
		} {
			files := map[string]string{"apps/source.yaml": ociRepository("podinfo", "apps", c.ref)}
			err := versionErr(t, files, Source{Path: "apps"}, podinfoChartSource)
			if err == nil || err.Reason != c.reason || !strings.Contains(err.Message, c.says) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	t.Run("LOC-17 a patch that sets the reference is refused", func(t *testing.T) {
		base := ociRepository("podinfo", "apps", `    tag: 6.5.0`+"\n")
		for name, kustomization := range map[string]string{
			"strategic merge": `resources: [source.yaml]
patches:
  - path: pin.yaml
`,
			"JSON patch of the tag": `resources: [source.yaml]
patches:
  - target: {kind: OCIRepository, name: podinfo}
    patch: |
      - op: replace
        path: /spec/ref/tag
        value: 6.6.0
`,
			"JSON patch of the whole spec": `resources: [source.yaml]
patches:
  - target: {kind: OCIRepository}
    patch: |
      - op: replace
        path: /spec
        value: {}
`,
		} {
			files := map[string]string{
				"apps/kustomization.yaml": kustomization,
				"apps/source.yaml":        base,
				"apps/pin.yaml":           ociRepository("podinfo", "apps", `    tag: 6.6.0`+"\n"),
			}
			err := versionErr(t, files, Source{Path: "apps"}, podinfoChartSource)
			if err == nil || err.Reason != ReasonUnsupportedPatch || !strings.Contains(err.Message, "spec.ref of OCIRepository podinfo") {
				t.Errorf("%s: %v", name, err)
			}
		}
		// A patch of something else, or of another object, changes nothing.
		files := map[string]string{
			"apps/kustomization.yaml": `resources: [source.yaml]
patches:
  - target: {kind: OCIRepository, name: other}
    patch: |
      - op: replace
        path: /spec/ref/tag
        value: 1.0.0
  - target: {kind: OCIRepository, name: podinfo}
    patch: |
      - op: replace
        path: /spec/interval
        value: 5m
`,
			"apps/source.yaml": base,
		}
		if res := find(t, files, Source{Path: "apps"}, podinfoChartSource); res.Sites[LineChart].Tag != "6.5.0" {
			t.Fatalf("result = %+v, errors = %v", res, res.Errors)
		}
	})
	t.Run("LOC-17 the line has one name", func(t *testing.T) {
		files := map[string]string{"apps/source.yaml": ociRepository("podinfo", "apps", `    tag: 6.5.0`+"\n")}
		w := podinfoChartSource
		w.Containers = []string{"podinfod"}
		if err := versionErr(t, files, Source{Path: "apps"}, w); err == nil || err.Reason != ReasonContainerNotFound {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestFluxVersionLine(t *testing.T) {
	src := Source{Path: "clusters/prod"}
	t.Run("LOC-18 the line is spec.distribution.version of the FluxInstance", func(t *testing.T) {
		for _, version := range []string{`"2.6.1"`, `v2.6.1`} {
			files := map[string]string{"clusters/prod/flux-system/instance.yaml": fluxInstance(version)}
			res := find(t, files, src, fluxItself)
			site := res.Sites[LineFlux]
			if !site.TagOnly || site.Image != "ghcr.io/fluxcd/flux-manifests" || site.Tag != strings.Trim(version, `"`) {
				t.Fatalf("%s: site = %+v, errors = %v", version, site, res.Errors)
			}
			got, err := yamledit.ReadScalar([]byte(files[site.File]), site.Doc, site.Path)
			if err != nil || got.Value != site.Tag {
				t.Fatalf("the path reads %+v, %v", got, err)
			}
		}
	})
	t.Run("LOC-18 a range is the operator's to follow", func(t *testing.T) {
		for _, version := range []string{`"2.x"`, `"2.6.x"`, `">=2.0.0"`, `"*"`} {
			files := map[string]string{"clusters/prod/instance.yaml": fluxInstance(version)}
			err := versionErr(t, files, src, fluxItself)
			if err == nil || err.Reason != ReasonFollowsRange || !strings.Contains(err.Message, strings.Trim(version, `"`)) {
				t.Errorf("%s: %v", version, err)
			}
		}
	})
	t.Run("LOC-18 substitution and patches are refused", func(t *testing.T) {
		files := map[string]string{"clusters/prod/instance.yaml": fluxInstance(`${FLUX_VERSION}`)}
		if err := versionErr(t, files, src, fluxItself); err == nil || err.Reason != ReasonSubstituted {
			t.Fatalf("err = %v", err)
		}
		files = map[string]string{
			"clusters/prod/kustomization.yaml": `resources: [instance.yaml]
patches:
  - path: version.yaml
`,
			"clusters/prod/instance.yaml": fluxInstance(`"2.6.1"`),
			"clusters/prod/version.yaml": `apiVersion: fluxcd.controlplane.io/v1
kind: FluxInstance
metadata:
  name: flux
spec:
  distribution:
    version: "2.6.2"
`,
		}
		if err := versionErr(t, files, src, fluxItself); err == nil || err.Reason != ReasonUnsupportedPatch {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("LOC-18 an exact version is told from a range", func(t *testing.T) {
		for v, want := range map[string]bool{"2.6.1": true, "v2.6.1": true, " 2.6.1 ": true, "2.x": false, "2.6": false, "~2.6.1": false, "": false} {
			if ExactVersion(v) != want {
				t.Errorf("ExactVersion(%q) = %v", v, !want)
			}
		}
	})
}

// Spec: LOC-13 WEB-19 — how a HelmRelease's values decide an image's tag is
// asked of the values as the cluster holds them, in JSON.
func TestValuesPin(t *testing.T) {
	const running = "ghcr.io/stefanprodan/podinfo:6.5.0"
	for name, c := range map[string]struct {
		values string
		want   string
	}{
		"repository and tag":    {`{"image":{"repository":"ghcr.io/stefanprodan/podinfo","tag":"6.5.0"}}`, PinTag},
		"one string":            {`{"app":{"image":"ghcr.io/stefanprodan/podinfo:6.5.0"}}`, PinImage},
		"in YAML":               {"image:\n  repository: ghcr.io/stefanprodan/podinfo\n  tag: 6.5.0\n", PinTag},
		"repository alone":      {`{"image":{"repository":"ghcr.io/stefanprodan/podinfo"}}`, ""},
		"an empty tag":          {`{"image":{"repository":"ghcr.io/stefanprodan/podinfo","tag":""}}`, ""},
		"a digest beside it":    {`{"image":{"repository":"ghcr.io/stefanprodan/podinfo","tag":"6.5.0","digest":"sha256:abc"}}`, PinOther},
		"a variable":            {`{"image":{"repository":"ghcr.io/stefanprodan/podinfo","tag":"${TAG}"}}`, PinOther},
		"another image":         {`{"image":{"repository":"ghcr.io/acme/api","tag":"6.5.0"}}`, ""},
		"nothing about images":  {`{"replicaCount":2}`, ""},
		"no values":             {``, ""},
		"not a document at all": {`{`, ""},
	} {
		if got := ValuesPin([]byte(c.values), running); got != c.want {
			t.Errorf("%s: ValuesPin = %q, want %q", name, got, c.want)
		}
	}
	if ValuesPin([]byte(`{"image":{"repository":"x","tag":"1"}}`), "") != "" {
		t.Error("a container that runs no image is pinned by nothing")
	}
}
