package controller

import (
	"context"
	"strings"
	"testing"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

const (
	chartFile = "apps/chart.yaml"
	fluxFile  = "apps/flux.yaml"
)

// chart is an OCIRepository default/podinfo holding the podinfo chart. ref
// is the body of spec.ref.
func chart(ref string, ann ...string) string {
	annotations := ""
	if len(ann) > 0 {
		annotations = "  annotations:\n"
		for _, a := range ann {
			annotations += "    " + a + "\n"
		}
	}
	return `apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: podinfo
  namespace: default
` + annotations + `spec:
  interval: 10m
  url: oci://ghcr.io/stefanprodan/charts/podinfo
  ref:
    ` + ref + `
`
}

// chartRelease is a HelmRelease that takes its chart from default/podinfo.
const chartRelease = `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: podinfo
  namespace: default
spec:
  chartRef:
    kind: OCIRepository
    name: podinfo
`

// newChartEnv is a cluster in which Flux has applied the OCIRepository in
// Git, and a HelmRelease installs the chart it holds.
func newChartEnv(t *testing.T, manifest string, extra ...client.Object) *env {
	t.Helper()
	objs := append([]client.Object{fluxtest.Chart(t, manifest), fluxtest.HelmRelease(t, chartRelease)}, extra...)
	e := newEnv(t, map[string]string{chartFile: manifest}, objs...)
	e.r.Helm, e.r.Charts = true, true
	return e
}

// Spec: DSC-10 FLX-18 ANN-19 CTL-16 — a chart's OCIRepository is a workload
// with one version line, driven by its own annotations.
func TestChartWorkload(t *testing.T) {
	e := newChartEnv(t, chart(`tag: "6.5.0"`, automated, P+`policy: semver:^6.0.0`))
	e.reconcile()

	t.Run("FLX-18 the chart's versions are scanned where it is published", func(t *testing.T) {
		repos := e.repos()
		if len(repos) != 1 || repos[0].Spec.Image != "ghcr.io/stefanprodan/charts/podinfo" {
			t.Fatalf("repositories = %+v", repos)
		}
	})
	t.Run("FLX-18 ANN-19 its policy is the OCIRepository's own", func(t *testing.T) {
		pol, ok := e.policies()["podinfo.chart"]
		if !ok {
			t.Fatalf("policies = %v", e.policies())
		}
		if pol.Spec.Policy.SemVer == nil || pol.Spec.Policy.SemVer.Range != "^6.0.0" {
			t.Errorf("policy = %+v", pol.Spec.Policy)
		}
		if len(pol.OwnerReferences) != 1 || pol.OwnerReferences[0].Kind != "OCIRepository" || pol.OwnerReferences[0].Name != "podinfo" ||
			pol.OwnerReferences[0].APIVersion != "source.toolkit.fluxcd.io/v1" {
			t.Errorf("owner = %+v", pol.OwnerReferences)
		}
		if got := pol.Annotations[e.r.Builder.WorkloadKey()]; got != "OCIRepository/podinfo" {
			t.Errorf("workload annotation = %q", got)
		}
		if _, ok := e.policies()["podinfo.chart.newest"]; !ok {
			t.Error("no policy that looks past the range")
		}
	})
	t.Run("CTL-16 the marker goes on the tag, in one commit that names the chart", func(t *testing.T) {
		if e.remote.Commits() != 2 {
			t.Fatalf("commits = %d", e.remote.Commits())
		}
		if got := e.remote.File(chartFile); !strings.Contains(got, `tag: "6.5.0" # {"$imagepolicy": "default:podinfo.chart:tag"}`) {
			t.Fatalf("file:\n%s", got)
		}
		msg := e.remote.Head().Message
		if !strings.Contains(msg, "automate chart default/podinfo") || !strings.Contains(msg, "Workload: OCIRepository default/podinfo") {
			t.Errorf("message:\n%s", msg)
		}
		if st := e.status("OCIRepository/podinfo"); st.LastCommit == "" {
			t.Errorf("status = %+v", st)
		}
	})
	t.Run("CTL-16 the automation follows once Flux has the commit", func(t *testing.T) {
		fluxtest.SyncChart(t, e.c, e.remote.SHA(), e.remote.File(chartFile))
		e.reconcile()
		if autos := e.automations(); len(autos) != 1 {
			t.Fatalf("automations = %+v", autos)
		}
		if got := e.reasons("OCIRepository/podinfo"); len(got) != 0 {
			t.Errorf("reasons = %v", got)
		}
		e.reconcile()
		if e.writes != 0 || e.remote.Commits() != 2 {
			t.Errorf("a settled chart was written to again: %d writes, %d commits", e.writes, e.remote.Commits())
		}
	})
	t.Run("CTL-16 turning it off takes the marker away", func(t *testing.T) {
		e.push(map[string]string{chartFile: strings.Replace(e.remote.File(chartFile), automated, tracked, 1)})
		fluxtest.SyncChart(t, e.c, e.remote.SHA(), e.remote.File(chartFile))
		e.reconcile()
		if got := e.remote.File(chartFile); strings.Contains(got, "$imagepolicy") {
			t.Fatalf("file:\n%s", got)
		}
		if !strings.Contains(e.remote.Head().Message, "stop automating chart default/podinfo") {
			t.Errorf("message:\n%s", e.remote.Head().Message)
		}
	})
}

// Spec: DSC-10 — an OCIRepository that holds no chart is no workload, and
// neither is anything while the cluster's OCIRepositories are not read.
func TestChartDiscovery(t *testing.T) {
	manifest := chart(`tag: "6.5.0"`, automated)

	t.Run("no HelmRelease uses it", func(t *testing.T) {
		e := newEnv(t, map[string]string{chartFile: manifest}, fluxtest.Chart(t, manifest))
		e.r.Helm, e.r.Charts = true, true
		e.reconcile()
		if len(e.policies()) != 0 || e.remote.Commits() != 1 {
			t.Fatalf("policies = %v, commits = %d", e.policies(), e.remote.Commits())
		}
	})
	t.Run("its layer selector says it is a chart", func(t *testing.T) {
		o := fluxtest.Chart(t, manifest)
		o.Spec.LayerSelector = &sourcev1.OCILayerSelector{MediaType: "application/vnd.cncf.helm.chart.content.v1.tar+gzip"}
		e := newEnv(t, map[string]string{chartFile: manifest}, o)
		e.r.Charts = true
		e.reconcile()
		if _, ok := e.policies()["podinfo.chart"]; !ok {
			t.Fatalf("policies = %v", e.policies())
		}
	})
	t.Run("OCIRepositories are not served", func(t *testing.T) {
		e := newChartEnv(t, manifest)
		e.r.Charts = false
		e.reconcile()
		if len(e.policies()) != 0 {
			t.Fatalf("policies = %v", e.policies())
		}
	})
}

// Spec: DSC-11 CTL-16 — a chart that follows a range is automated by Flux
// already; one pinned by digest or with no tag has no version to follow.
// None of them is written to.
func TestChartWithoutPin(t *testing.T) {
	t.Run("a range", func(t *testing.T) {
		e := newChartEnv(t, chart(`semver: "6.x"`, automated))
		e.reconcile()
		if e.remote.Commits() != 1 {
			t.Fatal("a commit was made")
		}
		st := e.status("OCIRepository/podinfo")
		if len(st.Reasons) != 1 || st.Reasons[0].Reason != flux.ReasonFollowsRange || !strings.Contains(st.Reasons[0].Message, `"6.x"`) {
			t.Fatalf("reasons = %+v", st.Reasons)
		}
		if _, ok := e.policies()["podinfo.chart"]; !ok {
			t.Error("no policy: the chart's versions should still be scanned")
		}
		if len(e.automations()) != 0 {
			t.Error("an automation was made")
		}
	})
	t.Run("a range nobody asked to automate is not reported", func(t *testing.T) {
		e := newChartEnv(t, chart(`semver: "6.x"`))
		e.r.Config.ScanAll = true
		e.reconcile()
		if got := e.reasons("OCIRepository/podinfo"); len(got) != 0 {
			t.Fatalf("reasons = %v", got)
		}
		if _, ok := e.policies()["podinfo.chart"]; !ok {
			t.Error("no policy under scan-all")
		}
	})
	t.Run("a digest", func(t *testing.T) {
		e := newChartEnv(t, chart(`digest: sha256:0123`, automated))
		e.reconcile()
		if got := e.reasons("OCIRepository/podinfo"); len(got) != 1 || got[0] != flux.ReasonDigestPinned {
			t.Fatalf("reasons = %v", got)
		}
		if len(e.policies()) != 0 || e.remote.Commits() != 1 {
			t.Errorf("policies = %v, commits = %d", e.policies(), e.remote.Commits())
		}
	})
}

// Spec: DSC-13 — nothing is committed for a chart whose change Flux has
// applied but source-controller has not yet fetched.
func TestChartWaitsForItsController(t *testing.T) {
	manifest := chart(`tag: "6.5.0"`, automated)
	o := fluxtest.Chart(t, manifest)
	o.Generation = 2
	e := newChartEnv(t, manifest)
	if err := e.c.Delete(context.Background(), fluxtest.Chart(t, manifest)); err != nil {
		t.Fatal(err)
	}
	if err := e.c.Create(context.Background(), o); err != nil {
		t.Fatal(err)
	}

	res := e.reconcile()
	if e.remote.Commits() != 1 {
		t.Fatal("a commit was made while the chart was being fetched")
	}
	st := e.status("OCIRepository/podinfo")
	if len(st.Reasons) != 1 || st.Reasons[0].Reason != ReasonWaitingForSync || !strings.Contains(st.Reasons[0].Message, "OCIRepository default/podinfo is not ready yet") {
		t.Fatalf("reasons = %+v", st.Reasons)
	}
	if res.RequeueAfter == 0 {
		t.Error("no requeue while waiting")
	}
}

// Spec: CTL-17 DSC-22 — a chart or FluxInstance that has failed is reported
// with its controller's message, not waited for, and its marker is written.
func TestFailedChartOrInstanceIsNotWaitedFor(t *testing.T) {
	t.Run("CTL-17 DSC-22 a chart whose tag cannot be fetched", func(t *testing.T) {
		manifest := chart(`tag: "9.9.9"`, automated)
		e := newChartEnv(t, manifest)
		var o sourcev1.OCIRepository
		if err := e.c.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "podinfo"}, &o); err != nil {
			t.Fatal(err)
		}
		o.Status.Conditions = []metav1.Condition{{
			Type: "Ready", Status: metav1.ConditionFalse, Reason: "OCIArtifactPullFailed", Message: "MANIFEST_UNKNOWN: 9.9.9", ObservedGeneration: 1,
		}}
		if err := e.c.Update(context.Background(), &o); err != nil {
			t.Fatal(err)
		}

		res := e.reconcile()
		st := e.status("OCIRepository/podinfo")
		if len(st.Reasons) != 1 || st.Reasons[0].Reason != ReasonFailed || st.Reasons[0].Waiting ||
			st.Reasons[0].Message != "OCIRepository default/podinfo failed: MANIFEST_UNKNOWN: 9.9.9" {
			t.Fatalf("reasons = %+v", st.Reasons)
		}
		if res.RequeueAfter != 0 {
			t.Errorf("comes back on a timer: %v", res.RequeueAfter)
		}
		if got := e.remote.File(chartFile); e.remote.Commits() != 2 || !strings.Contains(got, `tag: "9.9.9" # {"$imagepolicy": "default:podinfo.chart:tag"}`) {
			t.Fatalf("commits = %d, file:\n%s", e.remote.Commits(), got)
		}
	})

	t.Run("CTL-17 DSC-22 a FluxInstance asked for a version its operator does not ship", func(t *testing.T) {
		manifest := instance(pinned261, automated)
		u := fluxtest.Instance(t, manifest, "v2.6.0")
		u.Object["status"].(map[string]any)["conditions"] = []any{map[string]any{
			"type": "Ready", "status": "False", "reason": "ReconciliationFailed", "message": "no match found for 2.6.1", "observedGeneration": int64(1),
		}}
		e := newEnv(t, map[string]string{fluxFile: manifest}, u)
		e.r.Instances = true

		e.reconcile()
		st := e.status("FluxInstance/flux")
		if len(st.Reasons) != 1 || st.Reasons[0].Reason != ReasonFailed || st.Reasons[0].Waiting ||
			st.Reasons[0].Message != "FluxInstance default/flux failed: no match found for 2.6.1" {
			t.Fatalf("reasons = %+v", st.Reasons)
		}
		if e.remote.Commits() != 2 {
			t.Fatalf("commits = %d", e.remote.Commits())
		}
	})
}

