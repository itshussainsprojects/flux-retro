package controller

import (
	"context"
	"strings"
	"testing"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/yamledit"
)

const releaseFile = "apps/release.yaml"

// helmRelease is a HelmRelease in the namespace releases whose chart renders
// the Deployment default/podinfo. values is the body of spec.values.
func helmRelease(values string, ann ...string) string {
	annotations := ""
	if len(ann) > 0 {
		annotations = "  annotations:\n"
		for _, a := range ann {
			annotations += "    " + a + "\n"
		}
	}
	return `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: podinfo
  namespace: releases
` + annotations + `spec:
  targetNamespace: default
  values:
` + values
}

const podinfoValues = `    replicaCount: 2
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0
`

// newHelmEnv is a cluster in which Flux has applied the HelmRelease in Git
// and helm-controller has rendered default/podinfo from it. deployAnn are
// annotations the chart put on the Deployment.
func newHelmEnv(t *testing.T, release string, deployAnn ...string) *env {
	t.Helper()
	hr := fluxtest.HelmRelease(t, release)
	d := fluxtest.Rendered(t, hr, manifest("podinfo", podinfoImage, deployAnn...))
	return newEnv(t, map[string]string{releaseFile: release}, hr, d)
}

func (e *env) syncRelease() {
	e.t.Helper()
	fluxtest.SyncRelease(e.t, e.c, e.remote.SHA(), e.remote.File(releaseFile))
}

// Spec: ANN-18 FLX-16 — a workload a chart renders is driven from its
// HelmRelease, and what is generated for it still belongs to the Deployment.
func TestHelmReleaseWorkload(t *testing.T) {
	e := newHelmEnv(t, helmRelease(podinfoValues, automated))
	e.reconcile()

	t.Run("ANN-18 FLX-16 the HelmRelease's annotations produce the Deployment's objects", func(t *testing.T) {
		pol, ok := e.policies()["podinfo-app"]
		if !ok {
			t.Fatalf("policies = %v", e.policies())
		}
		if len(pol.OwnerReferences) != 1 || pol.OwnerReferences[0].Kind != "Deployment" || pol.OwnerReferences[0].Name != "podinfo" {
			t.Errorf("owner = %+v", pol.OwnerReferences)
		}
		if repos := e.repos(); len(repos) != 1 || repos[0].Spec.Image != "ghcr.io/stefanprodan/podinfo" {
			t.Errorf("repositories = %+v", repos)
		}
		if got := e.policiesIn("releases"); len(got) != 0 {
			t.Errorf("policies in the HelmRelease's namespace: %v", got)
		}
	})

	t.Run("FLX-16 the marker goes on the tag line of the values and names the Deployment's policy", func(t *testing.T) {
		want := helmRelease(strings.Replace(podinfoValues, "tag: 6.5.0",
			`tag: 6.5.0 # {"$imagepolicy": "default:podinfo-app:tag"}`, 1), automated)
		if got := e.remote.File(releaseFile); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		if msg := e.remote.Head().Message; !strings.Contains(msg, "Workload: Deployment default/podinfo") {
			t.Errorf("commit message = %q", msg)
		}
	})

	t.Run("FLX-16 once Flux has applied it the automation exists and nothing more is written", func(t *testing.T) {
		e.syncRelease()
		n := e.remote.Commits()
		e.reconcile()
		if autos := e.automations(); len(autos) != 1 {
			t.Fatalf("automations = %d", len(autos))
		}
		if e.remote.Commits() != n {
			t.Fatal("a second commit was made")
		}
		if r := e.reasons("podinfo"); len(r) != 0 {
			t.Errorf("reasons = %v", r)
		}
	})

	t.Run("FLX-16 a tag Flux has raised in Git and the chart has not rolled out yet leaves the marker alone", func(t *testing.T) {
		e.push(map[string]string{releaseFile: strings.Replace(e.remote.File(releaseFile), "6.5.0", "6.6.0", 1)})
		e.syncRelease()
		n := e.remote.Commits()
		e.reconcile()
		if e.remote.Commits() != n || len(e.reasons("podinfo")) != 0 {
			t.Fatalf("commits %d -> %d, reasons %v", n, e.remote.Commits(), e.reasons("podinfo"))
		}
	})

	t.Run("ANN-18 taking the annotation off the HelmRelease takes the marker off", func(t *testing.T) {
		e.push(map[string]string{releaseFile: strings.Replace(e.remote.File(releaseFile), automated, tracked, 1)})
		e.syncRelease()
		e.reconcile()
		if got := e.remote.File(releaseFile); strings.Contains(got, "$imagepolicy") {
			t.Fatalf("the marker is still there:\n%s", got)
		}
	})
}

