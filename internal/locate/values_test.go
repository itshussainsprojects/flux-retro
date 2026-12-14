package locate

import (
	"strings"
	"testing"

	"github.com/kingdonb/flux-retro/internal/yamledit"
)

// release is a HelmRelease document with the given spec.values (and anything
// else for spec), indented by four spaces under "values:".
func release(name, namespace, spec string) string {
	ns := ""
	if namespace != "" {
		ns = "\n  namespace: " + namespace
	}
	return `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: ` + name + ns + `
  annotations:
    flux-retro.dev/automated: "true"
spec:
  chartRef:
    kind: OCIRepository
    name: podinfo
` + spec
}

const podinfoImage = "ghcr.io/stefanprodan/podinfo"

func chart(images map[string]string) Workload {
	w := Workload{Kind: KindHelmRelease, Namespace: "apps", Name: "podinfo", Images: images}
	for name := range images {
		w.Containers = append(w.Containers, name)
	}
	return w
}

var podinfoChart = chart(map[string]string{"podinfod": podinfoImage + ":6.5.0"})

func valuesErr(t *testing.T, files map[string]string, w Workload, container string) *Error {
	t.Helper()
	res := find(t, files, Source{Path: "apps"}, w)
	if _, ok := res.Sites[container]; ok {
		t.Fatalf("container %s has a site %+v, want a refusal", container, res.Sites[container])
	}
	return res.Errors[container]
}

func TestHelmReleaseDocument(t *testing.T) {
	files := map[string]string{
		"apps/release.yaml": release("podinfo", "apps", `  values:
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0
`),
		// A Deployment of the same name is not the workload.
		"apps/deploy.yaml": deploy("podinfo", "apps", "nginx:1.25.0"),
	}

	t.Run("LOC-12 the HelmRelease is the document, and its annotations the workload's", func(t *testing.T) {
		res := find(t, files, Source{Path: "apps"}, podinfoChart)
		if res.File != "apps/release.yaml" || res.Doc != 0 {
			t.Fatalf("found %s doc %d", res.File, res.Doc)
		}
		if res.Annotations["flux-retro.dev/automated"] != "true" {
			t.Fatalf("annotations = %v", res.Annotations)
		}
	})

	t.Run("LOC-12 any served version of the helm group matches, other groups do not", func(t *testing.T) {
		old := strings.Replace(files["apps/release.yaml"], "helm.toolkit.fluxcd.io/v2", "helm.toolkit.fluxcd.io/v2beta2", 1)
		find(t, map[string]string{"apps/release.yaml": old}, Source{Path: "apps"}, podinfoChart)

		other := strings.Replace(files["apps/release.yaml"], "helm.toolkit.fluxcd.io/v2", "example.com/v1", 1)
		_, err := Find(tree(map[string]string{"apps/release.yaml": other}), Source{Path: "apps"}, podinfoChart)
		wantReason(t, err, ReasonManifestNotFound)
		if !strings.Contains(err.Message, "HelmRelease apps/podinfo") {
			t.Fatalf("message = %q", err.Message)
		}
	})

	t.Run("LOC-12 name and namespace are matched as for a Deployment", func(t *testing.T) {
		twice := map[string]string{
			"apps/a.yaml": files["apps/release.yaml"],
			"apps/b.yaml": files["apps/release.yaml"],
		}
		_, err := Find(tree(twice), Source{Path: "apps"}, podinfoChart)
		wantReason(t, err, ReasonAmbiguousManifest)

		overlay := map[string]string{
			"apps/kustomization.yaml": "namespace: apps\nnamePrefix: prod-\nresources:\n  - release.yaml\n",
			"apps/release.yaml":       release("podinfo", "", "  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: 6.5.0\n"),
		}
		w := podinfoChart
		w.Name = "prod-podinfo"
		res := find(t, overlay, Source{Path: "apps"}, w)
		if _, ok := res.Sites["podinfod"]; !ok {
			t.Fatalf("no site: %v", res.Errors["podinfod"])
		}
	})
}

