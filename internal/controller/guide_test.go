package controller

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/gittest"
	"github.com/kingdonb/flux-retro/internal/status"
)

// The guide for people who will not install flux-retro, or who are leaving.
const guidePath = "../../docs/without-flux-retro.md"

// The guide's example, in the three places a version can be: a Deployment in
// a plain manifest, an image tag in the values of a HelmRelease, and a chart
// version in an OCIRepository.
const (
	guideFile = "apps/podinfo.yaml"

	guideAnnotations = `  annotations:
    ` + P + `automated: "true"
    ` + P + `policy: semver:^6.0.0
`
	guideDeployment = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: podinfo
  namespace: default
%sspec:
  template:
    spec:
      containers:
        - name: podinfod
          image: ghcr.io/stefanprodan/podinfo:6.5.0
`
	guideRelease = `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: podinfo
  namespace: default
` + guideAnnotations + `spec:
  values:
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0
`
	guideChart = `apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: podinfo
  namespace: default
` + guideAnnotations + `spec:
  interval: 10m
  url: oci://ghcr.io/stefanprodan/charts/podinfo
  ref:
    tag: 6.5.0
`
)

// guideRun commits file to a repository that Flux applies from the
// GitRepository `flux bootstrap` makes, reconciles the namespace once with
// the settings flux-retro starts with, and returns the image objects that
// produced, by "Kind/name", and the line of the file that got the marker.
func guideRun(t *testing.T, file string, objs ...client.Object) (map[string]map[string]any, string) {
	t.Helper()
	ctx := context.Background()
	remote := gittest.New(t, map[string]string{guideFile: file})
	gr := fluxtest.GitRepository(remote.URL(), remote.SHA())
	gr.Name = "flux-system"
	ks := fluxtest.Kustomization("./apps", remote.SHA())
	ks.Spec.SourceRef.Name = gr.Name
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(append(objs, gr, ks)...).Build()

	// The defaults of cmd/manager.
	bot := gitops.Identity{Name: "flux-retro", Email: "flux-retro@users.noreply.github.com"}
	r := &Reconciler{
		Client: c, APIReader: c,
		Builder: flux.Builder{ScanInterval: 5 * time.Minute, AutomationInterval: 5 * time.Minute, Bot: bot},
		Writer:  &gitops.Writer{Repos: &gitops.Repos{WorkDir: t.TempDir(), Bot: bot}},
		Status:  &status.Store{},
		Helm:    true, Charts: true,
	}
	if _, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	out := map[string]map[string]any{}
	var repos imagev1.ImageRepositoryList
	var policies imagev1.ImagePolicyList
	var autos autov1.ImageUpdateAutomationList
	for _, list := range []client.ObjectList{&repos, &policies, &autos} {
		if err := c.List(ctx, list, client.InNamespace("default")); err != nil {
			t.Fatal(err)
		}
	}
	add := func(o client.Object) {
		gvk, err := apiutil.GVKForObject(o, c.Scheme())
		if err != nil {
			t.Fatal(err)
		}
		o.GetObjectKind().SetGroupVersionKind(gvk)
		b, err := yaml.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := yaml.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		out[gvk.Kind+"/"+o.GetName()] = m
	}
	for i := range repos.Items {
		add(&repos.Items[i])
	}
	for i := range policies.Items {
		add(&policies.Items[i])
	}
	for i := range autos.Items {
		add(&autos.Items[i])
	}

	marked := ""
	for _, line := range strings.Split(remote.File(guideFile), "\n") {
		if strings.Contains(line, "$imagepolicy") {
			marked = strings.TrimSpace(line)
		}
	}
	return out, marked
}

// guideShown is the image objects the guide prints, by "Kind/name".
func guideShown(t *testing.T, guide string) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, block := range regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllStringSubmatch(guide, -1) {
		for _, doc := range strings.Split(block[1], "\n---\n") {
			var v any
			if err := yaml.Unmarshal([]byte(doc), &v); err != nil {
				t.Errorf("the guide has YAML that does not parse: %v\n%s", err, doc)
				continue
			}
			m, _ := v.(map[string]any)
			if api, _ := m["apiVersion"].(string); !strings.HasPrefix(api, "image.toolkit.fluxcd.io/") {
				continue
			}
			kind, _ := m["kind"].(string)
			meta, _ := m["metadata"].(map[string]any)
			name, _ := meta["name"].(string)
			out[kind+"/"+name] = m
		}
	}
	return out
}

// Spec: UI-29 FLX-12 FLX-16 FLX-18 — the guide shows what flux-retro
// generates. Its example is run through the reconciler and the Git writer
// in each of the three places; the manifests it prints must be the objects
// that makes, less what it says flux-retro adds, and its marker lines must
// be the lines that were committed.
func TestGuideShowsWhatIsGenerated(t *testing.T) {
	raw, err := os.ReadFile(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	guide := string(raw)
	shown := guideShown(t, guide)

	release := fluxtest.HelmRelease(t, guideRelease)
	cases := []struct {
		name string
		file string
		objs []client.Object
	}{
		{"a Deployment in a plain manifest", fmt.Sprintf(guideDeployment, guideAnnotations),
			[]client.Object{fluxtest.Deployment(t, fmt.Sprintf(guideDeployment, guideAnnotations))}},
		{"an image tag in the values of a HelmRelease", guideRelease,
			[]client.Object{release, fluxtest.Rendered(t, release, fmt.Sprintf(guideDeployment, ""))}},
		{"a chart version in an OCIRepository", guideChart,
			[]client.Object{fluxtest.Chart(t, guideChart), fluxtest.HelmRelease(t, chartRelease)}},
	}

	generated := map[string]bool{}
	added := map[string]bool{} // what flux-retro adds and the guide leaves out
	for _, tc := range cases {
		t.Run("UI-29 "+tc.name, func(t *testing.T) {
			objects, marked := guideRun(t, tc.file, tc.objs...)
			if marked == "" || !strings.Contains(guide, marked) {
				t.Errorf("the guide does not show the line flux-retro commits:\n%s", marked)
			}
			for _, key := range sortedKeys(objects) {
				obj := objects[key]
				meta := obj["metadata"].(map[string]any)
				spec := obj["spec"].(map[string]any)
				labels, _ := meta["labels"].(map[string]any)
				for label, value := range labels {
					added[fmt.Sprintf("%s: %v", label, value)] = true
				}
				annotations, _ := meta["annotations"].(map[string]any)
				for ann := range annotations {
					added[ann] = true
				}
				if _, ok := meta["ownerReferences"]; ok {
					added["owner reference"] = true
				}
				for _, field := range []string{"exclusionList", "policySelector"} {
					if _, ok := spec[field]; ok {
						added[field] = true
						delete(spec, field)
					}
				}
				if strings.HasSuffix(key, ".newest") {
					added[".newest"] = true
					continue
				}
				generated[key] = true
				obj["metadata"] = map[string]any{"name": meta["name"], "namespace": meta["namespace"]}
				delete(obj, "status")
				if !reflect.DeepEqual(shown[key], obj) {
					b, _ := yaml.Marshal(obj)
					t.Errorf("the guide does not show %s as flux-retro generates it:\n%s", key, b)
				}
			}
		})
	}
	for key := range shown {
		if !generated[key] {
			t.Errorf("the guide shows %s, which flux-retro does not generate for its example", key)
		}
	}
	for _, name := range sortedKeys(added) {
		if !strings.Contains(guide, name) {
			t.Errorf("flux-retro adds %s, and the guide does not say so", name)
		}
	}
}