// Spec: ANN-18 — annotations a chart puts on the Deployment it renders are
// not flux-retro's to read.
func TestRenderedDeploymentAnnotationsAreNotRead(t *testing.T) {
	e := newHelmEnv(t, helmRelease(podinfoValues), automated)
	e.reconcile()
	if len(e.policies()) != 0 || e.remote.Commits() != 1 {
		t.Fatalf("policies = %v, commits = %d", e.policies(), e.remote.Commits())
	}
}

// Spec: DSC-9 — nothing is written while helm-controller is still upgrading.
func TestHelmReleaseSyncGuard(t *testing.T) {
	e := newHelmEnv(t, helmRelease(podinfoValues, automated))
	ctx := context.Background()
	key := types.NamespacedName{Namespace: "releases", Name: "podinfo"}
	var hr helmv2.HelmRelease
	if err := e.c.Get(ctx, key, &hr); err != nil {
		t.Fatal(err)
	}
	hr.Status.ObservedGeneration = 0
	if err := e.c.Update(ctx, &hr); err != nil {
		t.Fatal(err)
	}

	res := e.reconcile()
	if e.remote.Commits() != 1 {
		t.Fatal("a commit was made while the release was upgrading")
	}
	st := e.status("podinfo")
	if got := e.reasons("podinfo"); len(got) != 1 || got[0] != ReasonWaitingForSync ||
		!strings.Contains(st.Reasons[0].Message, "HelmRelease releases/podinfo") {
		t.Fatalf("reasons = %+v", st.Reasons)
	}
	if res.RequeueAfter == 0 {
		t.Error("no requeue while waiting")
	}

	hr.Status.ObservedGeneration = hr.Generation
	if err := e.c.Update(ctx, &hr); err != nil {
		t.Fatal(err)
	}
	e.reconcile()
	if e.remote.Commits() != 2 {
		t.Fatal("no commit once the release was upgraded")
	}
}

// Spec: LOC-14 CTL-9 — values that do not name the image are reported; the
// image is still scanned.
func TestHelmReleaseValuesRefusal(t *testing.T) {
	e := newHelmEnv(t, helmRelease("    replicaCount: 2\n", automated))
	e.reconcile()
	if got := e.reasons("podinfo"); len(got) != 1 || got[0] != "ValuesImageNotFound" {
		t.Fatalf("reasons = %v", got)
	}
	if e.remote.Commits() != 1 {
		t.Fatal("a commit was made")
	}
	if _, ok := e.policies()["podinfo-app"]; !ok {
		t.Fatal("no policy: the image should still be scanned")
	}
}

// Spec: CTL-1 — a HelmRelease's change, and a change of the Kustomization
// that applies it, reach the namespaces its chart renders into.
func TestHelmReleaseTriggers(t *testing.T) {
	e := newHelmEnv(t, helmRelease(podinfoValues))
	e.r.Helm = true
	ctx := context.Background()

	var hr helmv2.HelmRelease
	if err := e.c.Get(ctx, types.NamespacedName{Namespace: "releases", Name: "podinfo"}, &hr); err != nil {
		t.Fatal(err)
	}
	if reqs := e.r.forHelmRelease(ctx, &hr); len(reqs) != 1 || reqs[0].Name != "default" {
		t.Fatalf("a HelmRelease change enqueues %v", reqs)
	}
	var ks kustomizev1.Kustomization
	if err := e.c.Get(ctx, fluxtest.KustomizationKey, &ks); err != nil {
		t.Fatal(err)
	}
	if reqs := e.r.forKustomization(ctx, &ks); len(reqs) != 1 || reqs[0].Name != "default" {
		t.Fatalf("its Kustomization's change enqueues %v", reqs)
	}
	other := hr.DeepCopy()
	other.Name = "other"
	if reqs := e.r.forHelmRelease(ctx, other); len(reqs) != 0 {
		t.Fatalf("another HelmRelease enqueues %v", reqs)
	}
}

func (e *env) policiesIn(namespace string) []string {
	var l imagev1.ImagePolicyList
	if err := e.c.List(context.Background(), &l, client.InNamespace(namespace)); err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, p := range l.Items {
		out = append(out, p.Name)
	}
	return out
}

// Messages as helm-controller writes them.
const (
	upgradeFailed = "Helm upgrade failed for release default/podinfo with chart podinfo@6.5.4: context deadline exceeded"
	rolledBack    = "Helm rollback to previous release default/podinfo.v3 with chart podinfo@6.5.4 succeeded"
)

