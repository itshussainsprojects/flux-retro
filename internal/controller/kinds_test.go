package controller

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlevent "sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
)

// podSpecOf is the pod spec of the manifests kindManifest makes, indented
// to sit depth levels in.
func podSpecOf(depth int, image, pullSecret string) string {
	pad := strings.Repeat("  ", depth)
	out := ""
	if pullSecret != "" {
		out += pad + "imagePullSecrets:\n" + pad + "  - name: " + pullSecret + "\n"
	}
	return out + pad + "containers:\n" + pad + "  - name: app\n" + pad + "    image: " + image + "\n"
}

// kindManifest renders the manifest of a pod workload of the given kind in
// the namespace default. ann lines are annotation entries.
func kindManifest(kind, name, image string, ann ...string) string {
	return kindManifestWith(kind, name, image, "", ann...)
}

func kindManifestWith(kind, name, image, pullSecret string, ann ...string) string {
	annotations := ""
	if len(ann) > 0 {
		annotations = "  annotations:\n"
		for _, a := range ann {
			annotations += "    " + a + "\n"
		}
	}
	meta := "kind: " + kind + "\nmetadata:\n  name: " + name + "\n  namespace: default\n" + annotations + "spec:\n"
	if kind == flux.KindCronJob {
		return "apiVersion: batch/v1\n" + meta + "  schedule: \"0 3 * * *\"\n  jobTemplate:\n    spec:\n      template:\n        spec:\n" +
			podSpecOf(5, image, pullSecret)
	}
	return "apiVersion: apps/v1\n" + meta + "  template:\n    spec:\n" + podSpecOf(3, image, pullSecret)
}