func TestValuesSites(t *testing.T) {
	one := func(values string) map[string]string {
		return map[string]string{"apps/release.yaml": release("podinfo", "apps", values)}
	}
	site := func(t *testing.T, values string, w Workload, container string) Site {
		t.Helper()
		res := find(t, one(values), Source{Path: "apps"}, w)
		s, ok := res.Sites[container]
		if !ok {
			t.Fatalf("no site for %s: %v", container, res.Errors[container])
		}
		return s
	}
	read := func(t *testing.T, values string, s Site) string {
		t.Helper()
		sc, err := yamledit.ReadScalar([]byte(release("podinfo", "apps", values)), s.Doc, s.Path)
		if err != nil {
			t.Fatalf("ReadScalar: %v", err)
		}
		return sc.Value
	}

	t.Run("LOC-13 LOC-16 repository and tag: the tag line, tag only", func(t *testing.T) {
		values := `  values:
    replicaCount: 2
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0
      pullPolicy: IfNotPresent
`
		s := site(t, values, podinfoChart, "podinfod")
		if !s.TagOnly || s.File != "apps/release.yaml" {
			t.Fatalf("site = %+v", s)
		}
		if s.Image != podinfoImage || s.Tag != "6.5.0" {
			t.Fatalf("site reports %s:%s", s.Image, s.Tag)
		}
		if got := read(t, values, s); got != "6.5.0" {
			t.Fatalf("the path leads to %q", got)
		}
	})

	t.Run("LOC-13 the container's name plays no part", func(t *testing.T) {
		values := "  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: 6.5.0\n"
		s := site(t, values, chart(map[string]string{"anything": podinfoImage + ":6.5.0"}), "anything")
		if s.Tag != "6.5.0" {
			t.Fatalf("site = %+v", s)
		}
	})

	t.Run("LOC-13 registry is joined to repository", func(t *testing.T) {
		values := `  values:
    image:
      registry: ghcr.io
      repository: stefanprodan/podinfo
      tag: 6.5.0
`
		if s := site(t, values, podinfoChart, "podinfod"); s.Image != podinfoImage {
			t.Fatalf("site = %+v", s)
		}
		// With a registry written, it has to be the running one.
		other := strings.Replace(values, "ghcr.io", "docker.io", 1)
		wantReason(t, valuesErr(t, one(other), podinfoChart, "podinfod"), ReasonValuesImageNotFound)
	})

	t.Run("LOC-13 a repository without registry matches behind a registry the chart adds", func(t *testing.T) {
		values := "  values:\n    image:\n      repository: stefanprodan/podinfo\n      tag: 6.5.0\n"
		if s := site(t, values, podinfoChart, "podinfod"); s.Image != podinfoImage || s.Tag != "6.5.0" {
			t.Fatalf("site = %+v", s)
		}
		// Only at a path boundary: "info" is not "podinfo".
		part := "  values:\n    image:\n      repository: info\n      tag: 6.5.0\n"
		wantReason(t, valuesErr(t, one(part), podinfoChart, "podinfod"), ReasonValuesImageNotFound)
	})

	t.Run("LOC-13 at any depth, in mappings and sequences", func(t *testing.T) {
		values := `  values:
    sidecars:
      - name: cache
        image:
          repository: redis
          tag: 7.2.0
      - name: web
        image:
          repository: ghcr.io/stefanprodan/podinfo
          tag: 6.5.0
`
		w := chart(map[string]string{"podinfod": podinfoImage + ":6.5.0", "cache": "redis:7.2.0"})
		res := find(t, one(values), Source{Path: "apps"}, w)
		if len(res.Errors) != 0 {
			t.Fatalf("errors: %v", res.Errors)
		}
		if got := read(t, values, res.Sites["podinfod"]); got != "6.5.0" {
			t.Fatalf("podinfod leads to %q", got)
		}
		if got := read(t, values, res.Sites["cache"]); got != "7.2.0" {
			t.Fatalf("cache leads to %q", got)
		}
	})

	t.Run("LOC-13 a single image string", func(t *testing.T) {
		values := "  values:\n    worker:\n      image: ghcr.io/stefanprodan/podinfo:6.5.0\n"
		s := site(t, values, podinfoChart, "podinfod")
		if s.TagOnly || s.Tag != "6.5.0" || s.Image != podinfoImage {
			t.Fatalf("site = %+v", s)
		}
		if got := read(t, values, s); got != podinfoImage+":6.5.0" {
			t.Fatalf("the path leads to %q", got)
		}
	})

	t.Run("LOC-16 the tag reported is the one in Git, whatever is running", func(t *testing.T) {
		values := "  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: 6.6.0\n"
		if s := site(t, values, podinfoChart, "podinfod"); s.Tag != "6.6.0" {
			t.Fatalf("site = %+v", s)
		}
	})

	t.Run("LOC-14 more than one place is ambiguous and names them", func(t *testing.T) {
		values := `  values:
    web:
      image:
        repository: ghcr.io/stefanprodan/podinfo
        tag: 6.5.0
    worker:
      image: ghcr.io/stefanprodan/podinfo:6.5.0
`
		err := valuesErr(t, one(values), podinfoChart, "podinfod")
		wantReason(t, err, ReasonAmbiguousValues)
		for _, place := range []string{"spec.values.web.image.tag", "spec.values.worker.image"} {
			if !strings.Contains(err.Message, place) {
				t.Fatalf("message %q does not name %s", err.Message, place)
			}
		}
	})

	t.Run("LOC-14 an image the values do not name", func(t *testing.T) {
		err := valuesErr(t, one("  values:\n    replicaCount: 2\n"), podinfoChart, "podinfod")
		wantReason(t, err, ReasonValuesImageNotFound)
		if !strings.Contains(err.Message, "repository: "+podinfoImage) || !strings.Contains(err.Message, "tag: 6.5.0") {
			t.Fatalf("message does not say how to hand it over: %q", err.Message)
		}
		// No values at all.
		wantReason(t, valuesErr(t, one(""), podinfoChart, "podinfod"), ReasonValuesImageNotFound)
		// A tag alone names no image.
		wantReason(t, valuesErr(t, one("  values:\n    image:\n      tag: 6.5.0\n"), podinfoChart, "podinfod"), ReasonValuesImageNotFound)
	})

	t.Run("LOC-14 valuesFrom is named as a possible source", func(t *testing.T) {
		values := "  valuesFrom:\n    - kind: ConfigMap\n      name: podinfo-values\n  values:\n    replicaCount: 2\n"
		err := valuesErr(t, one(values), podinfoChart, "podinfod")
		wantReason(t, err, ReasonValuesImageNotFound)
		if !strings.Contains(err.Message, "valuesFrom") {
			t.Fatalf("message = %q", err.Message)
		}
	})

	t.Run("LOC-14 inline values are read even with valuesFrom", func(t *testing.T) {
		values := "  valuesFrom:\n    - kind: ConfigMap\n      name: podinfo-values\n  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: 6.5.0\n"
		site(t, values, podinfoChart, "podinfod")
	})

	t.Run("LOC-14 a named image without a tag", func(t *testing.T) {
		for _, values := range []string{
			"  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n",
			"  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: \"\"\n",
			"  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag:\n",
			"  values:\n    image: ghcr.io/stefanprodan/podinfo\n",
		} {
			err := valuesErr(t, one(values), podinfoChart, "podinfod")
			wantReason(t, err, ReasonValuesTagUnset)
			if !strings.Contains(err.Message, "spec.values.image") {
				t.Fatalf("message = %q", err.Message)
			}
		}
	})

	t.Run("LOC-15 substitution and digest pins", func(t *testing.T) {
		split := "  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: %s\n"
		wantReason(t, valuesErr(t, one(strings.Replace(split, "%s", "${podinfo_tag}", 1)), podinfoChart, "podinfod"), ReasonSubstituted)
		wantReason(t, valuesErr(t, one(strings.Replace(split, "%s", "6.5.0@sha256:abc", 1)), podinfoChart, "podinfod"), ReasonDigestPinned)
		wantReason(t, valuesErr(t, one(strings.Replace(split, "%s", "6.5.0\n      digest: sha256:abc", 1)), podinfoChart, "podinfod"), ReasonDigestPinned)
		whole := "  values:\n    image: ghcr.io/stefanprodan/podinfo:6.5.0@sha256:abc\n"
		wantReason(t, valuesErr(t, one(whole), podinfoChart, "podinfod"), ReasonDigestPinned)
	})

	t.Run("LOC-15 a post-renderer that sets the image", func(t *testing.T) {
		values := `  postRenderers:
    - kustomize:
        images:
          - name: ghcr.io/stefanprodan/podinfo
            newTag: 6.4.0
  values:
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0
`
		w := chart(map[string]string{"podinfod": podinfoImage + ":6.4.0"})
		wantReason(t, valuesErr(t, one(values), w, "podinfod"), ReasonPostRendered)

		// One for another image is no obstacle.
		other := strings.Replace(values, "name: ghcr.io/stefanprodan/podinfo", "name: redis", 1)
		site(t, other, podinfoChart, "podinfod")
	})
}

