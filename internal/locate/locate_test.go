package locate

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kingdonb/flux-retro/internal/yamledit"
)

func deploy(name, namespace, image string) string {
	ns := ""
	if namespace != "" {
		ns = "\n  namespace: " + namespace
	}
	return `apiVersion: apps/v1
kind: Deployment
metadata:
  name: ` + name + ns + `
  annotations:
    team: web
spec:
  template:
    spec:
      initContainers:
        - name: init
          image: busybox:1.36
      containers:
        - name: app
          image: ` + image + `
        - name: sidecar
          image: envoy:v1.30.0
`
}

func tree(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for name, content := range files {
		m[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return m
}

var podinfo = Workload{Namespace: "default", Name: "podinfo", Containers: []string{"app"}}

func find(t *testing.T, files map[string]string, src Source, w Workload) *Result {
	t.Helper()
	res, err := Find(tree(files), src, w)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	return res
}

func wantReason(t *testing.T, err *Error, reason string) {
	t.Helper()
	if err == nil || err.Reason != reason {
		t.Fatalf("error = %v, want reason %s", err, reason)
	}
}

func TestStartPath(t *testing.T) {
	files := map[string]string{"apps/podinfo.yaml": deploy("podinfo", "default", "podinfo:6.5.0")}

	t.Run("LOC-1 spec.path spellings", func(t *testing.T) {
		for _, p := range []string{"./apps", "apps", "/apps", "apps/", "", "."} {
			res := find(t, files, Source{Path: p}, podinfo)
			if res.File != "apps/podinfo.yaml" {
				t.Errorf("path %q: file = %q", p, res.File)
			}
		}
	})
	t.Run("LOC-1 a path that escapes the repository is refused", func(t *testing.T) {
		for _, p := range []string{"../other", "..", "apps/../../x"} {
			_, err := Find(tree(files), Source{Path: p}, podinfo)
			wantReason(t, err, ReasonInvalidPath)
		}
	})
	t.Run("LOC-1 a missing path is refused", func(t *testing.T) {
		_, err := Find(tree(files), Source{Path: "./nope"}, podinfo)
		wantReason(t, err, ReasonInvalidPath)
	})
}

func TestPlainDirectory(t *testing.T) {
	files := map[string]string{
		"clusters/prod/apps/podinfo.yaml":             deploy("podinfo", "default", "ghcr.io/stefanprodan/podinfo:6.5.0"),
		"clusters/prod/README.md":                     "kind: Deployment",
		"clusters/prod/.hidden/x.yaml":                deploy("podinfo", "default", "hidden:1"),
		"clusters/staging/podinfo.yaml":               deploy("podinfo", "default", "ghcr.io/stefanprodan/podinfo:6.6.0"),
		"clusters/prod/kustomized/kustomization.yaml": "resources: [web.yaml]\nnamePrefix: k-\n",
		"clusters/prod/kustomized/web.yaml":           deploy("web", "default", "web:1"),
		"clusters/prod/kustomized/ignored.yaml":       deploy("ignored", "default", "ignored:1"),
	}
	src := Source{Path: "./clusters/prod"}

	t.Run("LOC-3 LOC-6 finds the manifest and the image field", func(t *testing.T) {
		res := find(t, files, src, podinfo)
		if res.File != "clusters/prod/apps/podinfo.yaml" || res.Doc != 0 {
			t.Fatalf("file = %s doc = %d", res.File, res.Doc)
		}
		site := res.Sites["app"]
		if site.File != res.File || site.TagOnly || site.Image != "ghcr.io/stefanprodan/podinfo" || site.Tag != "6.5.0" {
			t.Fatalf("site = %+v", site)
		}
		if got := site.Path.String(); got != ".spec.template.spec.containers[name=app].image" {
			t.Fatalf("path = %s", got)
		}
		if res.Annotations["team"] != "web" {
			t.Fatalf("annotations = %v", res.Annotations)
		}
	})
	t.Run("LOC-3 a nested kustomization is walked as one", func(t *testing.T) {
		res := find(t, files, src, Workload{Namespace: "default", Name: "k-web", Containers: []string{"app"}})
		if res.File != "clusters/prod/kustomized/web.yaml" {
			t.Fatalf("file = %s", res.File)
		}
		// Files a kustomization does not list are not part of the build.
		_, err := Find(tree(files), src, Workload{Namespace: "default", Name: "k-ignored"})
		wantReason(t, err, ReasonManifestNotFound)
		_, err = Find(tree(files), src, Workload{Namespace: "default", Name: "ignored"})
		wantReason(t, err, ReasonManifestNotFound)
	})
	t.Run("LOC-6 init containers and multiple containers", func(t *testing.T) {
		res := find(t, files, src, Workload{Namespace: "default", Name: "podinfo", Containers: []string{"app", "sidecar", "init"}})
		if res.Sites["sidecar"].Image != "envoy" || res.Sites["init"].Image != "busybox" {
			t.Fatalf("sites = %+v", res.Sites)
		}
		if got := res.Sites["init"].Path.String(); !strings.Contains(got, "initContainers[name=init]") {
			t.Fatalf("init path = %s", got)
		}
	})
	t.Run("LOC-6 an unknown container is a per-container error", func(t *testing.T) {
		res := find(t, files, src, Workload{Namespace: "default", Name: "podinfo", Containers: []string{"app", "ghost"}})
		if _, ok := res.Sites["app"]; !ok {
			t.Fatal("app should still be located")
		}
		wantReason(t, res.Errors["ghost"], ReasonContainerNotFound)
	})
}

func TestMatching(t *testing.T) {
	t.Run("LOC-5 not found", func(t *testing.T) {
		files := map[string]string{"a.yaml": deploy("other", "default", "x:1")}
		_, err := Find(tree(files), Source{}, podinfo)
		wantReason(t, err, ReasonManifestNotFound)
	})
	t.Run("LOC-5 ambiguous names the candidates", func(t *testing.T) {
		files := map[string]string{
			"a/podinfo.yaml": deploy("podinfo", "", "x:1"),
			"b/podinfo.yaml": deploy("podinfo", "default", "x:2"),
		}
		_, err := Find(tree(files), Source{}, podinfo)
		wantReason(t, err, ReasonAmbiguousManifest)
		if !strings.Contains(err.Message, "a/podinfo.yaml") || !strings.Contains(err.Message, "b/podinfo.yaml") {
			t.Fatalf("message = %s", err.Message)
		}
	})
	t.Run("LOC-4 namespace disambiguates", func(t *testing.T) {
		files := map[string]string{
			"a/podinfo.yaml": deploy("podinfo", "staging", "x:1"),
			"b/podinfo.yaml": deploy("podinfo", "default", "x:2"),
		}
		res := find(t, files, Source{}, podinfo)
		if res.File != "b/podinfo.yaml" {
			t.Fatalf("file = %s", res.File)
		}
	})
	t.Run("LOC-4 only apps/v1 Deployments match", func(t *testing.T) {
		files := map[string]string{
			"sts.yaml": strings.Replace(deploy("podinfo", "default", "x:1"), "kind: Deployment", "kind: StatefulSet", 1),
			"old.yaml": strings.Replace(deploy("podinfo", "default", "x:1"), "apps/v1", "extensions/v1beta1", 1),
		}
		_, err := Find(tree(files), Source{}, podinfo)
		wantReason(t, err, ReasonManifestNotFound)
	})
	t.Run("LOC-4 Flux targetNamespace, namePrefix and nameSuffix", func(t *testing.T) {
		files := map[string]string{"podinfo.yaml": deploy("podinfo", "ignored", "x:1")}
		src := Source{TargetNamespace: "tenant-a", NamePrefix: "a-", NameSuffix: "-v2"}
		res := find(t, files, src, Workload{Namespace: "tenant-a", Name: "a-podinfo-v2", Containers: []string{"app"}})
		if res.File != "podinfo.yaml" {
			t.Fatalf("file = %s", res.File)
		}
		_, err := Find(tree(files), src, Workload{Namespace: "ignored", Name: "podinfo"})
		wantReason(t, err, ReasonManifestNotFound)
	})
	t.Run("LOC-4 multi-document files", func(t *testing.T) {
		files := map[string]string{
			"all.yaml": "apiVersion: v1\nkind: Service\nmetadata:\n  name: podinfo\n---\n" + deploy("podinfo", "default", "x:1"),
		}
		res := find(t, files, Source{}, podinfo)
		if res.Doc != 1 || res.Sites["app"].Doc != 1 {
			t.Fatalf("doc = %d", res.Doc)
		}
	})
}

func overlayTree() map[string]string {
	return map[string]string{
		"base/kustomization.yaml": "resources:\n  - deployment.yaml\n",
		"base/deployment.yaml":    deploy("podinfo", "", "ghcr.io/stefanprodan/podinfo:6.5.0"),
		"overlays/prod/kustomization.yaml": `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
namespace: prod
namePrefix: prod-
resources:
  - ../../base
  - https://github.com/example/remote//deploy?ref=v1
`,
		"overlays/staging/kustomization.yaml": "namespace: staging\nresources:\n  - ../../base\n",
	}
}

func TestKustomizeGraph(t *testing.T) {
	t.Run("LOC-2 LOC-4 follows resources out of spec.path and applies transforms", func(t *testing.T) {
		res := find(t, overlayTree(), Source{Path: "./overlays/prod"},
			Workload{Namespace: "prod", Name: "prod-podinfo", Containers: []string{"app"}})
		if res.File != "base/deployment.yaml" || res.Sites["app"].File != "base/deployment.yaml" {
			t.Fatalf("got %+v", res)
		}
	})
	t.Run("LOC-4 the other overlay does not match this workload", func(t *testing.T) {
		_, err := Find(tree(overlayTree()), Source{Path: "./overlays/staging"},
			Workload{Namespace: "prod", Name: "prod-podinfo"})
		wantReason(t, err, ReasonManifestNotFound)
		res := find(t, overlayTree(), Source{Path: "./overlays/staging"},
			Workload{Namespace: "staging", Name: "podinfo", Containers: []string{"app"}})
		if res.File != "base/deployment.yaml" {
			t.Fatalf("file = %s", res.File)
		}
	})
	t.Run("LOC-2 bases, components and alternative file names", func(t *testing.T) {
		files := map[string]string{
			"root/kustomization.yml":  "bases: [../legacy]\ncomponents: [../comp]\n",
			"legacy/Kustomization":    "resources: [d.yaml]\n",
			"legacy/d.yaml":           deploy("legacy", "default", "l:1"),
			"comp/kustomization.yaml": "resources: [c.yaml]\n",
			"comp/c.yaml":             deploy("comp", "default", "c:1"),
		}
		for _, name := range []string{"legacy", "comp"} {
			find(t, files, Source{Path: "root"}, Workload{Namespace: "default", Name: name})
		}
	})
	t.Run("LOC-11 cycles and escaping entries terminate", func(t *testing.T) {
		files := map[string]string{
			"a/kustomization.yaml": "resources: [../b, ../../outside, /etc, d.yaml]\n",
			"b/kustomization.yaml": "resources: [../a]\n",
			"a/d.yaml":             deploy("podinfo", "default", "x:1"),
		}
		res := find(t, files, Source{Path: "a"}, podinfo)
		if res.File != "a/d.yaml" {
			t.Fatalf("file = %s", res.File)
		}
	})
}

func TestImageOverrides(t *testing.T) {
	t.Run("LOC-8 newTag moves the site to the kustomization", func(t *testing.T) {
		files := overlayTree()
		files["overlays/prod/kustomization.yaml"] += "images:\n  - name: other\n    newTag: \"1\"\n  - name: ghcr.io/stefanprodan/podinfo\n    newTag: 6.6.0\n"
		res := find(t, files, Source{Path: "./overlays/prod"},
			Workload{Namespace: "prod", Name: "prod-podinfo", Containers: []string{"app", "sidecar"}})
		site := res.Sites["app"]
		if site.File != "overlays/prod/kustomization.yaml" || !site.TagOnly || site.Tag != "6.6.0" ||
			site.Image != "ghcr.io/stefanprodan/podinfo" || site.Path.String() != ".images[1].newTag" {
			t.Fatalf("site = %+v (%s)", site, site.Path)
		}
		// The manifest (for annotations) is still the base file, and
		// containers without an override keep their manifest site.
		if res.File != "base/deployment.yaml" || res.Sites["sidecar"].File != "base/deployment.yaml" {
			t.Fatalf("res = %+v", res)
		}
		// The site is directly usable by the editor.
		data := []byte(files[site.File])
		out, err := yamledit.SetMarker(data, site.Doc, site.Path, "prod:prod-podinfo-app:tag")
		if err != nil || !strings.Contains(string(out), `newTag: 6.6.0 # {"$imagepolicy": "prod:prod-podinfo-app:tag"}`) {
			t.Fatalf("marker: %v\n%s", err, out)
		}
	})
	t.Run("LOC-8 newName changes the name outer kustomizations and Flux see", func(t *testing.T) {
		files := map[string]string{
			"base/kustomization.yaml": "resources: [d.yaml]\nimages:\n  - name: podinfo\n    newName: mirror.local/podinfo\n    newTag: 6.5.0\n",
			"base/d.yaml":             deploy("podinfo", "default", "podinfo:latest"),
			"prod/kustomization.yaml": "resources: [../base]\nimages:\n  - name: mirror.local/podinfo\n    newTag: 6.7.0\n",
		}
		res := find(t, files, Source{Path: "prod"}, podinfo)
		site := res.Sites["app"]
		if site.File != "prod/kustomization.yaml" || site.Image != "mirror.local/podinfo" || site.Tag != "6.7.0" {
			t.Fatalf("site = %+v", site)
		}
	})
	t.Run("LOC-9 newName without newTag is refused", func(t *testing.T) {
		files := map[string]string{
			"kustomization.yaml": "resources: [d.yaml]\nimages:\n  - name: podinfo\n    newName: mirror.local/podinfo\n",
			"d.yaml":             deploy("podinfo", "default", "podinfo:6.5.0"),
		}
		res := find(t, files, Source{}, podinfo)
		wantReason(t, res.Errors["app"], ReasonImageOverridden)
	})
	t.Run("LOC-9 digest override is refused", func(t *testing.T) {
		files := map[string]string{
			"kustomization.yaml": "resources: [d.yaml]\nimages:\n  - name: podinfo\n    digest: sha256:abc\n",
			"d.yaml":             deploy("podinfo", "default", "podinfo:6.5.0"),
		}
		res := find(t, files, Source{}, podinfo)
		wantReason(t, res.Errors["app"], ReasonImageOverridden)
	})
	t.Run("LOC-9 Flux Kustomization spec.images is refused", func(t *testing.T) {
		files := map[string]string{"d.yaml": deploy("podinfo", "default", "podinfo:6.5.0")}
		res := find(t, files, Source{OverriddenImages: []string{"podinfo"}}, podinfo)
		wantReason(t, res.Errors["app"], ReasonKustomizationImages)
	})
	t.Run("LOC-9 substitution and digest pins are refused", func(t *testing.T) {
		files := map[string]string{"d.yaml": deploy("podinfo", "default", "podinfo:${TAG}")}
		res := find(t, files, Source{}, podinfo)
		wantReason(t, res.Errors["app"], ReasonSubstituted)

		files = map[string]string{"d.yaml": deploy("podinfo", "default", "podinfo:6.5.0@sha256:abc")}
		res = find(t, files, Source{}, podinfo)
		wantReason(t, res.Errors["app"], ReasonDigestPinned)
	})
	t.Run("LOC-10 an untagged image reports an empty tag", func(t *testing.T) {
		files := map[string]string{"d.yaml": deploy("podinfo", "default", "localhost:5000/podinfo")}
		site := find(t, files, Source{}, podinfo).Sites["app"]
		if site.Image != "localhost:5000/podinfo" || site.Tag != "" {
			t.Fatalf("site = %+v", site)
		}
	})
}

const smp = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: podinfo
spec:
  template:
    spec:
      containers:
        - name: app
          image: ghcr.io/stefanprodan/podinfo:6.9.9
`

func TestPatches(t *testing.T) {
	base := func(kustomization string) map[string]string {
		return map[string]string{
			"kustomization.yaml": kustomization,
			"d.yaml":             deploy("podinfo", "default", "ghcr.io/stefanprodan/podinfo:6.5.0"),
			"patch.yaml":         smp,
			"replicas.yaml":      "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: podinfo\nspec:\n  replicas: 3\n",
			"other.yaml":         strings.Replace(smp, "name: podinfo", "name: someone-else", 1),
			"ops.yaml":           "- op: replace\n  path: /spec/template/spec/containers/0/image\n  value: x:1\n",
		}
	}
	both := Workload{Namespace: "default", Name: "podinfo", Containers: []string{"app", "sidecar"}}

	t.Run("LOC-7 a strategic-merge patch file moves the site", func(t *testing.T) {
		for _, k := range []string{
			"resources: [d.yaml]\npatches:\n  - path: patch.yaml\n",
			"resources: [d.yaml]\npatchesStrategicMerge:\n  - patch.yaml\n",
			"resources: [d.yaml]\npatches:\n  - path: patch.yaml\n    target:\n      kind: Deployment\n      name: pod.*\n",
		} {
			res := find(t, base(k), Source{}, both)
			site := res.Sites["app"]
			if site.File != "patch.yaml" || site.Tag != "6.9.9" || site.TagOnly {
				t.Fatalf("%q: site = %+v", k, site)
			}
			if res.Sites["sidecar"].File != "d.yaml" {
				t.Fatalf("sidecar site = %+v", res.Sites["sidecar"])
			}
			if res.File != "d.yaml" {
				t.Fatalf("manifest = %s", res.File)
			}
		}
	})
	t.Run("LOC-7 patches that do not set the image, or target others, are ignored", func(t *testing.T) {
		for _, k := range []string{
			"resources: [d.yaml]\npatches:\n  - path: replicas.yaml\n",
			"resources: [d.yaml]\npatches:\n  - path: other.yaml\n",
			"resources: [d.yaml]\npatches:\n  - path: patch.yaml\n    target:\n      kind: StatefulSet\n",
			"resources: [d.yaml]\npatches:\n  - path: patch.yaml\n    target:\n      name: web\n",
			"resources: [d.yaml]\npatches:\n  - path: ops.yaml\n    target:\n      kind: Deployment\n      name: web\n",
		} {
			site := find(t, base(k), Source{}, both).Sites["app"]
			if site.File != "d.yaml" || site.Tag != "6.5.0" {
				t.Fatalf("%q: site = %+v", k, site)
			}
		}
	})
	t.Run("LOC-7 a patch inside an overlay matches the prefixed name too", func(t *testing.T) {
		files := map[string]string{
			"base/kustomization.yaml": "resources: [d.yaml]\nnamePrefix: prod-\n",
			"base/d.yaml":             deploy("podinfo", "default", "ghcr.io/stefanprodan/podinfo:6.5.0"),
			"prod/kustomization.yaml": "resources: [../base]\npatches:\n  - path: patch.yaml\n",
			"prod/patch.yaml":         strings.Replace(smp, "name: podinfo", "name: prod-podinfo", 1),
		}
		res := find(t, files, Source{Path: "prod"}, Workload{Namespace: "default", Name: "prod-podinfo", Containers: []string{"app"}})
		if res.Sites["app"].File != "prod/patch.yaml" {
			t.Fatalf("site = %+v", res.Sites["app"])
		}
	})
	t.Run("LOC-7 LOC-8 patch then image override in one kustomization", func(t *testing.T) {
		k := "resources: [d.yaml]\npatches:\n  - path: patch.yaml\nimages:\n  - name: ghcr.io/stefanprodan/podinfo\n    newTag: 7.0.0\n"
		site := find(t, base(k), Source{}, both).Sites["app"]
		if site.File != "kustomization.yaml" || !site.TagOnly || site.Tag != "7.0.0" {
			t.Fatalf("site = %+v", site)
		}
	})
	t.Run("LOC-9 inline and JSON patches that set the image are refused", func(t *testing.T) {
		inline := "    " + strings.ReplaceAll(strings.TrimSuffix(smp, "\n"), "\n", "\n      ")
		for name, k := range map[string]string{
			"inline strategic merge": "resources: [d.yaml]\npatches:\n  - patch: |-\n  " + inline + "\n",
			"inline json": "resources: [d.yaml]\npatches:\n  - target:\n      kind: Deployment\n      name: podinfo\n    patch: |-\n" +
				"      - op: replace\n        path: /spec/template/spec/containers/0/image\n        value: x:1\n",
			"json file":         "resources: [d.yaml]\npatches:\n  - path: ops.yaml\n    target:\n      kind: Deployment\n",
			"patchesJson6902":   "resources: [d.yaml]\npatchesJson6902:\n  - path: ops.yaml\n    target:\n      kind: Deployment\n      name: podinfo\n",
			"selector-targeted": "resources: [d.yaml]\npatches:\n  - path: ops.yaml\n    target:\n      labelSelector: app=podinfo\n",
		} {
			res := find(t, base(k), Source{}, both)
			if res.Errors["app"] == nil || res.Errors["app"].Reason != ReasonUnsupportedPatch {
				t.Errorf("%s: app error = %v, site = %+v", name, res.Errors["app"], res.Sites["app"])
			}
		}
	})
}