// Spec: CTL-21 FLX-22 — a StatefulSet, a DaemonSet and a CronJob are
// reconciled as a Deployment is, under names of their own.
func TestPodKindsLifecycle(t *testing.T) {
	for kind, word := range map[string]string{"StatefulSet": "statefulset", "DaemonSet": "daemonset", "CronJob": "cronjob"} {
		t.Run("CTL-21 FLX-22 "+kind, func(t *testing.T) {
			const file = "apps/store.yaml"
			policy := "store-app." + word
			mark := ` # {"$imagepolicy": "default:` + policy + `"}`
			range6 := P + `policy: "semver:^6.0.0"`
			e := newEnv(t, map[string]string{file: kindManifest(kind, "store", podinfoImage, automated, range6)})
			seed := e.remote.Commits()
			e.reconcile()

			// Objects: the scanner, the policy and the one that looks past it.
			repos, pols := e.repos(), e.policies()
			if len(repos) != 1 || repos[0].Spec.Image != "ghcr.io/stefanprodan/podinfo" {
				t.Fatalf("FLX-1 repos = %+v", repos)
			}
			pol, ok := pols[policy]
			if !ok || len(pols) != 2 || pols[policy+".newest"].Name == "" {
				t.Fatalf("FLX-22 policies = %v", keys(pols))
			}
			if pol.Spec.ImageRepositoryRef.Name != repos[0].Name || pol.Spec.Policy.SemVer.Range != "^6.0.0" {
				t.Errorf("FLX-6 policy = %+v", pol.Spec)
			}
			if pol.Annotations[P+"workload"] != kind+"/store" || pol.Annotations[P+"container"] != "app" {
				t.Errorf("FLX-22 annotations = %v", pol.Annotations)
			}
			k, _ := flux.PodKindOf(kind)
			if o := pol.OwnerReferences; len(o) != 1 || o[0].Kind != kind || o[0].APIVersion != k.GVK.GroupVersion().String() ||
				o[0].Name != "store" || string(o[0].UID) != "uid-"+word+"-store" {
				t.Errorf("FLX-22 FLX-7 owner = %+v", o)
			}

			// Git: the marker, in one commit that names the kind.
			if e.remote.Commits() != seed+1 {
				t.Fatalf("CTL-7 commits %d -> %d", seed, e.remote.Commits())
			}
			if got, want := e.remote.File(file), kindManifest(kind, "store", podinfoImage+mark, automated, range6); got != want {
				t.Fatalf("CTL-7 remote file:\n%s", got)
			}
			head := e.remote.Head()
			if want := "flux-retro: automate " + word + " default/store\n\nWorkload: " + kind + " default/store\n"; head.Message != want {
				t.Errorf("CTL-21 commit message = %q, want %q", head.Message, want)
			}
			if got := e.policies()[policy].Annotations; got[P+"marked"] != "true" {
				t.Errorf("CTL-6 policy annotations = %v", got)
			}
			if autos := e.automations(); len(autos) != 1 || autos[0].Spec.SourceRef.Name != "fleet" {
				t.Fatalf("FLX-9 CTL-8 automations = %+v", autos)
			}

			// Status under <Kind>/<name>, and none under the bare name, which
			// is a Deployment's.
			if st := e.status(kind + "/store"); st.LastCommit != head.Hash.String() || len(st.Reasons) != 0 {
				t.Errorf("CTL-21 status = %+v", st)
			}
			if st := e.status("store"); st.LastCommit != "" || len(st.Reasons) != 0 {
				t.Errorf("CTL-21 status under the bare name = %+v", st)
			}
			// The event is recorded on the object itself.
			if ev := e.events.events; len(ev) != 1 || ev[0].reason != ReasonCommitted || ev[0].warning ||
				reflect.TypeOf(ev[0].object) != reflect.TypeOf(k.New()) || ev[0].object.GetName() != "store" {
				t.Errorf("CTL-21 CTL-10 events = %+v", ev)
			}

			// CTL-5: nothing more until Flux has applied the commit.
			res := e.reconcile()
			if got := e.reasons(kind + "/store"); len(got) != 1 || got[0] != ReasonWaitingForSync || res.RequeueAfter == 0 {
				t.Errorf("CTL-5 reasons = %v, requeue %v", got, res.RequeueAfter)
			}
			// CTL-3: and nothing at all once it has.
			e.sync(file)
			before := e.remote.Commits()
			e.reconcile()
			if e.writes != 0 || e.remote.Commits() != before || len(e.reasons(kind+"/store")) != 0 {
				t.Fatalf("CTL-3 %d writes, commits %d -> %d, reasons %v", e.writes, before, e.remote.Commits(), e.reasons(kind+"/store"))
			}

			// CTL-7: no longer automated; the marker goes, in a commit that
			// says so.
			e.push(map[string]string{file: kindManifest(kind, "store", podinfoImage+mark, tracked, range6)})
			e.sync(file)
			e.reconcile()
			if got, want := e.remote.File(file), kindManifest(kind, "store", podinfoImage, tracked, range6); got != want {
				t.Fatalf("CTL-7 remote file:\n%s", got)
			}
			if msg := e.remote.Head().Message; !strings.HasPrefix(msg, "flux-retro: stop automating "+word+" default/store\n") {
				t.Errorf("CTL-21 commit message = %q", msg)
			}
			e.sync(file)
			e.reconcile()
			if len(e.automations()) != 0 || len(e.policies()) != 2 {
				t.Errorf("FLX-9 automations %d, policies %v", len(e.automations()), keys(e.policies()))
			}

			// FLX-14: untracked, everything made for it goes.
			e.push(map[string]string{file: kindManifest(kind, "store", podinfoImage)})
			e.sync(file)
			e.reconcile()
			if len(e.policies()) != 0 || len(e.repos()) != 0 {
				t.Errorf("FLX-14 policies %v, repos %d", keys(e.policies()), len(e.repos()))
			}
		})
	}
}

func keys[V any](m map[string]V) []string { return sortedKeys(m) }