// instance is a FluxInstance default/flux. distribution is the body of
// spec.distribution.
func instance(distribution string, ann ...string) string {
	annotations := ""
	if len(ann) > 0 {
		annotations = "  annotations:\n"
		for _, a := range ann {
			annotations += "    " + a + "\n"
		}
	}
	return `apiVersion: fluxcd.controlplane.io/v1
kind: FluxInstance
metadata:
  name: flux
  namespace: default
` + annotations + `spec:
  distribution:
` + distribution
}

const pinned261 = `    version: "2.6.1"
    registry: ghcr.io/fluxcd
`

func newInstanceEnv(t *testing.T, manifest, running string, extra ...client.Object) *env {
	t.Helper()
	objs := append([]client.Object{fluxtest.Instance(t, manifest, running)}, extra...)
	e := newEnv(t, map[string]string{fluxFile: manifest}, objs...)
	e.r.Instances = true
	return e
}

func outdated(name, message string) *corev1.Event {
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: "default", Name: name},
		InvolvedObject: corev1.ObjectReference{Kind: "FluxInstance", Namespace: "default", Name: "flux"},
		Reason:         flux.OutdatedReason,
		Message:        message,
	}
}

func (e *env) fluxRange() string {
	e.t.Helper()
	pol, ok := e.policies()["flux.flux"]
	if !ok || pol.Spec.Policy.SemVer == nil {
		e.t.Fatalf("policies = %v", e.policies())
	}
	return pol.Spec.Policy.SemVer.Range
}

