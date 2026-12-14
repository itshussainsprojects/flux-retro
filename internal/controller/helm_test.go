package controller

import (
	"context"
	"strings"
	"testing"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/fluxtest"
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