// Spec: CTL-21 FLX-22 — a Deployment and a StatefulSet of one name are two
// workloads: two policies, two markers, two entries of status.
func TestSameNameDifferentKinds(t *testing.T) {
	const dFile, sFile = "apps/deployment.yaml", "apps/statefulset.yaml"
	e := newEnv(t, map[string]string{
		dFile: manifest("web", "ghcr.io/acme/web:1.0.0", automated),
		sFile: kindManifest("StatefulSet", "web", "ghcr.io/acme/store:2.0.0", automated),
	})
	seed := e.remote.Commits()
	e.reconcile()
	// Each workload's commit builds on the revision Flux applied (CTL-5), so
	// the second waits for the first to be applied.
	e.sync(dFile, sFile)
	e.reconcile()
	e.sync(dFile, sFile)
	e.reconcile()

	if got := keys(e.policies()); !reflect.DeepEqual(got, []string{"web-app", "web-app.statefulset"}) {
		t.Fatalf("FLX-22 policies = %v", got)
	}
	pols := e.policies()
	if o := pols["web-app"].OwnerReferences[0]; o.Kind != "Deployment" || string(o.UID) != "uid-web" {
		t.Errorf("FLX-7 the Deployment's policy is owned by %+v", o)
	}
	if o := pols["web-app.statefulset"].OwnerReferences[0]; o.Kind != "StatefulSet" || string(o.UID) != "uid-statefulset-web" {
		t.Errorf("FLX-22 the StatefulSet's policy is owned by %+v", o)
	}
	if !strings.Contains(e.remote.File(dFile), `web:1.0.0 # {"$imagepolicy": "default:web-app"}`) {
		t.Errorf("the Deployment's marker:\n%s", e.remote.File(dFile))
	}
	if !strings.Contains(e.remote.File(sFile), `store:2.0.0 # {"$imagepolicy": "default:web-app.statefulset"}`) {
		t.Errorf("the StatefulSet's marker:\n%s", e.remote.File(sFile))
	}
	if e.remote.Commits() != seed+2 {
		t.Errorf("commits %d -> %d, want one for each workload", seed, e.remote.Commits())
	}
	if pols["web-app"].Annotations[P+"marked"] != "true" || pols["web-app.statefulset"].Annotations[P+"marked"] != "true" {
		t.Errorf("CTL-6 marked: %v, %v", pols["web-app"].Annotations, pols["web-app.statefulset"].Annotations)
	}
	d, s := e.status("web"), e.status("StatefulSet/web")
	if d.LastCommit == "" || s.LastCommit == "" || d.LastCommit == s.LastCommit || len(d.Reasons)+len(s.Reasons) != 0 {
		t.Errorf("CTL-21 status: Deployment %+v, StatefulSet %+v", d, s)
	}

	t.Run("CTL-21 untracking the one leaves the other as it is", func(t *testing.T) {
		e.push(map[string]string{dFile: manifest("web", "ghcr.io/acme/web:1.0.0")})
		e.sync(dFile)
		e.reconcile() // the Deployment's marker was taken out with its annotation
		if got := keys(e.policies()); !reflect.DeepEqual(got, []string{"web-app.statefulset"}) {
			t.Fatalf("policies = %v", got)
		}
		if !strings.Contains(e.remote.File(sFile), "default:web-app.statefulset") || len(e.automations()) != 1 {
			t.Errorf("the StatefulSet lost its automation:\n%s", e.remote.File(sFile))
		}
		if st := e.status("StatefulSet/web"); st.LastCommit != s.LastCommit {
			t.Errorf("status = %+v", st)
		}
	})
}

// Spec: FLX-4 CTL-21 — of the workloads that share a scanner, the first
// decides its credentials: by name, and among those of one name Deployment,
// StatefulSet, DaemonSet, CronJob.
func TestCredentialsByKindOrder(t *testing.T) {
	const image = "registry.example.com/acme/tool:1.0.0"
	secretOf := func(t *testing.T, files map[string]string) string {
		t.Helper()
		e := newEnv(t, files)
		e.reconcile()
		repos := e.repos()
		if len(repos) != 1 || repos[0].Spec.SecretRef == nil {
			t.Fatalf("repos = %+v", repos)
		}
		// The same at every reconcile.
		e.reconcile()
		if e.writes != 0 {
			t.Fatalf("CTL-3 %d writes at the second reconcile", e.writes)
		}
		return repos[0].Spec.SecretRef.Name
	}
	t.Run("FLX-4 CTL-21 of one name, the Deployment decides", func(t *testing.T) {
		got := secretOf(t, map[string]string{
			"apps/a.yaml": kindManifestWith("CronJob", "tool", image, "from-cronjob", tracked),
			"apps/b.yaml": kindManifestWith("DaemonSet", "tool", image, "from-daemonset", tracked),
			"apps/c.yaml": kindManifestWith("StatefulSet", "tool", image, "from-statefulset", tracked),
			"apps/d.yaml": kindManifestWith("Deployment", "tool", image, "from-deployment", tracked),
		})
		if got != "from-deployment" {
			t.Fatalf("secret = %s", got)
		}
	})
	t.Run("FLX-4 CTL-21 without a Deployment, the StatefulSet, then the DaemonSet", func(t *testing.T) {
		if got := secretOf(t, map[string]string{
			"apps/a.yaml": kindManifestWith("CronJob", "tool", image, "from-cronjob", tracked),
			"apps/b.yaml": kindManifestWith("DaemonSet", "tool", image, "from-daemonset", tracked),
			"apps/c.yaml": kindManifestWith("StatefulSet", "tool", image, "from-statefulset", tracked),
		}); got != "from-statefulset" {
			t.Fatalf("secret = %s", got)
		}
		if got := secretOf(t, map[string]string{
			"apps/a.yaml": kindManifestWith("CronJob", "tool", image, "from-cronjob", tracked),
			"apps/b.yaml": kindManifestWith("DaemonSet", "tool", image, "from-daemonset", tracked),
		}); got != "from-daemonset" {
			t.Fatalf("secret = %s", got)
		}
	})
	t.Run("FLX-4 CTL-21 the name comes before the kind", func(t *testing.T) {
		if got := secretOf(t, map[string]string{
			"apps/a.yaml": kindManifestWith("CronJob", "alpha", image, "from-alpha", tracked),
			"apps/d.yaml": kindManifestWith("Deployment", "tool", image, "from-tool", tracked),
		}); got != "from-alpha" {
			t.Fatalf("secret = %s", got)
		}
	})
}