// Spec: DSC-12 FLX-19 CTL-16 — a FluxInstance is a workload with one
// version line, and its policy never selects a Flux its operator would
// refuse.
func TestFluxInstanceWorkload(t *testing.T) {
	e := newInstanceEnv(t, instance(pinned261, automated), "v2.6.1")
	res := e.reconcile()

	t.Run("DSC-12 Flux's releases are scanned at its manifests", func(t *testing.T) {
		repos := e.repos()
		if len(repos) != 1 || repos[0].Spec.Image != "ghcr.io/fluxcd/flux-manifests" {
			t.Fatalf("repositories = %+v", repos)
		}
		pol := e.policies()["flux.flux"]
		if len(pol.OwnerReferences) != 1 || pol.OwnerReferences[0].Kind != "FluxInstance" || pol.OwnerReferences[0].APIVersion != "fluxcd.controlplane.io/v1" {
			t.Errorf("owner = %+v", pol.OwnerReferences)
		}
	})
	t.Run("FLX-19 the policy stops at what runs, and another looks past it", func(t *testing.T) {
		if got := e.fluxRange(); got != "<=2.6.1" {
			t.Fatalf("range = %q", got)
		}
		newest, ok := e.policies()["flux.flux.newest"]
		if !ok || newest.Spec.Policy.SemVer.Range != "*" {
			t.Fatalf("newest = %+v", newest.Spec.Policy)
		}
		if res.RequeueAfter != capRecheck {
			t.Errorf("requeue = %v", res.RequeueAfter)
		}
	})
	t.Run("CTL-16 the marker goes on the version", func(t *testing.T) {
		if got := e.remote.File(fluxFile); !strings.Contains(got, `version: "2.6.1" # {"$imagepolicy": "default:flux.flux:tag"}`) {
			t.Fatalf("file:\n%s", got)
		}
		if !strings.Contains(e.remote.Head().Message, "automate Flux default/flux") {
			t.Errorf("message:\n%s", e.remote.Head().Message)
		}
	})
	t.Run("FLX-19 the operator's word that it installs a newer Flux raises the cap", func(t *testing.T) {
		fluxtest.SyncInstance(t, e.c, e.remote.SHA(), e.remote.File(fluxFile), "v2.6.1")
		ev := outdated("flux.1", "Flux v2.6.1 is outdated, the latest stable version is v2.6.4")
		if err := e.c.Create(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		e.reconcile()
		if got := e.fluxRange(); got != "<=2.6.4" {
			t.Fatalf("range = %q", got)
		}
		if len(e.automations()) != 1 {
			t.Errorf("automations = %+v", e.automations())
		}
	})
	t.Run("FLX-19 what was learned outlives the event", func(t *testing.T) {
		if err := e.c.Delete(context.Background(), outdated("flux.1", "")); err != nil {
			t.Fatal(err)
		}
		e.reconcile()
		if got := e.fluxRange(); got != "<=2.6.4" {
			t.Fatalf("range = %q", got)
		}
	})
}

// Spec: FLX-19 — the cap narrows the range that was asked for.
func TestFluxInstanceCapNarrowsTheRange(t *testing.T) {
	e := newInstanceEnv(t, instance(pinned261, tracked, P+`policy: "semver:~2.5.0 || ^2.6.0"`), "v2.6.1")
	e.reconcile()
	if got := e.fluxRange(); got != "~2.5.0 <=2.6.1 || ^2.6.0 <=2.6.1" {
		t.Fatalf("range = %q", got)
	}
}

// Spec: DSC-12 — what the operator installs for a FluxInstance is not a
// workload of its own; a FluxInstance that follows a range or installs from
// another registry is not written to.
func TestFluxInstanceDiscovery(t *testing.T) {
	t.Run("the controllers are not rows", func(t *testing.T) {
		d := fluxtest.Deployment(t, manifest("source-controller", "ghcr.io/fluxcd/source-controller:v1.6.1"))
		d.Labels = map[string]string{flux.InstanceNameLabel: "flux", flux.InstanceNamespaceLabel: "default"}
		e := newInstanceEnv(t, instance(pinned261), "v2.6.1", d)
		e.r.Config.ScanAll = true
		e.reconcile()
		if _, ok := e.policies()["source-controller-app"]; ok {
			t.Fatalf("policies = %v", e.policies())
		}
		if _, ok := e.policies()["flux.flux"]; !ok {
			t.Fatalf("policies = %v", e.policies())
		}
	})
	t.Run("what the operator installs is not a row, of whatever kind", func(t *testing.T) {
		installed := map[string]string{flux.InstanceNameLabel: "flux", flux.InstanceNamespaceLabel: "default"}
		var extra []client.Object
		for _, kind := range []string{flux.KindStatefulSet, flux.KindDaemonSet, flux.KindCronJob} {
			o := fluxtest.Object(t, kindManifest(kind, "helper", "ghcr.io/fluxcd/helper:v1.0.0"))
			o.SetLabels(installed)
			extra = append(extra, o)
		}
		// One that the operator did not install is a workload like any other.
		extra = append(extra, fluxtest.Object(t, kindManifest(flux.KindDaemonSet, "agent", "ghcr.io/acme/agent:1.0.0")))
		e := newInstanceEnv(t, instance(pinned261), "v2.6.1", extra...)
		e.r.Config.ScanAll = true
		e.reconcile()
		got := keys(e.policies())
		for _, name := range got {
			if strings.HasPrefix(name, "helper-") {
				t.Errorf("a policy was made for what the operator installed: %s", name)
			}
		}
		if _, ok := e.policies()["agent-app.daemonset"]; !ok {
			t.Errorf("policies = %v", got)
		}
	})
	t.Run("a range", func(t *testing.T) {
		e := newInstanceEnv(t, instance("    version: \"2.x\"\n    registry: ghcr.io/fluxcd\n", automated), "v2.6.1")
		e.reconcile()
		if got := e.reasons("FluxInstance/flux"); len(got) != 1 || got[0] != flux.ReasonFollowsRange {
			t.Fatalf("reasons = %v", got)
		}
		if e.remote.Commits() != 1 {
			t.Error("a commit was made")
		}
	})
	t.Run("another registry", func(t *testing.T) {
		e := newInstanceEnv(t, instance("    version: \"2.6.1\"\n    registry: registry.example.com/fluxcd\n", automated), "v2.6.1")
		e.reconcile()
		if got := e.reasons("FluxInstance/flux"); len(got) != 1 || got[0] != flux.ReasonUnsupportedRegistry {
			t.Fatalf("reasons = %v", got)
		}
		if len(e.policies()) != 0 || e.remote.Commits() != 1 {
			t.Errorf("policies = %v, commits = %d", e.policies(), e.remote.Commits())
		}
	})
	t.Run("a policy that is not semver", func(t *testing.T) {
		e := newInstanceEnv(t, instance(pinned261, automated, P+`policy: "alphabetical:asc"`), "v2.6.1")
		e.reconcile()
		if got := e.reasons("FluxInstance/flux"); len(got) != 1 || got[0] != ReasonInvalidAnnotations {
			t.Fatalf("reasons = %v", got)
		}
		if len(e.policies()) != 0 || e.remote.Commits() != 1 {
			t.Errorf("policies = %v, commits = %d", e.policies(), e.remote.Commits())
		}
	})
}

// Spec: CTL-16 — a change of the Kustomization that applies a chart or a
// FluxInstance reaches its namespace, and so does a change of a HelmRelease
// that uses the chart.
func TestVersionTriggers(t *testing.T) {
	ctx := context.Background()
	e := newChartEnv(t, chart(`tag: "6.5.0"`), fluxtest.Instance(t, strings.Replace(instance(pinned261), "namespace: default", "namespace: flux-system", 1), "v2.6.1"))
	e.r.Instances = true

	var ks kustomizev1.Kustomization
	if err := e.c.Get(ctx, fluxtest.KustomizationKey, &ks); err != nil {
		t.Fatal(err)
	}
	reqs := e.r.forKustomization(ctx, &ks)
	names := map[string]bool{}
	for _, r := range reqs {
		names[r.Name] = true
	}
	if len(reqs) != 2 || !names["default"] || !names["flux-system"] {
		t.Fatalf("the Kustomization's change enqueues %v", reqs)
	}

	var hr helmv2.HelmRelease
	if err := e.c.Get(ctx, types.NamespacedName{Namespace: "default", Name: "podinfo"}, &hr); err != nil {
		t.Fatal(err)
	}
	hr.Namespace = "releases"
	hr.Spec.ChartRef.Namespace = "default"
	if reqs := e.r.forHelmRelease(ctx, &hr); len(reqs) != 1 || reqs[0].Name != "default" {
		t.Fatalf("a HelmRelease's change enqueues %v", reqs)
	}
}
