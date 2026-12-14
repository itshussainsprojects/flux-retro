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
	valuesPatch := "apiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: podinfo\nspec:\n  values:\n    replicaCount: 3\n"

	t.Run("LOC-15 a patch file that sets values is refused", func(t *testing.T) {
		files := overlay("patches:\n  - path: values.yaml\n", map[string]string{"apps/values.yaml": valuesPatch})
		err := valuesErr(t, files, podinfoChart, "podinfod")
		wantReason(t, err, ReasonUnsupportedPatch)
		if !strings.Contains(err.Message, "apps/values.yaml") {
			t.Fatalf("message = %q", err.Message)
		}
	})

	t.Run("LOC-15 an inline patch and a JSON patch that set values are refused", func(t *testing.T) {
		inline := overlay("patches:\n  - target:\n      kind: HelmRelease\n      name: podinfo\n    patch: |\n      apiVersion: helm.toolkit.fluxcd.io/v2\n      kind: HelmRelease\n      metadata:\n        name: podinfo\n      spec:\n        values:\n          replicaCount: 3\n", nil)
		wantReason(t, valuesErr(t, inline, podinfoChart, "podinfod"), ReasonUnsupportedPatch)

		json := overlay("patches:\n  - target:\n      kind: HelmRelease\n      name: podinfo\n    patch: |\n      - op: replace\n        path: /spec/values/image/tag\n        value: 6.4.0\n", nil)
		wantReason(t, valuesErr(t, json, podinfoChart, "podinfod"), ReasonUnsupportedPatch)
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