// Spec: FLX-13 CTL-21 — with scan mode "all" an untracked workload of any
// kind gets a scanner and a default policy.
func TestScanAllKinds(t *testing.T) {
	e := newEnv(t, map[string]string{
		"apps/a.yaml": kindManifest("DaemonSet", "agent", "ghcr.io/acme/agent:1.0.0"),
		"apps/b.yaml": kindManifest("CronJob", "nightly", "ghcr.io/acme/report:2.0.0"),
	})
	e.r.Config.ScanAll = true
	e.reconcile()
	if got := keys(e.policies()); !reflect.DeepEqual(got, []string{"agent-app.daemonset", "nightly-app.cronjob"}) || len(e.repos()) != 2 {
		t.Fatalf("policies = %v, repos %d", got, len(e.repos()))
	}
	if e.cloned() {
		t.Fatal("CTL-7 the repository was cloned for untracked workloads")
	}
}

// Spec: DSC-20 CTL-21 — a workload an operator made is tracked and never
// written back, whatever labels it carries.
func TestOwnedWorkloadIsNotWritten(t *testing.T) {
	const file = "apps/db.yaml"
	e := newEnv(t, map[string]string{file: kindManifest("StatefulSet", "db", podinfoImage, automated)})
	var sts appsv1.StatefulSet
	key := client.ObjectKey{Namespace: "default", Name: "db"}
	if err := e.c.Get(context.Background(), key, &sts); err != nil {
		t.Fatal(err)
	}
	owner := true
	sts.OwnerReferences = append(sts.OwnerReferences, ownerRef("postgresql.example.com/v1", "Cluster", "orders", &owner))
	if err := e.c.Update(context.Background(), &sts); err != nil {
		t.Fatal(err)
	}
	seed := e.remote.Commits()
	e.reconcile()

	if _, ok := e.policies()["db-app.statefulset"]; !ok {
		t.Fatalf("FLX-13 it is still scanned: %v", keys(e.policies()))
	}
	st := e.status("StatefulSet/db")
	if len(st.Reasons) != 1 || st.Reasons[0].Reason != flux.ReasonUnmanaged || !strings.Contains(st.Reasons[0].Message, "made by Cluster orders") {
		t.Fatalf("DSC-20 status = %+v", st)
	}
	if e.remote.Commits() != seed || strings.Contains(e.remote.File(file), "$imagepolicy") || len(e.automations()) != 0 {
		t.Fatalf("DSC-20 Git was written: commits %d -> %d", seed, e.remote.Commits())
	}
	if e.cloned() {
		t.Error("DSC-20 the repository was cloned")
	}
}

