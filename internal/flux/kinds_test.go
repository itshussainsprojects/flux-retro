package flux_test

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/locate"
)

// Spec: FLX-22 FLX-7 — what is generated for a StatefulSet, DaemonSet or
// CronJob is named apart from a Deployment's, and owned by its own object.
func TestPolicyNamesByKind(t *testing.T) {
	b := flux.Builder{}
	workload := func(kind, name string) *flux.Workload {
		return flux.ForPods(fluxtest.Object(t, podManifest(kind, "shop", name)))
	}

	t.Run("FLX-22 FLX-5 the name ends in the kind's word; a Deployment's is as it was", func(t *testing.T) {
		want := map[string][2]string{
			"Deployment":  {"web-app", "web-app.newest"},
			"StatefulSet": {"web-app.statefulset", "web-app.statefulset.newest"},
			"DaemonSet":   {"web-app.daemonset", "web-app.daemonset.newest"},
			"CronJob":     {"web-app.cronjob", "web-app.cronjob.newest"},
		}
		seen := map[string]string{}
		for _, kind := range flux.PodKinds {
			w := workload(kind, "web")
			if got := [2]string{w.PolicyName("app"), w.NewestPolicyName("app")}; got != want[kind] {
				t.Errorf("%s: %v, want %v", kind, got, want[kind])
			}
			if flux.PolicyNameFor(kind, "web", "app") != w.PolicyName("app") || flux.NewestPolicyNameFor(kind, "web", "app") != w.NewestPolicyName("app") {
				t.Errorf("%s: the names by kind and by workload differ", kind)
			}
			for _, name := range []string{w.PolicyName("app"), w.NewestPolicyName("app")} {
				if other, taken := seen[name]; taken {
					t.Errorf("%s and %s share the policy name %s", kind, other, name)
				}
				seen[name] = kind
			}
		}
		// The names a Deployment has always had.
		if flux.ImagePolicyName("web", "app") != "web-app" || flux.NewestPolicyName("web", "app") != "web-app.newest" ||
			flux.PolicyNameFor("", "web", "app") != "web-app" {
			t.Error("a Deployment's policy names changed")
		}
	})

	t.Run("FLX-22 no Deployment, chart or FluxInstance can have such a name", func(t *testing.T) {
		// A container's name holds no dot, so a Deployment's policy ends in
		// none of the words; the names of FLX-18 end in .chart and .flux.
		sts := workload("StatefulSet", "web").PolicyName("app")
		for _, other := range []string{
			flux.ImagePolicyName("web", "app"),
			flux.ImagePolicyName("web-app.statefulset", "app"),
			flux.ImagePolicyName("web", "app-statefulset"),
			flux.NewestPolicyName("web", "app"),
			flux.PolicyNameFor(flux.KindChart, "web-app.statefulset", flux.LineChart),
			flux.PolicyNameFor(flux.KindInstance, "web-app", flux.LineFlux),
		} {
			if other == sts || strings.HasSuffix(other, ".statefulset") {
				t.Errorf("%q can be taken for a StatefulSet's policy", other)
			}
		}
		// Another StatefulSet's is another name.
		if other := workload("StatefulSet", "web-app").PolicyName("statefulset"); other == sts {
			t.Errorf("two StatefulSets share %q", other)
		}
	})

	t.Run("FLX-22 FLX-5 a name that is too long is cut and keeps its suffix", func(t *testing.T) {
		long := strings.Repeat("a", 240)
		seen := map[string]bool{}
		for _, kind := range flux.PodKinds {
			k, _ := flux.PodKindOf(kind)
			w := workload(kind, long)
			for name, suffix := range map[string]string{
				w.PolicyName("container"):       "." + k.Word,
				w.NewestPolicyName("container"): "." + k.Word + ".newest",
			} {
				if kind == "Deployment" {
					suffix = strings.TrimPrefix(suffix, ".deployment")
				}
				if len(name) > 253 || !strings.HasSuffix(name, suffix) || seen[name] {
					t.Errorf("%s: %q (%d characters), want suffix %q", kind, name, len(name), suffix)
				}
				seen[name] = true
			}
			if other := workload(kind, long+"b").PolicyName("container"); other == w.PolicyName("container") {
				t.Errorf("%s: two long names are cut to one", kind)
			}
		}
	})

	t.Run("FLX-22 a policy's name says its kind, cut or not", func(t *testing.T) {
		long := strings.Repeat("a", 240)
		for _, kind := range flux.PodKinds {
			want := kind
			if kind == "Deployment" {
				want = "" // its names end in no word
			}
			for _, w := range []*flux.Workload{workload(kind, "web"), workload(kind, long)} {
				for _, name := range []string{w.PolicyName("app"), w.NewestPolicyName("app")} {
					if got := flux.PolicyKind(name); got != want {
						t.Errorf("%s: the kind of %q = %q, want %q", kind, name, got, want)
					}
				}
			}
		}
		for _, name := range []string{
			flux.PolicyNameFor(flux.KindChart, "web", flux.LineChart),
			flux.PolicyNameFor(flux.KindInstance, "flux", flux.LineFlux),
			"statefulset", "web-statefulset", "web.statefulset.app",
		} {
			if got := flux.PolicyKind(name); got != "" {
				t.Errorf("the kind of %q = %q, want none", name, got)
			}
		}
	})

	t.Run("FLX-22 FLX-7 the policy is owned by the object of its kind", func(t *testing.T) {
		for kind, api := range map[string]string{"Deployment": "apps/v1", "StatefulSet": "apps/v1", "DaemonSet": "apps/v1", "CronJob": "batch/v1"} {
			w := workload(kind, "web")
			for _, pol := range []client.Object{
				b.Policy(w, "app", "repo", annotations.Policy{SemVer: "^1.0.0"}),
				b.Newest(w, "app", "repo", annotations.Policy{SemVer: "^1.0.0"}),
			} {
				refs := pol.GetOwnerReferences()
				if len(refs) != 1 {
					t.Fatalf("%s: owners = %+v", kind, refs)
				}
				o := refs[0]
				if o.APIVersion != api || o.Kind != kind || o.Name != "web" || o.UID != w.Object.GetUID() || o.UID == "" || o.Controller == nil || !*o.Controller {
					t.Errorf("%s: owner = %+v", kind, o)
				}
				if pol.GetNamespace() != "shop" || !flux.IsManaged(pol.GetLabels()) {
					t.Errorf("%s: policy = %+v", kind, pol)
				}
				// FLX-22: the workload annotation says which kind.
				wantID := kind + "/web"
				if kind == "Deployment" {
					wantID = "web"
				}
				if got := pol.GetAnnotations()[b.WorkloadKey()]; got != wantID || w.ID() != wantID {
					t.Errorf("%s: workload annotation %q, id %q", kind, got, w.ID())
				}
				if got := pol.GetAnnotations()[b.ContainerKey()]; got != "app" {
					t.Errorf("%s: container annotation %q", kind, got)
				}
			}
		}
	})

	t.Run("FLX-22 a sentence names the kind", func(t *testing.T) {
		for kind, want := range map[string]string{
			"Deployment": "shop/web", "StatefulSet": "statefulset shop/web", "DaemonSet": "daemonset shop/web", "CronJob": "cronjob shop/web",
		} {
			w := workload(kind, "web")
			if w.Label() != want || w.String() != kind+" shop/web" {
				t.Errorf("%s: label %q, string %q", kind, w.Label(), w.String())
			}
		}
	})
}