// releaseConditions plays helm-controller: it sets what the HelmRelease
// reports about its one generation.
func (e *env) releaseConditions(conditions ...metav1.Condition) {
	e.t.Helper()
	ctx := context.Background()
	var hr helmv2.HelmRelease
	if err := e.c.Get(ctx, types.NamespacedName{Namespace: "releases", Name: "podinfo"}, &hr); err != nil {
		e.t.Fatal(err)
	}
	for i := range conditions {
		conditions[i].ObservedGeneration = hr.Generation
	}
	hr.Status.Conditions = conditions
	if err := e.c.Update(ctx, &hr); err != nil {
		e.t.Fatal(err)
	}
}

// failRelease is an upgrade that failed and that Helm rolled back.
func (e *env) failRelease() {
	e.releaseConditions(
		metav1.Condition{Type: helmv2.ReleasedCondition, Status: metav1.ConditionFalse, Reason: helmv2.UpgradeFailedReason, Message: upgradeFailed},
		metav1.Condition{Type: meta.ReadyCondition, Status: metav1.ConditionFalse, Reason: helmv2.RollbackSucceededReason, Message: rolledBack},
	)
}

// Spec: CTL-17 DSC-16 — a release whose upgrade failed is told from one that
// is still upgrading: it is reported, not waited for, and written to once.
func TestFailedReleaseIsNotWaitedFor(t *testing.T) {
	// Git asks for 6.6.0. That upgrade failed and Helm rolled it back, so
	// the cluster still runs 6.5.0. The annotation asks for a marker.
	ahead := strings.Replace(podinfoValues, "6.5.0", "6.6.0", 1)
	wantMarked := helmRelease(strings.Replace(ahead, "tag: 6.6.0",
		`tag: 6.6.0 # {"$imagepolicy": "default:podinfo-app:tag"}`, 1), automated)

	t.Run("CTL-17 the marker is written although Git is ahead of what runs", func(t *testing.T) {
		e := newHelmEnv(t, helmRelease(ahead, automated))
		e.failRelease()
		res := e.reconcile()

		if got := e.remote.File(releaseFile); got != wantMarked {
			t.Fatalf("remote file:\n%s", got)
		}
		st := e.status("podinfo")
		if len(st.Reasons) != 1 || st.Reasons[0].Reason != ReasonReleaseFailed || st.Reasons[0].Waiting {
			t.Fatalf("reasons = %+v", st.Reasons)
		}
		for _, part := range []string{"HelmRelease releases/podinfo failed", upgradeFailed, rolledBack} {
			if !strings.Contains(st.Reasons[0].Message, part) {
				t.Fatalf("message %q does not say %q", st.Reasons[0].Message, part)
			}
		}
		if res.RequeueAfter != 0 {
			t.Fatalf("comes back on a timer: %v", res.RequeueAfter)
		}
		warned := false
		for _, ev := range e.events.events {
			warned = warned || (ev.reason == ReasonReleaseFailed && ev.warning)
		}
		if !warned {
			t.Fatalf("no Warning event: %+v", e.events.events)
		}

		// Its own commit is waited for like any other (CTL-5), and nothing
		// more is written, before Flux applies it or after.
		commits := e.remote.Commits()
		if res := e.reconcile(); res.RequeueAfter == 0 || e.remote.Commits() != commits {
			t.Fatalf("after the commit: requeue %v, commits %d -> %d", res.RequeueAfter, commits, e.remote.Commits())
		}
		e.syncRelease()
		for i := 0; i < 3; i++ {
			res := e.reconcile()
			if e.remote.Commits() != commits || res.RequeueAfter != 0 {
				t.Fatalf("reconcile %d: commits %d -> %d, requeue %v", i, commits, e.remote.Commits(), res.RequeueAfter)
			}
			if got := e.reasons("podinfo"); len(got) != 1 || got[0] != ReasonReleaseFailed {
				t.Fatalf("reconcile %d: reasons = %v", i, got)
			}
		}
		// The automation is there, so that Flux can write the tag that repairs it.
		if autos := e.automations(); len(autos) != 1 {
			t.Fatalf("automations = %d", len(autos))
		}
		// A reconcile that changes nothing writes nothing to the cluster either.
		e.reconcile()
		if e.writes != 0 {
			t.Fatalf("%d writes to the cluster in a reconcile with nothing to do", e.writes)
		}
	})

	t.Run("CTL-17 a marker that is there is found, and no commit is made", func(t *testing.T) {
		e := newHelmEnv(t, wantMarked)
		e.failRelease()
		res := e.reconcile()
		if e.remote.Commits() != 1 || res.RequeueAfter != 0 {
			t.Fatalf("commits = %d, requeue %v", e.remote.Commits(), res.RequeueAfter)
		}
		if got := e.reasons("podinfo"); len(got) != 1 || got[0] != ReasonReleaseFailed {
			t.Fatalf("reasons = %v", got)
		}
		if autos := e.automations(); len(autos) != 1 {
			t.Fatalf("automations = %d", len(autos))
		}
	})

	t.Run("CTL-17 once the release is upgraded the report is gone", func(t *testing.T) {
		e := newHelmEnv(t, wantMarked)
		e.failRelease()
		e.reconcile()
		e.releaseConditions(metav1.Condition{Type: meta.ReadyCondition, Status: metav1.ConditionTrue, Reason: helmv2.UpgradeSucceededReason})
		fluxtest.Run(t, e.c, types.NamespacedName{Namespace: "default", Name: "podinfo"}, "app", "ghcr.io/stefanprodan/podinfo:6.6.0")
		e.reconcile()
		if got := e.reasons("podinfo"); len(got) != 0 {
			t.Fatalf("reasons = %v", got)
		}
	})

	t.Run("CTL-17 DSC-16 an upgrade under way is still waited for", func(t *testing.T) {
		e := newHelmEnv(t, helmRelease(ahead, automated))
		e.releaseConditions(metav1.Condition{Type: meta.ReadyCondition, Status: metav1.ConditionUnknown, Reason: meta.ProgressingReason, Message: "Running 'upgrade' action with timeout of 5m0s"})
		res := e.reconcile()
		st := e.status("podinfo")
		if e.remote.Commits() != 1 || res.RequeueAfter == 0 || len(st.Reasons) != 1 ||
			st.Reasons[0].Reason != ReasonWaitingForSync || !st.Reasons[0].Waiting {
			t.Fatalf("commits = %d, requeue %v, reasons = %+v", e.remote.Commits(), res.RequeueAfter, st.Reasons)
		}
	})

	t.Run("CTL-17 a failed release the Kustomization has not caught up with is waited for", func(t *testing.T) {
		e := newHelmEnv(t, helmRelease(ahead, automated))
		e.failRelease()
		e.push(map[string]string{releaseFile: helmRelease(ahead, automated) + "# a later commit\n"})
		// source-controller has fetched it; kustomize-controller has not applied it.
		var gr sourcev1.GitRepository
		if err := e.c.Get(context.Background(), fluxtest.GitRepositoryKey, &gr); err != nil {
			t.Fatal(err)
		}
		gr.Status.Artifact.Revision = fluxtest.Revision(e.remote.SHA())
		if err := e.c.Update(context.Background(), &gr); err != nil {
			t.Fatal(err)
		}
		n := e.remote.Commits()
		res := e.reconcile()
		if got := e.reasons("podinfo"); e.remote.Commits() != n || res.RequeueAfter == 0 || len(got) != 1 || got[0] != ReasonWaitingForSync {
			t.Fatalf("commits %d -> %d, requeue %v, reasons = %v", n, e.remote.Commits(), res.RequeueAfter, got)
		}
	})

	t.Run("CTL-4 a release that has not failed is still compared tag for tag", func(t *testing.T) {
		e := newHelmEnv(t, helmRelease(ahead, automated))
		e.reconcile()
		if got := e.reasons("podinfo"); e.remote.Commits() != 1 || len(got) != 1 || got[0] != gitops.ReasonImageMismatch {
			t.Fatalf("commits = %d, reasons = %v", e.remote.Commits(), got)
		}
	})
}