// Spec: CTL-1 CTL-21 — what brings a namespace with only new kinds back.
func TestTriggersByKind(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, map[string]string{"apps/store.yaml": kindManifest("StatefulSet", "store", podinfoImage, tracked)})
	elsewhere := func(kind, name, ns string) client.Object {
		return fluxtest.Object(t, strings.Replace(kindManifest(kind, name, "x:1"), "namespace: default", "namespace: "+ns, 1))
	}
	hr := fluxtest.HelmRelease(t, helmRelease(podinfoValues))
	rendered := fluxtest.RenderedObject(t, hr, strings.Replace(kindManifest("CronJob", "report", "x:1"), "namespace: default", "namespace: team-d", 1))
	unrelated := elsewhere("DaemonSet", "x", "team-c")
	unrelated.SetLabels(map[string]string{flux.KustomizeNameLabel: "something-else", flux.KustomizeNamespaceLabel: "flux-system"})
	for _, obj := range []client.Object{elsewhere("DaemonSet", "agent", "team-b"), elsewhere("CronJob", "dns", "kube-system"), unrelated, hr, rendered} {
		if err := e.c.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	names := func(reqs []reconcile.Request) map[string]bool {
		out := map[string]bool{}
		for _, r := range reqs {
			if r.Namespace != "" {
				t.Errorf("request %v should be keyed by namespace name only", r)
			}
			out[r.Name] = true
		}
		return out
	}

	t.Run("CTL-1 a Kustomization brings back the namespaces of what it applies, of any kind", func(t *testing.T) {
		var ks kustomizev1.Kustomization
		if err := e.c.Get(ctx, fluxtest.KustomizationKey, &ks); err != nil {
			t.Fatal(err)
		}
		// default has a lone StatefulSet, team-b a lone DaemonSet; kube-system
		// is excluded (CTL-2); team-d only by way of the HelmRelease, which
		// the reconciler is not told to watch here.
		if got, want := names(e.r.forKustomization(ctx, &ks)), map[string]bool{"default": true, "team-b": true}; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		e.r.Helm = true
		defer func() { e.r.Helm = false }()
		if got, want := names(e.r.forKustomization(ctx, &ks)), map[string]bool{"default": true, "team-b": true, "team-d": true}; !reflect.DeepEqual(got, want) {
			t.Fatalf("with HelmReleases: got %v, want %v", got, want)
		}
	})
	t.Run("CTL-1 a HelmRelease brings back the namespace of a lone CronJob it renders", func(t *testing.T) {
		if got, want := names(e.r.forHelmRelease(ctx, hr)), map[string]bool{"team-d": true}; !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
	t.Run("CTL-1 a status-only update of a pod workload is not a change", func(t *testing.T) {
		ds := func(generation int64, scheduled int32, ann map[string]string) *appsv1.DaemonSet {
			d := &appsv1.DaemonSet{}
			d.Generation, d.Annotations = generation, ann
			d.Status.NumberAvailable = scheduled
			return d
		}
		cron := func(generation int64, runs int) *batchv1.CronJob {
			c := &batchv1.CronJob{}
			c.Generation = generation
			c.Status.Active = make([]corev1.ObjectReference, runs)
			return c
		}
		for name, c := range map[string]struct {
			was, is client.Object
			want    bool
		}{
			"a DaemonSet's pods became available": {ds(1, 0, nil), ds(1, 3, nil), false},
			"a DaemonSet's spec changed":          {ds(1, 3, nil), ds(2, 3, nil), true},
			"a DaemonSet was annotated":           {ds(1, 3, nil), ds(1, 3, map[string]string{P + "automated": "true"}), true},
			"a CronJob ran":                       {cron(1, 0), cron(1, 1), false},
			"a CronJob's image changed":           {cron(1, 0), cron(2, 0), true},
		} {
			if got := meaningful.Update(ctrlevent.UpdateEvent{ObjectOld: c.was, ObjectNew: c.is}); got != c.want {
				t.Errorf("%s: let through = %v, want %v", name, got, c.want)
			}
		}
	})
}

func ownerRef(api, kind, name string, controller *bool) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: api, Kind: kind, Name: name, UID: types.UID("uid-" + name), Controller: controller}
}

// Spec: CTL-4 CTL-21 — the image Git produces is compared with the one the
// object's pod template holds, wherever the kind keeps it.
func TestImageMismatchByKind(t *testing.T) {
	for _, kind := range []string{"StatefulSet", "DaemonSet", "CronJob"} {
		const file = "apps/store.yaml"
		e := newEnv(t, map[string]string{file: kindManifest(kind, "store", podinfoImage, automated)})
		// Something the locator does not model runs another tag.
		fluxtest.RunKind(t, e.c, kind, client.ObjectKey{Namespace: "default", Name: "store"}, "app", "ghcr.io/stefanprodan/podinfo:6.4.0")
		seed := e.remote.Commits()
		e.reconcile()
		if got := e.reasons(kind + "/store"); len(got) != 1 || got[0] != gitops.ReasonImageMismatch {
			t.Errorf("%s: reasons = %v", kind, got)
		}
		if e.remote.Commits() != seed || len(e.automations()) != 0 {
			t.Errorf("%s: Git was written", kind)
		}
		if ev := e.events.events; len(ev) != 1 || !ev[0].warning || !strings.HasPrefix(ev[0].message, "container app: ") {
			t.Errorf("%s: events = %+v", kind, ev)
		}
	}
}