func TestValuesPatches(t *testing.T) {
	base := release("podinfo", "", "  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: 6.5.0\n")
	overlay := func(kustomization string, extra map[string]string) map[string]string {
		files := map[string]string{
			"base/kustomization.yaml": "resources:\n  - release.yaml\n",
			"base/release.yaml":       base,
			"apps/kustomization.yaml": "namespace: apps\nresources:\n  - ../base\n" + kustomization,
		}
		for name, content := range extra {
			files[name] = content
		}
		return files
	}
	// patch is a strategic-merge patch of the HelmRelease with the given
	// spec.values, indented by four spaces.
	patch := func(values string) string {
		return "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: podinfo\nspec:\n  values:\n" + values
	}
	valuesPatch := patch("    replicaCount: 3\n")
	tagPatch := patch("    image:\n      tag: 6.6.0\n")
	running := func(tag string) Workload { return chart(map[string]string{"podinfod": podinfoImage + ":" + tag}) }
	siteOf := func(t *testing.T, files map[string]string, w Workload) Site {
		t.Helper()
		res := find(t, files, Source{Path: "apps"}, w)
		s, ok := res.Sites["podinfod"]
		if !ok {
			t.Fatalf("no site: %v", res.Errors["podinfod"])
		}
		sc, err := yamledit.ReadScalar([]byte(files[s.File]), s.Doc, s.Path)
		if err != nil {
			t.Fatalf("the site %+v cannot be read: %v", s, err)
		}
		if want := s.Tag; !s.TagOnly {
			want = s.Image + ":" + s.Tag
			if sc.Value != want {
				t.Fatalf("the site leads to %q, want %q", sc.Value, want)
			}
		} else if sc.Value != want {
			t.Fatalf("the site leads to %q, want %q", sc.Value, want)
		}
		return s
	}

	t.Run("DSC-18 a patch file that sets the tag is the site, and the base is not", func(t *testing.T) {
		files := overlay("patches:\n  - path: values.yaml\n", map[string]string{"apps/values.yaml": tagPatch})
		s := siteOf(t, files, running("6.6.0"))
		if s.File != "apps/values.yaml" || s.Doc != 0 || !s.TagOnly || s.Tag != "6.6.0" || s.Image != podinfoImage {
			t.Fatalf("site = %+v", s)
		}
		if got := s.Path.String(); got != ".spec.values.image.tag" {
			t.Fatalf("path = %s", got)
		}
		// The line it stands over is named, for taking a tag out (GIT-18).
		if s.Over != "base/release.yaml" {
			t.Fatalf("over = %q", s.Over)
		}
		// The annotations stay the document's.
		if res := find(t, files, Source{Path: "apps"}, running("6.6.0")); res.File != "base/release.yaml" {
			t.Fatalf("document = %s", res.File)
		}
	})

	t.Run("WEB-27 DSC-18 a tag alone that a patch sets is named in a shape that is not read, and the refusal says so", func(t *testing.T) {
		files := overlay("patches:\n  - path: values.yaml\n", map[string]string{
			"base/release.yaml": release("podinfo", "", "  values:\n    replicaCount: 2\n"),
			"apps/values.yaml":  patch("    image:\n      tag: 6.5.0\n"),
		})
		res := find(t, files, Source{Path: "apps"}, running("6.5.0"))
		err := res.Errors["podinfod"]
		if err == nil || !strings.Contains(err.Error(), "spec.values.image.tag") || strings.Contains(err.Error(), "chart's defaults") {
			t.Fatalf("refusal = %v", err)
		}
	})

	t.Run("DSC-18 a repository in the base and its tag in a patch are one place", func(t *testing.T) {
		files := overlay("patchesStrategicMerge:\n  - values.yaml\n", map[string]string{
			"base/release.yaml": release("podinfo", "", "  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n"),
			"apps/values.yaml":  tagPatch,
		})
		s := siteOf(t, files, running("6.6.0"))
		if s.File != "apps/values.yaml" || s.Tag != "6.6.0" || s.Over != "" {
			t.Fatalf("site = %+v", s)
		}
	})

	t.Run("DSC-18 a patch that sets other values leaves the site where it was", func(t *testing.T) {
		file := overlay("patches:\n  - path: values.yaml\n", map[string]string{"apps/values.yaml": valuesPatch})
		if s := siteOf(t, file, podinfoChart); s.File != "base/release.yaml" || s.Tag != "6.5.0" || s.Over != "" {
			t.Fatalf("site = %+v", s)
		}
		inline := overlay("patches:\n  - target:\n      kind: HelmRelease\n      name: podinfo\n    patch: |\n      apiVersion: helm.toolkit.fluxcd.io/v2\n      kind: HelmRelease\n      metadata:\n        name: podinfo\n      spec:\n        values:\n          replicaCount: 3\n", nil)
		if s := siteOf(t, inline, podinfoChart); s.File != "base/release.yaml" {
			t.Fatalf("site = %+v", s)
		}
	})

	t.Run("DSC-18 the last patch to set the tag decides: in one kustomization, and from the inside out", func(t *testing.T) {
		later := strings.Replace(tagPatch, "6.6.0", "6.7.0", 1)
		files := overlay("patchesStrategicMerge:\n  - first.yaml\npatches:\n  - path: second.yaml\n", map[string]string{
			"apps/first.yaml": later, "apps/second.yaml": tagPatch,
		})
		if s := siteOf(t, files, running("6.6.0")); s.File != "apps/second.yaml" || s.Over != "apps/first.yaml" {
			t.Fatalf("site = %+v", s)
		}

		nested := map[string]string{
			"base/kustomization.yaml":  "resources:\n  - release.yaml\n",
			"base/release.yaml":        base,
			"stage/kustomization.yaml": "namePrefix: prod-\nresources:\n  - ../base\npatches:\n  - path: values.yaml\n",
			"stage/values.yaml":        tagPatch,
			"apps/kustomization.yaml":  "namespace: apps\nresources:\n  - ../stage\npatches:\n  - path: values.yaml\n    target:\n      kind: HelmRelease\n      name: prod-podinfo\n",
			"apps/values.yaml":         later,
		}
		w := running("6.7.0")
		w.Name = "prod-podinfo"
		if s := siteOf(t, nested, w); s.File != "apps/values.yaml" || s.Tag != "6.7.0" || s.Over != "stage/values.yaml" {
			t.Fatalf("site = %+v", s)
		}
	})

	t.Run("DSC-18 a patch that names another namespace is for another HelmRelease of that name", func(t *testing.T) {
		values := func(tag string) string {
			return "  values:\n    image:\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: " + tag + "\n"
		}
		in := func(namespace, tag string) string {
			return "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: podinfo\n  namespace: " + namespace +
				"\nspec:\n  values:\n    image:\n      tag: " + tag + "\n"
		}
		at := func(namespace, tag string) Workload {
			w := running(tag)
			w.Namespace = namespace
			return w
		}
		files := map[string]string{
			"base/kustomization.yaml": "resources:\n  - staging.yaml\n  - prod.yaml\n",
			"base/staging.yaml":       release("podinfo", "staging", values("6.5.0")),
			"base/prod.yaml":          release("podinfo", "prod", values("6.5.0")),
			"apps/staging.yaml":       in("staging", "6.6.0"),
			"apps/prod.yaml":          in("prod", "6.5.1"),
		}
		for name, kustomization := range map[string]string{
			"by the patch's own namespace": "patches:\n  - path: staging.yaml\n  - path: prod.yaml\n",
			"by the target's namespace": "patches:\n  - path: staging.yaml\n    target:\n      kind: HelmRelease\n      name: podinfo\n      namespace: staging\n" +
				"  - path: prod.yaml\n    target:\n      kind: HelmRelease\n      name: podinfo\n      namespace: prod\n",
		} {
			files["apps/kustomization.yaml"] = "resources:\n  - ../base\n" + kustomization
			if s := siteOf(t, files, at("staging", "6.6.0")); s.File != "apps/staging.yaml" {
				t.Fatalf("%s: staging: site = %+v", name, s)
			}
			if s := siteOf(t, files, at("prod", "6.5.1")); s.File != "apps/prod.yaml" {
				t.Fatalf("%s: prod: site = %+v", name, s)
			}
		}

		// A JSON patch on the other one's values is no obstacle either.
		files["apps/kustomization.yaml"] = "resources:\n  - ../base\npatches:\n  - path: staging.yaml\n" +
			"  - target:\n      kind: HelmRelease\n      name: podinfo\n      namespace: prod\n    patch: |\n      - op: replace\n        path: /spec/values/image/tag\n        value: 6.5.1\n"
		if s := siteOf(t, files, at("staging", "6.6.0")); s.File != "apps/staging.yaml" {
			t.Fatalf("staging beside a JSON patch for prod: site = %+v", s)
		}
		wantReason(t, valuesErr(t, files, at("prod", "6.5.0"), "podinfod"), ReasonUnsupportedPatch)

		// The namespace an inner kustomization gave it is one it has had.
		moved := overlay("patches:\n  - path: values.yaml\n", map[string]string{
			"base/kustomization.yaml": "namespace: staging\nresources:\n  - release.yaml\n",
			"apps/values.yaml":        in("staging", "6.6.0"),
		})
		if s := siteOf(t, moved, running("6.6.0")); s.File != "apps/values.yaml" {
			t.Fatalf("after a namespace transformer: site = %+v", s)
		}
	})

	t.Run("DSC-18 a patch addressed by its target, in a file of several documents", func(t *testing.T) {
		// With a target the patch's own name plays no part.
		anyName := strings.Replace(tagPatch, "name: podinfo", "name: whatever", 1)
		other := strings.Replace(valuesPatch, "name: podinfo", "name: redis", 1)
		files := overlay("patches:\n  - path: values.yaml\n    target:\n      kind: HelmRelease\n", map[string]string{
			"apps/values.yaml": "# per cluster\n" + other + "---\n" + anyName,
		})
		// Both documents are laid over every HelmRelease the target selects.
		s := siteOf(t, files, running("6.6.0"))
		if s.File != "apps/values.yaml" || s.Doc != 1 || s.Tag != "6.6.0" {
			t.Fatalf("site = %+v", s)
		}
		// A patch for another kind, or another name, is not laid over.
		for _, target := range []string{"kind: Deployment", "kind: HelmRelease\n      name: redis"} {
			files := overlay("patches:\n  - path: values.yaml\n    target:\n      "+target+"\n", map[string]string{"apps/values.yaml": tagPatch})
			if s := siteOf(t, files, podinfoChart); s.File != "base/release.yaml" {
				t.Fatalf("target %q: site = %+v", target, s)
			}
		}
	})

	t.Run("DSC-18 a null takes a value away, and a whole image string replaces a mapping", func(t *testing.T) {
		noTag := overlay("patches:\n  - path: values.yaml\n", map[string]string{"apps/values.yaml": patch("    image:\n      tag: null\n")})
		wantReason(t, valuesErr(t, noTag, podinfoChart, "podinfod"), ReasonValuesTagUnset)
		noImage := overlay("patches:\n  - path: values.yaml\n", map[string]string{"apps/values.yaml": patch("    image: null\n")})
		wantReason(t, valuesErr(t, noImage, podinfoChart, "podinfod"), ReasonValuesImageNotFound)
		noValues := overlay("patches:\n  - path: values.yaml\n", map[string]string{"apps/values.yaml": "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: podinfo\nspec:\n  values: null\n"})
		wantReason(t, valuesErr(t, noValues, podinfoChart, "podinfod"), ReasonValuesImageNotFound)

		whole := overlay("patches:\n  - path: values.yaml\n", map[string]string{"apps/values.yaml": patch("    image: ghcr.io/stefanprodan/podinfo:6.6.0\n")})
		if s := siteOf(t, whole, running("6.6.0")); s.File != "apps/values.yaml" || s.TagOnly || s.Tag != "6.6.0" {
			t.Fatalf("site = %+v", s)
		}
	})

	t.Run("DSC-18 two places after the patches are still ambiguous, and each says its file", func(t *testing.T) {
		files := overlay("patches:\n  - path: values.yaml\n", map[string]string{
			"apps/values.yaml": patch("    worker:\n      image: ghcr.io/stefanprodan/podinfo:6.5.0\n"),
		})
		err := valuesErr(t, files, podinfoChart, "podinfod")
		wantReason(t, err, ReasonAmbiguousValues)
		for _, place := range []string{"spec.values.image.tag,", "spec.values.worker.image in apps/values.yaml"} {
			if !strings.Contains(err.Message+",", place) {
				t.Fatalf("message %q does not name %q", err.Message, place)
			}
		}
	})

	t.Run("DSC-18 LOC-15 a JSON patch on the values is refused, and says why", func(t *testing.T) {
		for _, at := range []string{"/spec/values/image/tag", "/spec/values", "/spec"} {
			json := overlay("patches:\n  - target:\n      kind: HelmRelease\n      name: podinfo\n    patch: |\n      - op: replace\n        path: "+at+"\n        value: 6.4.0\n", nil)
			err := valuesErr(t, json, podinfoChart, "podinfod")
			wantReason(t, err, ReasonUnsupportedPatch)
			for _, part := range []string{"apps/kustomization.yaml", "JSON patch", at, "list index"} {
				if !strings.Contains(err.Message, part) {
					t.Fatalf("message %q does not say %q", err.Message, part)
				}
			}
		}
		file := overlay("patchesJson6902:\n  - path: ops.yaml\n    target:\n      kind: HelmRelease\n      name: podinfo\n", map[string]string{
			"apps/ops.yaml": "- op: add\n  path: /spec/values/sidecars/0/image/tag\n  value: 6.4.0\n",
		})
		err := valuesErr(t, file, podinfoChart, "podinfod")
		wantReason(t, err, ReasonUnsupportedPatch)
		if !strings.Contains(err.Message, "apps/ops.yaml") {
			t.Fatalf("message = %q", err.Message)
		}
	})

	t.Run("DSC-18 a patch of values addressed by a selector is refused: it may or may not apply", func(t *testing.T) {
		for _, sel := range []string{"labelSelector: tier=web", "annotationSelector: team=web"} {
			files := overlay("patches:\n  - path: values.yaml\n    target:\n      kind: HelmRelease\n      "+sel+"\n", map[string]string{"apps/values.yaml": tagPatch})
			err := valuesErr(t, files, podinfoChart, "podinfod")
			wantReason(t, err, ReasonUnsupportedPatch)
			if !strings.Contains(err.Message, "apps/values.yaml") || !strings.Contains(err.Message, "selector") {
				t.Fatalf("message = %q", err.Message)
			}
		}
	})

	t.Run("DSC-18 a directive in the patched values is refused", func(t *testing.T) {
		files := overlay("patches:\n  - path: values.yaml\n", map[string]string{
			"apps/values.yaml": patch("    image:\n      $patch: replace\n      repository: ghcr.io/stefanprodan/podinfo\n      tag: 6.6.0\n"),
		})
		err := valuesErr(t, files, running("6.6.0"), "podinfod")
		wantReason(t, err, ReasonUnsupportedPatch)
		if !strings.Contains(err.Message, "$patch") || !strings.Contains(err.Message, "apps/values.yaml") {
			t.Fatalf("message = %q", err.Message)
		}
	})

	t.Run("DSC-18 a tag set by an inline patch is refused: there is no line to mark", func(t *testing.T) {
		inline := overlay("patches:\n  - target:\n      kind: HelmRelease\n      name: podinfo\n    patch: |\n      apiVersion: helm.toolkit.fluxcd.io/v2\n      kind: HelmRelease\n      metadata:\n        name: podinfo\n      spec:\n        values:\n          image:\n            tag: 6.6.0\n", nil)
		err := valuesErr(t, inline, running("6.6.0"), "podinfod")
		wantReason(t, err, ReasonUnsupportedPatch)
		if !strings.Contains(err.Message, "an inline patch in apps/kustomization.yaml") || !strings.Contains(err.Message, "file of its own") {
			t.Fatalf("message = %q", err.Message)
		}
		old := overlay("patchesStrategicMerge:\n  - |-\n    apiVersion: helm.toolkit.fluxcd.io/v2\n    kind: HelmRelease\n    metadata:\n      name: podinfo\n    spec:\n      values:\n        image:\n          tag: 6.6.0\n", nil)
		wantReason(t, valuesErr(t, old, running("6.6.0"), "podinfod"), ReasonUnsupportedPatch)
	})

	t.Run("DSC-18 an image inside a list both set is refused; such a list elsewhere is no obstacle", func(t *testing.T) {
		lists := release("podinfo", "", `  values:
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0
    sidecars:
      - name: cache
        image:
          repository: redis
          tag: 7.2.0
`)
		files := overlay("patches:\n  - path: values.yaml\n", map[string]string{
			"base/release.yaml": lists,
			"apps/values.yaml":  patch("    sidecars:\n      - name: cache\n        image:\n          tag: 7.4.0\n"),
		})
		w := chart(map[string]string{"podinfod": podinfoImage + ":6.5.0", "cache": "redis:7.2.0"})
		res := find(t, files, Source{Path: "apps"}, w)
		if s, ok := res.Sites["podinfod"]; !ok || s.File != "base/release.yaml" {
			t.Fatalf("podinfod: site = %+v, error = %v", s, res.Errors["podinfod"])
		}
		err := res.Errors["cache"]
		wantReason(t, err, ReasonUnsupportedPatch)
		for _, part := range []string{"base/release.yaml and apps/values.yaml", "list"} {
			if !strings.Contains(err.Message, part) {
				t.Fatalf("message %q does not say %q", err.Message, part)
			}
		}

		// A list only the patch sets is the patch's, whole.
		only := overlay("patches:\n  - path: values.yaml\n", map[string]string{
			"apps/values.yaml": patch("    sidecars:\n      - name: cache\n        image:\n          repository: redis\n          tag: 7.4.0\n"),
		})
		res = find(t, only, Source{Path: "apps"}, chart(map[string]string{"cache": "redis:7.4.0"}))
		if s, ok := res.Sites["cache"]; !ok || s.File != "apps/values.yaml" || s.Path.String() != ".spec.values.sidecars[0].image.tag" {
			t.Fatalf("cache: site = %+v, error = %v", s, res.Errors["cache"])
		}
	})

	t.Run("DSC-18 a HelmRelease in a remote base is not found, and the message names the base", func(t *testing.T) {
		files := map[string]string{
			"apps/kustomization.yaml": "namespace: apps\nresources:\n  - https://bot:secret@git.example.com/fleet//base/podinfo?ref=v1\npatches:\n  - path: values.yaml\n",
			"apps/values.yaml":        tagPatch,
		}
		_, err := Find(tree(files), Source{Path: "apps"}, running("6.6.0"))
		wantReason(t, err, ReasonManifestNotFound)
		for _, part := range []string{"https://git.example.com/fleet//base/podinfo?ref=v1", "not read", "patch"} {
			if !strings.Contains(err.Message, part) {
				t.Fatalf("message %q does not say %q", err.Message, part)
			}
		}
		if strings.Contains(err.Message, "secret") {
			t.Fatalf("message shows the URL's password: %q", err.Message)
		}
	})

	t.Run("LOC-15 patches that leave the values alone, or are for something else, are no obstacle", func(t *testing.T) {
		interval := "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: podinfo\nspec:\n  interval: 5m\n"
		others := strings.Replace(valuesPatch, "name: podinfo", "name: redis", 1)
		files := overlay(
			"patches:\n  - path: interval.yaml\n  - path: redis.yaml\n  - target:\n      kind: Deployment\n    patch: |\n      - op: replace\n        path: /spec/values/image/tag\n        value: 6.4.0\n",
			map[string]string{"apps/interval.yaml": interval, "apps/redis.yaml": others})
		res := find(t, files, Source{Path: "apps"}, podinfoChart)
		if s, ok := res.Sites["podinfod"]; !ok || s.File != "base/release.yaml" {
			t.Fatalf("site = %+v, error = %v", s, res.Errors["podinfod"])
		}
	})

	t.Run("LOC-15 kustomize images and the Flux Kustomization's images do not reach into values", func(t *testing.T) {
		files := overlay("images:\n  - name: ghcr.io/stefanprodan/podinfo\n    newTag: 6.4.0\n", nil)
		res := find(t, files, Source{Path: "apps", OverriddenImages: []string{podinfoImage}}, podinfoChart)
		if s, ok := res.Sites["podinfod"]; !ok || s.File != "base/release.yaml" || s.Tag != "6.5.0" {
			t.Fatalf("site = %+v, error = %v", s, res.Errors["podinfod"])
		}
	})
}
