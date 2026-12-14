package flux_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

// podSpec is the pod spec of every manifest podManifest makes.
const podSpec = `imagePullSecrets:
  - name: regcred
initContainers:
  - name: migrate
    image: ghcr.io/acme/migrate:1.0.0
containers:
  - name: app
    image: ghcr.io/acme/app:1.2.3
  - name: sidecar
    image: envoy:1.30.0`

// under indents a block to sit below a key that is depth levels in.
func under(block string, depth int) string {
	pad := strings.Repeat("  ", depth)
	return pad + strings.ReplaceAll(block, "\n", "\n"+pad) + "\n"
}

// podManifest is a manifest of the given pod kind, with podSpec where the
// kind keeps its pod spec.
func podManifest(kind, namespace, name string) string {
	meta := "kind: " + kind + "\nmetadata:\n  name: " + name + "\n  namespace: " + namespace + "\nspec:\n"
	if kind == flux.KindCronJob {
		return "apiVersion: batch/v1\n" + meta +
			"  schedule: \"0 3 * * *\"\n  jobTemplate:\n    spec:\n      template:\n        spec:\n" + under(podSpec, 5)
	}
	if kind == flux.KindStatefulSet {
		meta += "  serviceName: " + name + "\n"
	}
	return "apiVersion: apps/v1\n" + meta +
		"  selector:\n    matchLabels: {app: " + name + "}\n  template:\n    metadata:\n      labels: {app: " + name + "}\n    spec:\n" + under(podSpec, 3)
}

// Spec: DSC-19 — a Deployment, StatefulSet, DaemonSet and CronJob are
// workloads with a line per container of their pod template; a CronJob's is
// the one of its job template.
func TestForPods(t *testing.T) {
	for _, kind := range flux.PodKinds {
		t.Run("DSC-19 "+kind, func(t *testing.T) {
			obj := fluxtest.Object(t, podManifest(kind, "shop", "web"))
			w := flux.ForPods(obj)
			if w == nil || w.Kind != kind || w.Object != obj {
				t.Fatalf("workload = %+v", w)
			}
			if !reflect.DeepEqual(w.Regular, []string{"app", "sidecar"}) || !reflect.DeepEqual(w.Init, []string{"migrate"}) {
				t.Errorf("lines = %v, init %v", w.Regular, w.Init)
			}
			want := map[string]string{"app": "ghcr.io/acme/app:1.2.3", "sidecar": "envoy:1.30.0", "migrate": "ghcr.io/acme/migrate:1.0.0"}
			if !reflect.DeepEqual(w.Images, want) {
				t.Errorf("images = %v", w.Images)
			}
			// FLX-4: the pull secret is the pod template's.
			if auth := w.RegistryAuth(); auth.SecretName != "regcred" {
				t.Errorf("auth = %+v", auth)
			}
			if !w.Pinned() || w.LineWord() != "container" {
				t.Errorf("pinned %v, line word %q", w.Pinned(), w.LineWord())
			}
			if spec := flux.PodSpecOf(obj); spec == nil || len(spec.Containers) != 2 {
				t.Errorf("pod spec = %+v", spec)
			}
			if !flux.IsPodKind(kind) {
				t.Errorf("%s is not a pod kind", kind)
			}
		})
	}

	t.Run("DSC-19 the kinds and what the API calls them", func(t *testing.T) {
		if !reflect.DeepEqual(flux.PodKinds, []string{"Deployment", "StatefulSet", "DaemonSet", "CronJob"}) {
			t.Fatalf("kinds = %v", flux.PodKinds)
		}
		want := map[string][3]string{
			"Deployment":  {"apps/v1", "deployments", "deployment"},
			"StatefulSet": {"apps/v1", "statefulsets", "statefulset"},
			"DaemonSet":   {"apps/v1", "daemonsets", "daemonset"},
			"CronJob":     {"batch/v1", "cronjobs", "cronjob"},
		}
		for kind, w := range want {
			k, ok := flux.PodKindOf(kind)
			if !ok || k.GVK.GroupVersion().String() != w[0] || k.GVK.Kind != kind || k.Resource != w[1] || k.Word != w[2] {
				t.Errorf("%s: %+v", kind, k)
			}
		}
	})

	t.Run("DSC-19 nothing else has containers", func(t *testing.T) {
		for _, kind := range []string{"", "Job", "Pod", "ReplicaSet", "Rollout", flux.KindChart, flux.KindInstance, "deployment"} {
			if flux.IsPodKind(kind) {
				t.Errorf("%q counts as a pod kind", kind)
			}
		}
		job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "once"}}
		if flux.ForPods(job) != nil || flux.PodSpecOf(job) != nil {
			t.Error("a Job is a workload")
		}
	})
}