// Spec: FLX-16 CTL-21 — a StatefulSet a chart renders gets its marker in the
// HelmRelease's values, naming the StatefulSet's policy.
func TestHelmReleaseRendersStatefulSet(t *testing.T) {
	release := helmRelease(podinfoValues, automated)
	hr := fluxtest.HelmRelease(t, release)
	sts := fluxtest.RenderedObject(t, hr, kindManifest("StatefulSet", "podinfo", podinfoImage))
	e := newEnv(t, map[string]string{releaseFile: release}, hr, sts)
	e.reconcile()

	pol, ok := e.policies()["podinfo-app.statefulset"]
	if !ok || len(e.policies()) != 1 {
		t.Fatalf("policies = %v", keys(e.policies()))
	}
	if o := pol.OwnerReferences; len(o) != 1 || o[0].Kind != "StatefulSet" || o[0].Name != "podinfo" {
		t.Errorf("FLX-16 owner = %+v", o)
	}
	want := helmRelease(strings.Replace(podinfoValues, "tag: 6.5.0",
		`tag: 6.5.0 # {"$imagepolicy": "default:podinfo-app.statefulset:tag"}`, 1), automated)
	if got := e.remote.File(releaseFile); got != want {
		t.Fatalf("FLX-16 remote file:\n%s", got)
	}
	if msg := e.remote.Head().Message; !strings.HasPrefix(msg, "flux-retro: automate statefulset default/podinfo\n") ||
		!strings.Contains(msg, "Workload: StatefulSet default/podinfo") {
		t.Errorf("CTL-21 commit message = %q", msg)
	}
	e.syncRelease()
	n := e.remote.Commits()
	e.reconcile()
	if len(e.automations()) != 1 || e.remote.Commits() != n || len(e.reasons("StatefulSet/podinfo")) != 0 {
		t.Fatalf("automations %d, commits %d -> %d, reasons %v", len(e.automations()), n, e.remote.Commits(), e.reasons("StatefulSet/podinfo"))
	}
}

// Spec: FLX-21 DSC-17 — workloads of different kinds that one release
// renders from one line of values get one policy between them.
func TestSharedLineAcrossKinds(t *testing.T) {
	release := helmRelease(podinfoValues, automated)
	hr := fluxtest.HelmRelease(t, release)

	t.Run("FLX-21 a CronJob shares the line a Deployment holds", func(t *testing.T) {
		e := newEnv(t, map[string]string{releaseFile: release}, hr.DeepCopy(),
			fluxtest.RenderedObject(t, hr, manifest("podinfo", podinfoImage)),
			fluxtest.RenderedObject(t, hr, kindManifest("CronJob", "podinfo", podinfoImage)))
		e.reconcile()
		if got := keys(e.policies()); !reflect.DeepEqual(got, []string{"podinfo-app"}) {
			t.Fatalf("policies = %v", got)
		}
		st := e.status("CronJob/podinfo")
		if len(st.Reasons) != 1 || st.Reasons[0].Reason != ReasonSharedLine || !st.Reasons[0].Info ||
			!strings.Contains(st.Reasons[0].Message, "container app of Deployment default/podinfo") ||
			!strings.Contains(st.Reasons[0].Message, "ImagePolicy default/podinfo-app ") {
			t.Fatalf("status = %+v", st)
		}
		if !strings.Contains(e.remote.File(releaseFile), `"default:podinfo-app:tag"`) || e.remote.Commits() != 2 {
			t.Fatalf("remote file:\n%s", e.remote.File(releaseFile))
		}
	})
	t.Run("FLX-21 FLX-22 a Deployment shares the line a StatefulSet holds", func(t *testing.T) {
		e := newEnv(t, map[string]string{releaseFile: release}, hr.DeepCopy(),
			fluxtest.RenderedObject(t, hr, kindManifest("StatefulSet", "db", podinfoImage)),
			fluxtest.RenderedObject(t, hr, manifest("worker", podinfoImage)))
		e.reconcile()
		if got := keys(e.policies()); !reflect.DeepEqual(got, []string{"db-app.statefulset"}) {
			t.Fatalf("policies = %v", got)
		}
		st := e.status("worker")
		if len(st.Reasons) != 1 || st.Reasons[0].Reason != ReasonSharedLine ||
			!strings.Contains(st.Reasons[0].Message, "container app of StatefulSet default/db") ||
			!strings.Contains(st.Reasons[0].Message, "ImagePolicy default/db-app.statefulset ") {
			t.Fatalf("status = %+v", st)
		}
		if !strings.Contains(e.remote.File(releaseFile), `"default:db-app.statefulset:tag"`) {
			t.Fatalf("remote file:\n%s", e.remote.File(releaseFile))
		}
	})
}