// Spec: DSC-1 DSC-2 DSC-20 ANN-18 LOC-13 — a pod workload of any kind is
// traced to Git by its labels, unless a controller made it.
func TestDiscoverByKind(t *testing.T) {
	ctx := context.Background()
	gr := fluxtest.GitRepository("https://example.com/fleet.git", sha)
	ks := fluxtest.Kustomization("./apps", sha)
	hr := fluxtest.HelmRelease(t, releaseManifest)
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(gr, ks, hr).Build()
	source := func(t *testing.T, obj client.Object) flux.Source {
		t.Helper()
		src, err := flux.ForPods(obj).Discover(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return src
	}

	for _, kind := range flux.PodKinds {
		t.Run("DSC-1 "+kind+" applied by a Kustomization", func(t *testing.T) {
			src := source(t, fluxtest.Object(t, podManifest(kind, "shop", "web")))
			if !src.Writable() || src.Kustomization != fluxtest.KustomizationKey || src.GitRepository != fluxtest.GitRepositoryKey ||
				src.HelmRelease.Name != "" || !src.InSync || src.Locate.Path != "./apps" {
				t.Fatalf("src = %+v", src)
			}
			// Without the labels it has no source.
			bare := fluxtest.Object(t, podManifest(kind, "shop", "web"))
			bare.SetLabels(nil)
			if src := source(t, bare); src.Reason != flux.ReasonUnmanaged || !strings.Contains(src.Message, "not applied by a Flux Kustomization") {
				t.Fatalf("unlabelled: %+v", src)
			}
		})
		t.Run("DSC-2 ANN-18 LOC-13 "+kind+" rendered by a HelmRelease", func(t *testing.T) {
			obj := fluxtest.RenderedObject(t, hr, podManifest(kind, "default", "web"))
			obj.SetAnnotations(map[string]string{"flux-retro.dev/automated": "false"})
			w := flux.ForPods(obj)
			if w.Release() != (types.NamespacedName{Namespace: "releases", Name: "podinfo"}) {
				t.Fatalf("release = %v", w.Release())
			}
			src := source(t, obj)
			if !src.Writable() || src.HelmRelease != client.ObjectKeyFromObject(hr) || src.Kustomization != fluxtest.KustomizationKey {
				t.Fatalf("src = %+v", src)
			}
			// ANN-18: the annotations are the HelmRelease's, not the chart's.
			intent, err := w.Intent(ctx, c)
			if err != nil || intent["flux-retro.dev/automated"] != "true" {
				t.Fatalf("intent = %v, %v", intent, err)
			}
			// LOC-13: Git is searched for the HelmRelease, by the images run.
			target := src.TargetFor(gitops.Credentials{}, w)
			if target.Release == nil || target.Release.Namespace != "releases" || target.Release.Name != "podinfo" ||
				target.Release.Images["app"] != "ghcr.io/acme/app:1.2.3" || target.Release.Images["migrate"] != "ghcr.io/acme/migrate:1.0.0" {
				t.Fatalf("target = %+v, release %+v", target, target.Release)
			}
			if target.Namespace != "default" || target.Name != "web" {
				t.Fatalf("target = %+v", target)
			}
		})
		t.Run("LOC-4 "+kind+" declared in Git is looked for by its kind", func(t *testing.T) {
			obj := fluxtest.Object(t, podManifest(kind, "shop", "web"))
			target := source(t, obj).TargetFor(gitops.Credentials{}, flux.ForPods(obj))
			want := kind
			if kind == "Deployment" {
				want = "" // as ever: what the locator looks for unasked
			}
			if target.Kind != want || target.Release != nil || target.Namespace != "shop" || target.Name != "web" {
				t.Fatalf("target = %+v", target)
			}
			files := map[string]string{"apps/web.yaml": podManifest(kind, "shop", "web")}
			res, err := locate.Find(testFS(files), target.Source, locate.Workload{Kind: target.Kind, Namespace: "shop", Name: "web", Containers: []string{"app"}})
			if err != nil || res.Sites["app"].Tag != "1.2.3" {
				t.Fatalf("find: %v, %+v", err, res)
			}
		})
	}

	owned := func(kind string, owner metav1.OwnerReference) client.Object {
		obj := fluxtest.Object(t, podManifest(kind, "shop", "db"))
		obj.SetOwnerReferences([]metav1.OwnerReference{owner})
		return obj
	}
	cluster := metav1.OwnerReference{APIVersion: "postgresql.example.com/v1", Kind: "Cluster", Name: "orders", UID: "uid-cluster", Controller: ptr.To(true)}

	t.Run("DSC-20 an owned StatefulSet that carries its owner's Kustomize labels", func(t *testing.T) {
		// fluxtest.Object labels it as the fixture Kustomization would.
		src := source(t, owned("StatefulSet", cluster))
		if src.Writable() || src.Reason != flux.ReasonUnmanaged || src.Message != "made by Cluster orders, not declared in Git" {
			t.Fatalf("src = %+v", src)
		}
		if src.Kustomization.Name != "" || src.GitRepository.Name != "" {
			t.Fatalf("an owned object was traced: %+v", src)
		}
	})
	t.Run("DSC-20 an owned StatefulSet that carries its owner's Helm labels", func(t *testing.T) {
		obj := fluxtest.RenderedObject(t, hr, podManifest("StatefulSet", "default", "db"))
		obj.SetOwnerReferences([]metav1.OwnerReference{cluster})
		src := source(t, obj)
		if src.Reason != flux.ReasonUnmanaged || src.HelmRelease.Name != "" || !strings.Contains(src.Message, "Cluster orders") {
			t.Fatalf("src = %+v", src)
		}
	})
	t.Run("DSC-20 every pod kind, a Deployment too", func(t *testing.T) {
		canary := metav1.OwnerReference{APIVersion: "flagger.app/v1beta1", Kind: "Canary", Name: "web", UID: "uid-canary", Controller: ptr.To(true)}
		for _, kind := range flux.PodKinds {
			if src := source(t, owned(kind, canary)); src.Reason != flux.ReasonUnmanaged || !strings.Contains(src.Message, "made by Canary web") {
				t.Errorf("%s: %+v", kind, src)
			}
		}
	})
	t.Run("DSC-20 an owner that is not the controller does not count", func(t *testing.T) {
		loose := cluster
		loose.Controller = nil
		if src := source(t, owned("StatefulSet", loose)); !src.Writable() {
			t.Fatalf("src = %+v", src)
		}
	})
	t.Run("DSC-20 copied Helm labels give no release and no release intent", func(t *testing.T) {
		// The HelmRelease is automated; what an operator made from a custom
		// resource it renders is not, unless its own annotations say so.
		obj := fluxtest.RenderedObject(t, hr, podManifest("StatefulSet", "default", "prometheus-main"))
		obj.SetOwnerReferences([]metav1.OwnerReference{cluster})
		w := flux.ForPods(obj)
		if w.Release().Name != "" {
			t.Fatalf("release = %v", w.Release())
		}
		intent, err := w.Intent(ctx, c)
		if err != nil || intent["flux-retro.dev/automated"] != "" {
			t.Fatalf("intent = %v, %v", intent, err)
		}
		obj.SetAnnotations(map[string]string{"flux-retro.dev/automated": "false"})
		if intent, err := flux.ForPods(obj).Intent(ctx, c); err != nil || intent["flux-retro.dev/automated"] != "false" {
			t.Fatalf("own intent = %v, %v", intent, err)
		}
	})
	t.Run("DSC-20 a Canary's primary takes none of the annotations Flagger copied", func(t *testing.T) {
		canary := metav1.OwnerReference{APIVersion: "flagger.app/v1beta1", Kind: "Canary", Name: "web", UID: "uid-canary", Controller: ptr.To(true)}
		obj := owned("Deployment", canary)
		obj.SetName("web-primary")
		obj.SetAnnotations(map[string]string{"flux-retro.dev/automated": "true"})
		intent, err := flux.ForPods(obj).Intent(ctx, c)
		if err != nil || len(intent) != 0 {
			t.Fatalf("intent = %v, %v", intent, err)
		}
	})
	t.Run("DSC-20 its annotations are still read", func(t *testing.T) {
		// As for any workload without a source: tracked, never written (DSC-1).
		obj := owned("StatefulSet", cluster)
		obj.SetAnnotations(map[string]string{"flux-retro.dev/automated": "false"})
		intent, err := flux.ForPods(obj).Intent(ctx, c)
		if err != nil || intent["flux-retro.dev/automated"] != "false" {
			t.Fatalf("intent = %v, %v", intent, err)
		}
	})
}

// Spec: DSC-21 — a controller of a Flux that `flux bootstrap` installed is
// not written back: Flux is upgraded by bootstrapping again.
func TestBootstrappedFluxIsNotWritten(t *testing.T) {
	ctx := context.Background()
	gr := fluxtest.GitRepository("https://example.com/fleet.git", sha)
	ks := fluxtest.Kustomization("./apps", sha)
	hr := fluxtest.HelmRelease(t, releaseManifest)
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(gr, ks, hr).Build()
	source := func(t *testing.T, obj client.Object) flux.Source {
		t.Helper()
		src, err := flux.ForPods(obj).Discover(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return src
	}
	partOf := func(obj client.Object, value string) client.Object {
		labels := obj.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels[flux.PartOfLabel] = value
		obj.SetLabels(labels)
		return obj
	}

	t.Run("DSC-21 a controller from gotk-components.yaml has no source", func(t *testing.T) {
		// As gotk-components.yaml labels it, applied by a Kustomization.
		obj := partOf(fluxtest.Object(t, podManifest("Deployment", "flux-system", "source-controller")), "flux")
		src := source(t, obj)
		if src.Writable() || src.Reason != flux.ReasonFluxBootstrap || !strings.Contains(src.Message, "flux bootstrap") {
			t.Fatalf("src = %+v", src)
		}
	})
	t.Run("DSC-21 its annotations are still read", func(t *testing.T) {
		obj := partOf(fluxtest.Object(t, podManifest("Deployment", "flux-system", "source-controller")), "flux")
		obj.SetAnnotations(map[string]string{"flux-retro.dev/automated": "true"})
		intent, err := flux.ForPods(obj).Intent(ctx, c)
		if err != nil || intent["flux-retro.dev/automated"] != "true" {
			t.Fatalf("intent = %v, %v", intent, err)
		}
	})
	t.Run("DSC-21 part of something else is written back as ever", func(t *testing.T) {
		if src := source(t, partOf(fluxtest.Object(t, podManifest("Deployment", "shop", "web")), "shop")); !src.Writable() {
			t.Fatalf("src = %+v", src)
		}
	})
	t.Run("DSC-21 not applied by a Kustomization, it is Unmanaged as before", func(t *testing.T) {
		// `flux install`: nothing in Git applies it.
		obj := fluxtest.Object(t, podManifest("Deployment", "flux-system", "source-controller"))
		obj.SetLabels(map[string]string{flux.PartOfLabel: "flux"})
		if src := source(t, obj); src.Reason != flux.ReasonUnmanaged {
			t.Fatalf("src = %+v", src)
		}
	})
}

// Spec: DSC-17 — workloads of different kinds that one release renders share
// a place in its values as two Deployments do.
func TestSharedLinesByKind(t *testing.T) {
	hr := fluxtest.HelmRelease(t, releaseManifest)
	rendered := func(kind, name string) *flux.Workload {
		return flux.ForPods(fluxtest.RenderedObject(t, hr, podManifest(kind, "default", name)))
	}
	regular := func(w *flux.Workload) []string { return w.Regular }

	t.Run("DSC-17 of one name, the Deployment holds", func(t *testing.T) {
		deployment, sts, cron := rendered("Deployment", "web"), rendered("StatefulSet", "web"), rendered("CronJob", "web")
		got := flux.SharedLines([]*flux.Workload{cron, sts, deployment}, regular)
		if got[deployment] != nil {
			t.Fatalf("the Deployment shares %v", got[deployment])
		}
		for _, w := range []*flux.Workload{sts, cron} {
			if h := got[w]["app"]; h != (flux.Holder{Kind: "Deployment", Name: "web", Container: "app"}) || h.PolicyName() != "web-app" || h.String() != "web/app" {
				t.Errorf("%s: holder %+v", w, h)
			}
		}
	})
	t.Run("DSC-17 FLX-22 a StatefulSet that holds is named with its kind", func(t *testing.T) {
		sts, worker := rendered("StatefulSet", "db"), rendered("Deployment", "worker")
		got := flux.SharedLines([]*flux.Workload{worker, sts}, regular)
		h := got[worker]["app"]
		if h != (flux.Holder{Kind: "StatefulSet", Name: "db", Container: "app"}) {
			t.Fatalf("holder = %+v", h)
		}
		if h.PolicyName() != "db-app.statefulset" || h.NewestPolicyName() != "db-app.statefulset.newest" || h.String() != "statefulset db/app" {
			t.Errorf("policy %s, newest %s, string %q", h.PolicyName(), h.NewestPolicyName(), h.String())
		}
	})
}

// Spec: DSC-17 DSC-20 — a workload an operator made holds no place in a
// release's values and shares none, whatever labels it carries.
func TestSharedLinesSkipOwned(t *testing.T) {
	hr := fluxtest.HelmRelease(t, releaseManifest)
	regular := func(w *flux.Workload) []string { return w.Regular }
	// "entity-operator" sorts before "operator", and runs the same image.
	madeObj := fluxtest.RenderedObject(t, hr, podManifest("Deployment", "default", "entity-operator"))
	madeObj.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "kafka.example.com/v1", Kind: "Kafka", Name: "events", UID: "uid-kafka", Controller: ptr.To(true)}})
	made := flux.ForPods(madeObj)
	operator := flux.ForPods(fluxtest.RenderedObject(t, hr, podManifest("Deployment", "default", "operator")))
	got := flux.SharedLines([]*flux.Workload{made, operator}, regular)
	if got[operator] != nil || got[made] != nil {
		t.Fatalf("shared: %v", got)
	}
}

func testFS(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for name, content := range files {
		m[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return m
}