// Spec: DSC-19 — the pod workloads of a namespace, of every kind, in
// an order that does not change between two listings.
func TestListPods(t *testing.T) {
	ctx := context.Background()
	gone := fluxtest.Object(t, podManifest("DaemonSet", "shop", "leaving"))
	gone.SetFinalizers([]string{"example.com/hold"})
	now := metav1.Now()
	gone.SetDeletionTimestamp(&now)
	labelled := fluxtest.Object(t, podManifest("StatefulSet", "shop", "db"))
	labelled.SetLabels(map[string]string{"tier": "data"})
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(
		fluxtest.Object(t, podManifest("CronJob", "shop", "web")),
		fluxtest.Object(t, podManifest("DaemonSet", "shop", "web")),
		fluxtest.Object(t, podManifest("StatefulSet", "shop", "web")),
		fluxtest.Object(t, podManifest("Deployment", "shop", "web")),
		fluxtest.Object(t, podManifest("CronJob", "shop", "nightly")),
		fluxtest.Object(t, podManifest("Deployment", "shop", "zeta")),
		fluxtest.Object(t, podManifest("DaemonSet", "infra", "agent")),
		labelled, gone,
	).Build()

	names := func(ws []*flux.Workload) []string {
		var out []string
		for _, w := range ws {
			out = append(out, w.String())
		}
		return out
	}

	t.Run("DSC-19 by name, and by kind among those of one name", func(t *testing.T) {
		got, err := flux.ListPods(ctx, c, "shop", nil)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"StatefulSet shop/db", "CronJob shop/nightly",
			"Deployment shop/web", "StatefulSet shop/web", "DaemonSet shop/web", "CronJob shop/web",
			"Deployment shop/zeta",
		}
		if !reflect.DeepEqual(names(got), want) {
			t.Fatalf("got  %v\nwant %v", names(got), want)
		}
	})

	t.Run("DSC-19 every namespace, by namespace first", func(t *testing.T) {
		got, err := flux.ListPods(ctx, c, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 8 || got[0].String() != "DaemonSet infra/agent" {
			t.Fatalf("got %v", names(got))
		}
	})

	t.Run("DSC-19 by label", func(t *testing.T) {
		got, err := flux.ListPods(ctx, c, "", client.MatchingLabels{"tier": "data"})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(names(got), []string{"StatefulSet shop/db"}) {
			t.Fatalf("got %v", names(got))
		}
	})

	t.Run("DSC-19 one workload, by its kind", func(t *testing.T) {
		key := types.NamespacedName{Namespace: "shop", Name: "web"}
		for _, kind := range flux.PodKinds {
			w, err := flux.GetPods(ctx, c, kind, key)
			if err != nil || w.Kind != kind || w.Name() != "web" {
				t.Errorf("%s: %+v, %v", kind, w, err)
			}
		}
		// A workload of one kind is not found under another.
		if _, err := flux.GetPods(ctx, c, "Deployment", types.NamespacedName{Namespace: "shop", Name: "nightly"}); !apierrors.IsNotFound(err) {
			t.Errorf("err = %v", err)
		}
		if _, err := flux.GetPods(ctx, c, "Job", key); err == nil || apierrors.IsNotFound(err) {
			t.Errorf("err = %v", err)
		}
	})
}

// The fixtures of the other packages rest on these: an image moved by kind,
// and the status of a finished rollout.
func TestPodFixtures(t *testing.T) {
	ctx := context.Background()
	key := types.NamespacedName{Namespace: "shop", Name: "web"}
	b := fake.NewClientBuilder().WithScheme(fluxtest.Scheme())
	for _, kind := range flux.PodKinds {
		obj := fluxtest.Object(t, podManifest(kind, "shop", "web"))
		b = b.WithObjects(obj).WithStatusSubresource(obj)
	}
	c := b.Build()
	for _, kind := range flux.PodKinds {
		fluxtest.RunKind(t, c, kind, key, "app", "ghcr.io/acme/app:2.0.0")
		fluxtest.RolledOut(t, c, kind, key)
		w, err := flux.GetPods(ctx, c, kind, key)
		if err != nil {
			t.Fatal(err)
		}
		if w.Images["app"] != "ghcr.io/acme/app:2.0.0" || w.Images["sidecar"] != "envoy:1.30.0" {
			t.Errorf("%s: images = %v", kind, w.Images)
		}
		switch o := w.Object.(type) {
		case *appsv1.StatefulSet:
			if o.Status.ReadyReplicas != 1 || o.Status.UpdateRevision == "" || o.Status.UpdateRevision != o.Status.CurrentRevision {
				t.Errorf("status = %+v", o.Status)
			}
		case *appsv1.DaemonSet:
			if o.Status.NumberAvailable != 1 || o.Status.UpdatedNumberScheduled != o.Status.DesiredNumberScheduled {
				t.Errorf("status = %+v", o.Status)
			}
		case *appsv1.Deployment:
			if o.Status.AvailableReplicas != 1 {
				t.Errorf("status = %+v", o.Status)
			}
		}
	}
	// Flux's part after a commit, for a kind that is not a Deployment.
	c2 := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(
		fluxtest.GitRepository("https://example.com/fleet", "aaa"), fluxtest.Kustomization("./apps", "aaa"),
		fluxtest.Object(t, podManifest("CronJob", "shop", "web")),
	).Build()
	fluxtest.Sync(t, c2, "bbb", strings.Replace(podManifest("CronJob", "shop", "web"), "app:1.2.3", "app:1.3.0", 1))
	w, err := flux.GetPods(ctx, c2, "CronJob", key)
	if err != nil || w.Images["app"] != "ghcr.io/acme/app:1.3.0" {
		t.Errorf("after sync: %+v, %v", w, err)
	}
}