// Spec: DSC-17 DSC-20 FLX-21 — a workload an operator made from a custom
// resource a release renders carries the release's labels, but takes
// neither its intent nor its place in the values.
func TestOwnedWorkloadWithReleaseLabels(t *testing.T) {
	release := helmRelease(podinfoValues, automated)
	hr := fluxtest.HelmRelease(t, release)
	// "alertmanager" sorts before "podinfo" and runs the same image.
	made := fluxtest.RenderedObject(t, hr, kindManifest("StatefulSet", "alertmanager", podinfoImage))
	owner := true
	made.SetOwnerReferences([]metav1.OwnerReference{ownerRef("monitoring.example.com/v1", "Alertmanager", "main", &owner)})
	e := newEnv(t, map[string]string{releaseFile: release}, hr, made,
		fluxtest.RenderedObject(t, hr, manifest("podinfo", podinfoImage)))
	e.reconcile()

	if got := keys(e.policies()); !reflect.DeepEqual(got, []string{"podinfo-app"}) {
		t.Fatalf("policies = %v", got)
	}
	if r := e.reasons("StatefulSet/alertmanager"); len(r) != 0 {
		t.Fatalf("DSC-20 the made StatefulSet has reasons %v", r)
	}
	if r := e.reasons("podinfo"); len(r) != 0 {
		t.Fatalf("DSC-17 the rendered Deployment has reasons %v", r)
	}
	if !strings.Contains(e.remote.File(releaseFile), `"default:podinfo-app:tag"`) {
		t.Fatalf("FLX-21 remote file:\n%s", e.remote.File(releaseFile))
	}
}

// Spec: CTL-18 CTL-19 CTL-21 — the automation is woken, and a refused
// commit held back, for a StatefulSet as for a Deployment; a StatefulSet's
// refusal is held under its own key, apart from a Deployment of its name.
func TestWakeAndRefusalByKind(t *testing.T) {
	const requested = "reconcile.fluxcd.io/requestedAt"

	t.Run("CTL-18 CTL-21 a StatefulSet automated after it was tracked wakes the automation", func(t *testing.T) {
		const first, store = "apps/first.yaml", "apps/store.yaml"
		e := newEnv(t, map[string]string{
			first: manifest("first", podinfoImage, automated),
			store: kindManifest(flux.KindStatefulSet, "store", podinfoImage, tracked),
		})
		e.sync(first, store)
		e.reconcile() // the Deployment's marker
		e.sync(first, store)
		e.reconcile()
		if autos := e.automations(); len(autos) != 1 || autos[0].Annotations[requested] != "" {
			t.Fatalf("automations = %+v", autos)
		}
		if _, ok := e.policies()["store-app.statefulset"]; !ok {
			t.Fatalf("policies = %v", keys(e.policies()))
		}

		// The annotation, pushed by hand: the controller writes the marker.
		e.push(map[string]string{store: kindManifest(flux.KindStatefulSet, "store", podinfoImage, automated)})
		e.sync(first, store)
		e.reconcile()
		if !strings.Contains(e.remote.File(store), `"default:store-app.statefulset"`) {
			t.Fatalf("no marker:\n%s", e.remote.File(store))
		}
		if at := e.automations()[0].Annotations[requested]; at == "" {
			t.Fatal("the automation was not asked for a run for the StatefulSet's marker")
		}
	})

	t.Run("CTL-19 CTL-21 a refusal is held for the StatefulSet, apart from a Deployment of its name", func(t *testing.T) {
		const dFile, sFile = "apps/deployment.yaml", "apps/statefulset.yaml"
		e := newEnv(t, map[string]string{
			dFile: manifest("web", "ghcr.io/acme/web:1.0.0", automated),
			sFile: kindManifest(flux.KindStatefulSet, "web", "ghcr.io/acme/store:2.0.0", automated),
		})
		e.sync(dFile, sFile)
		e.remote.Protect("GH013: Repository rule violations found for refs/heads/main.", "- Changes must be made through a pull request.")
		now := time.Now()
		e.r.now = func() time.Time { return now }
		res := e.reconcile()
		if res.RequeueAfter != refusedRetry {
			t.Fatalf("RequeueAfter = %v", res.RequeueAfter)
		}
		for _, id := range []string{"web", "StatefulSet/web"} {
			if got := e.reasons(id); !reflect.DeepEqual(got, []string{ReasonPushRefused}) {
				t.Errorf("%s: reasons = %v", id, got)
			}
			if _, ok := e.r.held[types.NamespacedName{Namespace: "default", Name: id}]; !ok {
				t.Errorf("%s: no commit held; held = %v", id, e.r.held)
			}
		}
		onKind := false
		for _, ev := range e.events.events {
			if ev.reason == ReasonPushRefused && reflect.TypeOf(ev.object) == reflect.TypeOf(&appsv1.StatefulSet{}) {
				onKind = true
			}
		}
		if !onKind {
			t.Errorf("CTL-10 no refusal recorded on the StatefulSet: %+v", e.events.events)
		}

	})
}