// Spec: DSC-17 FLX-21 — two Deployments of one release that run the same
// image have one line of values, one policy and one marker between them.
func TestTwoDeploymentsOnOneValuesLine(t *testing.T) {
	release := helmRelease(podinfoValues, automated, P+`policy: "semver:^6.0.0"`)
	setup := func(t *testing.T) *env {
		hr := fluxtest.HelmRelease(t, release)
		web := fluxtest.Rendered(t, hr, manifest("podinfo", podinfoImage))
		worker := fluxtest.Rendered(t, hr, manifest("podinfo-worker", podinfoImage))
		// What 0.1.0 made for the second Deployment, and never marked.
		leftover := (flux.Builder{}).Policy(flux.ForDeployment(worker), "app", "leftover", annotations.Policy{SemVer: "^6.0.0"})
		return newEnv(t, map[string]string{releaseFile: release}, hr, web, worker, leftover)
	}

	e := setup(t)
	e.reconcile()

	t.Run("FLX-21 one policy and one marker, the first Deployment's", func(t *testing.T) {
		pols := e.policies()
		if _, ok := pols["podinfo-app"]; !ok || len(pols) != 2 {
			t.Fatalf("policies = %v", pols)
		}
		if _, ok := pols["podinfo-app.newest"]; !ok {
			t.Fatalf("policies = %v", pols)
		}
		want := helmRelease(strings.Replace(podinfoValues, "tag: 6.5.0",
			`tag: 6.5.0 # {"$imagepolicy": "default:podinfo-app:tag"}`, 1), automated, P+`policy: "semver:^6.0.0"`)
		if got := e.remote.File(releaseFile); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		if e.remote.Commits() != 2 {
			t.Fatalf("commits = %d", e.remote.Commits())
		}
	})

	t.Run("FLX-21 FLX-14 a policy made for the second one earlier is pruned", func(t *testing.T) {
		if _, ok := e.policies()["podinfo-worker-app"]; ok {
			t.Fatal("the second Deployment still has a policy of its own")
		}
	})

	t.Run("FLX-21 the second is reported as sharing, by which policy, and not as someone else's marker", func(t *testing.T) {
		e.syncRelease()
		n := e.remote.Commits()
		e.reconcile()
		if e.remote.Commits() != n {
			t.Fatal("a second commit was made")
		}
		if got := e.reasons("podinfo"); len(got) != 0 {
			t.Fatalf("the holder's reasons = %v", got)
		}
		st := e.status("podinfo-worker")
		if len(st.Reasons) != 1 {
			t.Fatalf("reasons = %+v", st.Reasons)
		}
		r := st.Reasons[0]
		if r.Reason != ReasonSharedLine || r.Container != "app" || !r.Info || r.Waiting {
			t.Fatalf("reason = %+v", r)
		}
		for _, part := range []string{
			"updated together with container app of Deployment default/podinfo",
			podinfoImage, "HelmRelease releases/podinfo", "ImagePolicy default/podinfo-app (semver:^6.0.0)",
		} {
			if !strings.Contains(r.Message, part) {
				t.Fatalf("message %q does not say %q", r.Message, part)
			}
		}
		if autos := e.automations(); len(autos) != 1 {
			t.Fatalf("automations = %d", len(autos))
		}
	})

	t.Run("FLX-21 sharing is a Normal event, and no ForeignMarker is reported", func(t *testing.T) {
		e := setup(t)
		e.reconcile()
		seen := false
		for _, ev := range e.events.events {
			if ev.reason == yamledit.ReasonForeignMarker {
				t.Fatalf("event %+v", ev)
			}
			if ev.reason == ReasonSharedLine {
				seen = true
				if ev.warning || ev.workload != "podinfo-worker" {
					t.Fatalf("event %+v", ev)
				}
			}
		}
		if !seen {
			t.Fatalf("events = %+v", e.events.events)
		}
	})

	t.Run("DSC-17 CTL-4 a Deployment at another tag does not share, and is told what is wrong", func(t *testing.T) {
		e := setup(t)
		fluxtest.Run(t, e.c, types.NamespacedName{Namespace: "default", Name: "podinfo-worker"}, "app", "ghcr.io/stefanprodan/podinfo:6.4.0")
		e.reconcile()
		e.syncRelease()
		e.reconcile()
		if _, ok := e.policies()["podinfo-worker-app"]; !ok {
			t.Fatalf("policies = %v", e.policies())
		}
		if got := e.reasons("podinfo-worker"); len(got) != 1 || got[0] != gitops.ReasonImageMismatch {
			t.Fatalf("reasons = %v", got)
		}
		if got := e.reasons("podinfo"); len(got) != 0 {
			t.Fatalf("the first Deployment's reasons = %v", got)
		}
	})

	t.Run("FLX-21 FLX-13 with every image scanned, an untracked release still gets one policy for the line", func(t *testing.T) {
		plain := helmRelease(podinfoValues)
		hr := fluxtest.HelmRelease(t, plain)
		e := newEnv(t, map[string]string{releaseFile: plain}, hr,
			fluxtest.Rendered(t, hr, manifest("podinfo", podinfoImage)),
			fluxtest.Rendered(t, hr, manifest("podinfo-worker", podinfoImage)))
		e.r.Config.ScanAll = true
		e.reconcile()
		pols := e.policies()
		if _, ok := pols["podinfo-app"]; !ok || len(pols) != 1 {
			t.Fatalf("policies = %v", pols)
		}
		// Nothing is tracked, so there is nothing to say about it.
		if got := e.reasons("podinfo-worker"); len(got) != 0 {
			t.Fatalf("reasons = %v", got)
		}
	})
}