// Spec: DSC-21 — an annotation put by hand on a controller of a Flux that
// `flux bootstrap` installed leads to no commit, and the status says why.
func TestBootstrappedFluxIsNotWritten(t *testing.T) {
	const file = "apps/gotk-components.yaml"
	m := strings.Replace(kindManifest("Deployment", "source-controller", podinfoImage),
		"metadata:\n", "metadata:\n  labels:\n    app.kubernetes.io/part-of: flux\n", 1)
	e := newEnv(t, map[string]string{file: m})
	var d appsv1.Deployment
	key := client.ObjectKey{Namespace: "default", Name: "source-controller"}
	if err := e.c.Get(context.Background(), key, &d); err != nil {
		t.Fatal(err)
	}
	if d.Labels[flux.PartOfLabel] != "flux" {
		t.Fatalf("labels = %v", d.Labels)
	}
	// kubectl annotate, not a commit.
	d.Annotations = map[string]string{P + "automated": "true"}
	if err := e.c.Update(context.Background(), &d); err != nil {
		t.Fatal(err)
	}
	seed := e.remote.Commits()
	e.reconcile()

	st := e.status("source-controller")
	if len(st.Reasons) != 1 || st.Reasons[0].Reason != flux.ReasonFluxBootstrap || !strings.Contains(st.Reasons[0].Message, "flux bootstrap") {
		t.Fatalf("DSC-21 status = %+v", st)
	}
	if e.remote.Commits() != seed || strings.Contains(e.remote.File(file), "$imagepolicy") || len(e.automations()) != 0 {
		t.Fatalf("DSC-21 Git was written: commits %d -> %d", seed, e.remote.Commits())
	}
	if e.cloned() {
		t.Error("DSC-21 the repository was cloned")
	}
}

// Spec: DSC-21 FLX-14 — a marker a release before 0.3.1 committed on a
// controller of a bootstrapped Flux is taken out once it is no longer
// wanted, and its policy is then pruned. While it is wanted, nothing is
// written.
func TestBootstrappedFluxMarkerIsTakenOut(t *testing.T) {
	const file = "apps/gotk-components.yaml"
	const policy = "source-controller-app"
	booted := func(image string, ann ...string) string {
		return strings.Replace(manifest("source-controller", image, ann...),
			"metadata:\n", "metadata:\n  labels:\n    app.kubernetes.io/part-of: flux\n", 1)
	}
	mark := ` # {"$imagepolicy": "default:` + policy + `"}`
	// As 0.3.0 left it: automated, with a marker in Git and the policy
	// marked.
	e := newEnv(t, map[string]string{file: booted(podinfoImage+mark, automated)})
	e.reconcile()
	pol, ok := e.policies()[policy]
	if !ok {
		t.Fatalf("setup: policies = %v", e.policies())
	}
	patch := client.MergeFrom(pol.DeepCopy())
	if pol.Annotations == nil {
		pol.Annotations = map[string]string{}
	}
	pol.Annotations[e.r.Builder.MarkedKey()] = "true"
	if err := e.c.Patch(context.Background(), &pol, patch); err != nil {
		t.Fatal(err)
	}

	t.Run("DSC-21 while it is automated, nothing is written", func(t *testing.T) {
		seed := e.remote.Commits()
		e.reconcile()
		if e.remote.Commits() != seed || !strings.Contains(e.remote.File(file), "$imagepolicy") {
			t.Fatalf("commits %d -> %d:\n%s", seed, e.remote.Commits(), e.remote.File(file))
		}
		if st := e.status("source-controller"); len(st.Reasons) != 1 || st.Reasons[0].Reason != flux.ReasonFluxBootstrap {
			t.Fatalf("status = %+v", st)
		}
		if len(e.automations()) != 0 {
			t.Error("an automation was made for it")
		}
	})
	t.Run("DSC-21 FLX-14 once untracked, the marker is removed and the policy pruned", func(t *testing.T) {
		// The annotation is taken out, the marker left behind.
		e.push(map[string]string{file: booted(podinfoImage + mark)})
		e.sync(file)
		e.reconcile()
		if strings.Contains(e.remote.File(file), "$imagepolicy") {
			t.Fatalf("marker left behind:\n%s", e.remote.File(file))
		}
		e.sync(file)
		e.reconcile()
		if len(e.policies()) != 0 || len(e.repos()) != 0 || len(e.automations()) != 0 {
			t.Fatalf("objects left behind: %v", e.policies())
		}
	})
}
