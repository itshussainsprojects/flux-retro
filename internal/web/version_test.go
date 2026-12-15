package web

import (
	"net/http"
	"strings"
	"testing"

	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

const (
	podinfoChartFile = "apps/podinfo-chart.yaml"
	operatorFile     = "apps/flux-operator.yaml"
	instanceFile     = "apps/flux.yaml"
)

func annotated(ann []string) string {
	if len(ann) == 0 {
		return ""
	}
	a := "  annotations:\n"
	for _, line := range ann {
		a += "    " + line + "\n"
	}
	return a
}

// ociChart is an OCIRepository holding a chart. ref is the body of spec.ref.
func ociChart(namespace, name, url, ref string, ann ...string) string {
	return `apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: ` + name + `
  namespace: ` + namespace + `
` + annotated(ann) + `spec:
  interval: 10m
  url: ` + url + `
  ref:
    ` + ref + `
`
}

func podinfoChart(ref string, ann ...string) string {
	return ociChart("default", "podinfo", "oci://ghcr.io/stefanprodan/charts/podinfo", ref, ann...)
}

func chartUser(namespace, name, chart string) string {
	return `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: ` + name + `
  namespace: ` + namespace + `
spec:
  chartRef:
    kind: OCIRepository
    name: ` + chart + `
`
}

// newChartEnv adds to the usual cluster an OCIRepository default/podinfo, in
// Git and applied, from which a HelmRelease installs the podinfo chart.
func newChartEnv(t *testing.T, chart string) *env {
	t.Helper()
	e := newEnv(t)
	e.remote.Push("add a chart", map[string]string{podinfoChartFile: chart})
	for _, o := range []client.Object{fluxtest.Chart(t, chart), fluxtest.HelmRelease(t, chartUser("default", "podinfo-release", "podinfo"))} {
		if err := e.c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())
	return e
}

// row finds a listed workload by kind as well as name.
func (e *env) row(user, kind, namespace, name string) (Workload, bool) {
	e.t.Helper()
	r := e.do("GET", "/api/v1/workloads", user, nil)
	if r.status != http.StatusOK {
		e.t.Fatalf("list = %d: %s", r.status, r.body)
	}
	var out struct{ Workloads []Workload }
	decodeInto(e.t, r, &out)
	for _, w := range out.Workloads {
		if w.Kind == kind && w.Namespace == namespace && w.Name == name {
			return w, true
		}
	}
	return Workload{}, false
}

func ofKind(path, kind string) string { return path + "?kind=" + kind }

// Spec: WEB-17 DSC-10 AUTHZ-6 — a chart is a row with one version line,
// changed like any other row by whoever may patch its OCIRepository.
func TestChartRow(t *testing.T) {
	e := newChartEnv(t, podinfoChart(`tag: "6.5.0"`))
	for _, o := range []client.Object{
		policy("podinfo.chart", "podinfo-chart", "6.7.1", ready(metav1.ConditionTrue, "Succeeded", "")),
		repository("podinfo-chart", []string{"6.7.1", "6.6.0"}, ready(metav1.ConditionTrue, "Succeeded", "")),
		// A Deployment of the same name is another row.
		fluxtest.Deployment(t, manifest("podinfo", "default", "ghcr.io/stefanprodan/podinfo:6.5.0")),
	} {
		if err := e.c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	const kind = flux.KindChart

	t.Run("WEB-17 DSC-10 the row names its kind, its one line and who uses it", func(t *testing.T) {
		w, ok := e.row("jane", kind, "default", "podinfo")
		if !ok {
			t.Fatal("not listed")
		}
		if !w.Source.Writable || w.Source.Kustomization != "flux-system/apps" || !w.InSync || !w.CanWrite || w.Follows != "" {
			t.Fatalf("workload = %+v", w)
		}
		if len(w.UsedBy) != 1 || w.UsedBy[0] != "default/podinfo-release" {
			t.Errorf("usedBy = %v", w.UsedBy)
		}
		if len(w.Containers) != 1 {
			t.Fatalf("containers = %+v", w.Containers)
		}
		c := w.Containers[0]
		if c.Name != "chart" || c.Image != "ghcr.io/stefanprodan/charts/podinfo" || c.Tag != "6.5.0" || c.Latest != "6.7.1" || c.Status != StatusUpdateAvailable {
			t.Fatalf("line = %+v", c)
		}
		d, ok := e.row("jane", "Deployment", "default", "podinfo")
		if !ok || d.Containers[0].Name != "app" || d.Containers[0].Status != StatusUntracked {
			t.Fatalf("the Deployment of the same name = %+v", d)
		}
	})

	t.Run("AUTHZ-6 patching Deployments is not enough", func(t *testing.T) {
		if w, _ := e.row("dana", kind, "default", "podinfo"); w.CanWrite {
			t.Fatal("dana may write")
		}
		n := e.remote.Commits()
		r := e.do("PUT", ofKind(auto("podinfo"), kind), "dana", map[string]any{"automated": true})
		if r.status != http.StatusForbidden || !strings.Contains(string(r.body), "OCIRepository default/podinfo") {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if e.remote.Commits() != n {
			t.Fatal("a commit was made")
		}
	})

	t.Run("WEB-17 a kind that is not a workload's is refused", func(t *testing.T) {
		r := e.do("PUT", ofKind(auto("podinfo"), "Secret"), "jane", map[string]any{"automated": true})
		if r.status != http.StatusBadRequest {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		r = e.do("PUT", ofKind(auto("behind"), kind), "jane", map[string]any{"automated": true})
		if r.status != http.StatusNotFound {
			t.Fatalf("a Deployment's name as a chart: status = %d: %s", r.status, r.body)
		}
	})

	t.Run("WEB-17 WEB-6 a chosen version is written on the tag", func(t *testing.T) {
		r := e.do("POST", ofKind(image("podinfo"), kind), "jane", map[string]any{"container": "chart", "tag": "6.6.0"})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(podinfoChartFile), podinfoChart(`tag: "6.6.0"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		msg := e.remote.Head().Message
		if !strings.Contains(msg, "update chart default/podinfo chart to 6.6.0") || !strings.Contains(msg, "Tag: OCIRepository default/podinfo chart 6.5.0 -> 6.6.0") {
			t.Errorf("message = %q", msg)
		}
		if w, _ := e.row("jane", kind, "default", "podinfo"); w.Pending == nil || w.Pending.Action != "update" {
			t.Errorf("pending = %+v", w.Pending)
		}
		if d, _ := e.row("jane", "Deployment", "default", "podinfo"); d.Pending != nil {
			t.Errorf("the Deployment of the same name is pending: %+v", d.Pending)
		}
		fluxtest.SyncChart(t, e.c, e.remote.SHA(), e.remote.File(podinfoChartFile))
		if w, _ := e.row("jane", kind, "default", "podinfo"); w.Pending != nil || w.Containers[0].Tag != "6.6.0" {
			t.Errorf("after sync = %+v", w)
		}
	})

	t.Run("WEB-17 WEB-4 automating annotates the OCIRepository and marks the tag", func(t *testing.T) {
		policyExpr := "semver:^6.0.0"
		r := e.do("PUT", ofKind(auto("podinfo"), kind), "jane", map[string]any{"automated": true, "policy": policyExpr})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		want := podinfoChart(`tag: "6.6.0" # {"$imagepolicy": "default:podinfo.chart:tag"}`, P+`automated: "true"`, P+`policy: "semver:^6.0.0"`)
		if got := e.remote.File(podinfoChartFile); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		msg := e.remote.Head().Message
		if !strings.Contains(msg, "automate chart default/podinfo") || !strings.Contains(msg, "Workload: OCIRepository default/podinfo") {
			t.Errorf("message = %q", msg)
		}
		fluxtest.SyncChart(t, e.c, e.remote.SHA(), e.remote.File(podinfoChartFile))
		w, _ := e.row("jane", kind, "default", "podinfo")
		if !w.Automated || w.Containers[0].Status != StatusAutomated || w.Containers[0].Policy != policyExpr {
			t.Fatalf("workload = %+v", w)
		}
		r = e.do("POST", ofKind(image("podinfo"), kind), "jane", map[string]any{"container": "chart", "tag": "6.7.1"})
		if r.status != http.StatusConflict || r.errorCode(t) != "Automated" {
			t.Fatalf("a version by hand while automated: status = %d: %s", r.status, r.body)
		}
	})

	t.Run("WEB-17 WEB-14 history names the chart", func(t *testing.T) {
		r := e.do("GET", "/api/v1/history", "jane", nil)
		var h struct{ Entries []HistoryEntry }
		decodeInto(t, r, &h)
		if len(h.Entries) < 2 {
			t.Fatalf("entries = %+v", h.Entries)
		}
		want := WorkloadRef{Kind: kind, Namespace: "default", Name: "podinfo"}
		if got := h.Entries[0]; got.Action != "automate" || len(got.Workloads) != 1 || got.Workloads[0] != want {
			t.Fatalf("entry = %+v", got)
		}
		got := h.Entries[1]
		if got.Action != "update" || len(got.Changes) != 1 || got.Changes[0].Kind != kind || got.Changes[0].Container != "chart" || got.Changes[0].New != "6.6.0" {
			t.Fatalf("entry = %+v", got)
		}
	})

	t.Run("WEB-17 WEB-13 a release names the kind of each update", func(t *testing.T) {
		r := e.do("DELETE", ofKind(auto("podinfo"), kind), "jane", nil)
		if r.status != http.StatusAccepted {
			t.Fatalf("untrack: status = %d: %s", r.status, r.body)
		}
		fluxtest.SyncChart(t, e.c, e.remote.SHA(), e.remote.File(podinfoChartFile))
		r = e.do("POST", "/api/v1/releases", "jane", map[string]any{"updates": []map[string]string{
			{"kind": kind, "namespace": "default", "name": "podinfo", "container": "chart", "tag": "6.7.1"},
			{"namespace": "default", "name": "behind", "container": "app", "tag": "6.7.1"},
		}})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(podinfoChartFile), podinfoChart(`tag: "6.7.1"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		if got := e.remote.File("apps/behind.yaml"); !strings.Contains(got, "podinfo:6.7.1") {
			t.Fatalf("remote file:\n%s", got)
		}
	})
}

// Spec: DSC-21 WEB-2 — a chart that cannot fetch its tag carries the
// failure and source-controller's message; one still fetching does not.
func TestFailedChartRow(t *testing.T) {
	chart := podinfoChart(`tag: "9.9.9"`)
	e := newChartEnv(t, chart)
	set := func(c metav1.Condition) {
		o := fluxtest.Chart(t, chart)
		if err := e.c.Get(t.Context(), client.ObjectKeyFromObject(o), o); err != nil {
			t.Fatal(err)
		}
		c.Type, c.ObservedGeneration = "Ready", o.Generation
		o.Status.Conditions = []metav1.Condition{c}
		if err := e.c.Update(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}

	set(metav1.Condition{Status: metav1.ConditionUnknown, Reason: "Progressing", Message: "reconciliation in progress"})
	if w, ok := e.row("jane", flux.KindChart, "default", "podinfo"); !ok || w.InSync || w.Source.Failed != "" {
		t.Fatalf("workload = %+v", w)
	}
	set(metav1.Condition{Status: metav1.ConditionFalse, Reason: "OCIArtifactPullFailed", Message: "MANIFEST_UNKNOWN: 9.9.9"})
	if w, ok := e.row("jane", flux.KindChart, "default", "podinfo"); !ok || w.InSync || w.Source.Failed != "MANIFEST_UNKNOWN: 9.9.9" || w.Source.ReleaseFailed != "" {
		t.Fatalf("workload = %+v", w)
	}
}

// Spec: DSC-11 WEB-17 — a chart that follows a range is shown as what Flux
// already automates; nothing about it is written.
func TestChartWithoutPinRow(t *testing.T) {
	t.Run("a range", func(t *testing.T) {
		chart := podinfoChart(`semver: "6.x"`)
		e := newChartEnv(t, chart)
		o := fluxtest.Chart(t, chart)
		if err := e.c.Get(t.Context(), client.ObjectKeyFromObject(o), o); err != nil {
			t.Fatal(err)
		}
		o.Status.Artifact = fluxtest.Chart(t, podinfoChart(`tag: "6.7.1"`)).Status.Artifact
		if err := e.c.Update(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		w, ok := e.row("jane", flux.KindChart, "default", "podinfo")
		if !ok || w.Follows != "6.x" || !w.Source.Writable || w.Containers[0].Tag != "6.7.1" {
			t.Fatalf("workload = %+v", w)
		}
		n := e.remote.Commits()
		for _, r := range []response{
			e.do("PUT", ofKind(auto("podinfo"), flux.KindChart), "jane", map[string]any{"automated": true}),
			e.do("POST", ofKind(image("podinfo"), flux.KindChart), "jane", map[string]any{"container": "chart", "tag": "6.7.1"}),
		} {
			if r.status != http.StatusConflict || r.errorCode(t) != flux.ReasonFollowsRange {
				t.Fatalf("status = %d: %s", r.status, r.body)
			}
		}
		if e.remote.Commits() != n {
			t.Fatal("a commit was made")
		}
	})
	t.Run("a digest", func(t *testing.T) {
		e := newChartEnv(t, podinfoChart(`digest: sha256:0123`))
		w, ok := e.row("jane", flux.KindChart, "default", "podinfo")
		if !ok || w.Source.Writable || w.Source.Reason != flux.ReasonDigestPinned {
			t.Fatalf("workload = %+v", w)
		}
		r := e.do("PUT", ofKind(auto("podinfo"), flux.KindChart), "jane", map[string]any{"automated": true})
		if r.status != http.StatusConflict || r.errorCode(t) != flux.ReasonDigestPinned {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})
}

func fluxInstance(version string, ann ...string) string {
	return `apiVersion: fluxcd.controlplane.io/v1
kind: FluxInstance
metadata:
  name: flux
  namespace: flux-system
` + annotated(ann) + `spec:
  distribution:
    version: ` + version + `
    registry: ghcr.io/fluxcd
`
}

func operatorChart(ann ...string) string {
	return ociChart("flux-system", "flux-operator", "oci://ghcr.io/controlplaneio-fluxcd/charts/flux-operator", `tag: "0.20.0"`, ann...)
}

// newFluxEnv adds to the usual cluster a FluxInstance flux-system/flux at
// 2.6.1, the operator that serves it, installed by a HelmRelease from a
// chart in an OCIRepository, and one of the controllers it installed. All of
// it is in Git and applied.
func newFluxEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	release := chartUser("flux-system", "flux-operator", "flux-operator")
	e.remote.Push("add Flux", map[string]string{
		instanceFile: fluxInstance(`"2.6.1"`),
		operatorFile: operatorChart() + "---\n" + release,
	})
	hr := fluxtest.HelmRelease(t, release)
	operator := fluxtest.Rendered(t, hr, manifest("flux-operator", "flux-system", "ghcr.io/controlplaneio-fluxcd/flux-operator:v0.20.0"))
	operator.Labels["app.kubernetes.io/name"] = "flux-operator"
	controller := fluxtest.Deployment(t, manifest("source-controller", "flux-system", "ghcr.io/fluxcd/source-controller:v1.6.1"))
	controller.Labels = map[string]string{flux.InstanceNameLabel: "flux", flux.InstanceNamespaceLabel: "flux-system"}
	for _, o := range []client.Object{
		fluxtest.Instance(t, fluxInstance(`"2.6.1"`), "v2.6.1"), fluxtest.Chart(t, operatorChart()), hr, operator, controller,
	} {
		if err := e.c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())
	return e
}

// fluxPolicies gives the FluxInstance the policies the controller makes for
// it: its own, capped, and the one that looks past the cap.
func (e *env) fluxPolicies(cap, latest, newest string) {
	e.t.Helper()
	own := policy("flux.flux", "flux-manifests", latest, ready(metav1.ConditionTrue, "Succeeded", ""))
	own.Spec.Policy.SemVer = &imagev1.SemVerPolicy{Range: "<=" + cap}
	own.Annotations = map[string]string{annotations.DefaultPrefix + "/cap": cap}
	past := policy("flux.flux.newest", "flux-manifests", newest, ready(metav1.ConditionTrue, "Succeeded", ""))
	past.Spec.Policy.SemVer = &imagev1.SemVerPolicy{Range: "*"}
	repo := repository("flux-manifests", []string{newest, latest}, ready(metav1.ConditionTrue, "Succeeded", ""))
	for _, o := range []client.Object{own, past, repo} {
		o.SetNamespace("flux-system")
		if err := e.c.Create(e.t.Context(), o); err != nil {
			e.t.Fatal(err)
		}
	}
}

const (
	fluxAuto  = "/api/v1/workloads/flux-system/flux/automation?kind=FluxInstance"
	fluxImage = "/api/v1/workloads/flux-system/flux/image?kind=FluxInstance"
)

// Spec: WEB-18 DSC-12 DSC-14 FLX-19 — the Flux row: one version, what its
// operator installs, and how the two got into the cluster.
func TestFluxRow(t *testing.T) {
	e := newFluxEnv(t)
	e.fluxPolicies("2.6.1", "v2.6.1", "v2.7.0")

	t.Run("DSC-12 WEB-18 one row for Flux; its controllers are not rows", func(t *testing.T) {
		w, ok := e.row("jane", flux.KindInstance, "flux-system", "flux")
		if !ok {
			t.Fatal("not listed")
		}
		if _, listed := e.row("jane", "Deployment", "flux-system", "source-controller"); listed {
			t.Error("a controller the operator installed is a row")
		}
		if _, listed := e.row("jane", "Deployment", "flux-system", "flux-operator"); !listed {
			t.Error("the operator's own Deployment is not a row")
		}
		f := w.Flux
		if f == nil || f.Running != "v2.6.1" || len(f.Components) != 1 || f.Components[0] != "source-controller" || !f.InGit || f.Path != "./apps" {
			t.Fatalf("flux = %+v", f)
		}
		r := e.do("PUT", auto("source-controller")+"", "jane", map[string]any{"automated": true})
		if r.status != http.StatusNotFound {
			t.Fatalf("a controller can be changed: status = %d: %s", r.status, r.body)
		}
		// The same holds for a pod workload of another kind the operator installed.
		helper := fluxtest.Object(t, strings.Replace(podManifest(flux.KindDaemonSet, "helper", "ghcr.io/fluxcd/helper:v1.0.0"), "namespace: default", "namespace: flux-system", 1))
		helper.SetLabels(map[string]string{flux.InstanceNameLabel: "flux", flux.InstanceNamespaceLabel: "flux-system"})
		if err := e.c.Create(t.Context(), helper); err != nil {
			t.Fatal(err)
		}
		if _, listed := e.row("jane", flux.KindDaemonSet, "flux-system", "helper"); listed {
			t.Error("a DaemonSet the operator installed is a row")
		}
		r = e.do("PUT", ofKind("/api/v1/workloads/flux-system/helper/automation", flux.KindDaemonSet), "jane", map[string]any{"automated": true})
		if r.status != http.StatusNotFound {
			t.Fatalf("it can be changed: status = %d: %s", r.status, r.body)
		}
	})

	t.Run("WEB-18 a version is spelled the way Git spells it", func(t *testing.T) {
		w, _ := e.row("jane", flux.KindInstance, "flux-system", "flux")
		c := w.Containers[0]
		if c.Name != "flux" || c.Image != "ghcr.io/fluxcd/flux-manifests" || c.Tag != "2.6.1" || c.Latest != "2.6.1" || c.Status != StatusUpToDate || c.Newest != "2.7.0" {
			t.Fatalf("line = %+v", c)
		}
	})

	t.Run("DSC-14 WEB-18 both in Git with the operator's chart pinned: a pair", func(t *testing.T) {
		w, _ := e.row("jane", flux.KindInstance, "flux-system", "flux")
		f := w.Flux
		if f.Install != InstallPaired || f.Suggest != "" || f.Cap != "2.6.1" {
			t.Fatalf("flux = %+v", f)
		}
		op := f.Operator
		want := WorkloadRef{Kind: flux.KindChart, Namespace: "flux-system", Name: "flux-operator"}
		if op == nil || op.Version != "0.20.0" || op.HelmRelease != "flux-system/flux-operator" || !op.InGit || op.Chart == nil || *op.Chart != want {
			t.Fatalf("operator = %+v", op)
		}
		if _, listed := e.row("jane", flux.KindChart, "flux-system", "flux-operator"); !listed {
			t.Error("the operator's chart is not a row")
		}
	})

	t.Run("FLX-19 WEB-18 a Flux the operator does not install is refused", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("POST", fluxImage, "jane", map[string]any{"container": "flux", "tag": "2.7.0"})
		if r.status != http.StatusConflict || r.errorCode(t) != "OperatorTooOld" || !strings.Contains(string(r.body), "up to 2.6.1") {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if e.remote.Commits() != n {
			t.Fatal("a commit was made")
		}
		// An older one is the operator's to install.
		r = e.do("POST", fluxImage+"&dryRun=true", "jane", map[string]any{"container": "flux", "tag": "2.6.0"})
		if r.status != http.StatusOK {
			t.Fatalf("going back: status = %d: %s", r.status, r.body)
		}
		// Once the operator says it installs it, it is allowed.
		ev := &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Namespace: "flux-system", Name: "flux.outdated"},
			InvolvedObject: corev1.ObjectReference{Kind: "FluxInstance", Name: "flux"},
			Reason:         flux.OutdatedReason, Message: "Flux v2.6.1 is outdated, the latest stable version is v2.7.0",
		}
		if err := e.c.Create(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
		r = e.do("POST", fluxImage+"&dryRun=true", "jane", map[string]any{"container": "flux", "tag": "v2.7.0"})
		if r.status != http.StatusOK {
			t.Fatalf("after the operator's word: status = %d: %s", r.status, r.body)
		}
		if err := e.c.Delete(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("WEB-18 WEB-16 automating Flux automates its operator's chart in the same commit", func(t *testing.T) {
		r := e.do("PUT", fluxAuto+"&dryRun=true", "jane", map[string]any{"automated": true})
		if r.status != http.StatusOK {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		var got struct{ Plans []Plan }
		decodeInto(t, r, &got)
		if len(got.Plans) != 1 {
			t.Fatalf("plans = %+v", got.Plans)
		}
		plan := got.Plans[0]
		if len(plan.Workloads) != 2 || plan.Workloads[0] != "Flux flux-system/flux" || plan.Workloads[1] != "chart flux-system/flux-operator" ||
			plan.Subject != "flux-retro: automate Flux flux-system/flux and its operator" || len(plan.Files) != 2 || len(plan.Notes) != 0 {
			t.Fatalf("plan = %+v", plan)
		}
		// The roll-out is what the capped policy selects, as Flux will write it.
		if len(plan.Rollout) != 2 || plan.Rollout[0].Workload != "Flux flux-system/flux" || plan.Rollout[0].From != "2.6.1" || plan.Rollout[0].To != "v2.6.1" ||
			plan.Rollout[1].Workload != "chart flux-system/flux-operator" || plan.Rollout[1].Container != "chart" {
			t.Fatalf("rollout = %+v", plan.Rollout)
		}

		n := e.remote.Commits()
		r = e.do("PUT", fluxAuto, "jane", map[string]any{"automated": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if e.remote.Commits() != n+1 {
			t.Fatalf("commits = %d, want one more than %d", e.remote.Commits(), n)
		}
		if got, want := e.remote.File(instanceFile), fluxInstance(`"2.6.1" # {"$imagepolicy": "flux-system:flux.flux:tag"}`, P+`automated: "true"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		if got := e.remote.File(operatorFile); !strings.Contains(got, `tag: "0.20.0" # {"$imagepolicy": "flux-system:flux-operator.chart:tag"}`) ||
			!strings.Contains(got, P+`automated: "true"`) {
			t.Fatalf("remote file:\n%s", got)
		}
		msg := e.remote.Head().Message
		if !strings.Contains(msg, "Workload: FluxInstance flux-system/flux") || !strings.Contains(msg, "Workload: OCIRepository flux-system/flux-operator") {
			t.Errorf("message = %q", msg)
		}
	})
}

// Spec: WEB-18 DSC-14 — what is not in Git cannot be automated there: the
// row says which half is missing and shows what would bring it in, and a
// change that leaves the operator behind says so.
func TestFluxInstallCases(t *testing.T) {
	unlabel := func(t *testing.T, e *env, o client.Object) {
		t.Helper()
		if err := e.c.Get(t.Context(), client.ObjectKeyFromObject(o), o); err != nil {
			t.Fatal(err)
		}
		labels := o.GetLabels()
		delete(labels, flux.KustomizeNameLabel)
		delete(labels, flux.KustomizeNamespaceLabel)
		o.SetLabels(labels)
		if err := e.c.Update(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	instance := func() *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(flux.InstanceGVK)
		u.SetNamespace("flux-system")
		u.SetName("flux")
		return u
	}
	release := func(t *testing.T) client.Object {
		return fluxtest.HelmRelease(t, chartUser("flux-system", "flux-operator", "flux-operator"))
	}
	info := func(t *testing.T, e *env) *FluxInfo {
		t.Helper()
		w, ok := e.row("jane", flux.KindInstance, "flux-system", "flux")
		if !ok || w.Flux == nil {
			t.Fatalf("workload = %+v", w)
		}
		return w.Flux
	}

	t.Run("the operator was installed by hand", func(t *testing.T) {
		e := newFluxEnv(t)
		unlabel(t, e, release(t))
		unlabel(t, e, fluxtest.Chart(t, operatorChart()))
		f := info(t, e)
		if f.Install != InstallOperatorNotInGit || !strings.Contains(f.Suggest, "kind: HelmRelease") || !strings.Contains(f.Suggest, `tag: "0.20.0"`) ||
			strings.Contains(f.Suggest, "kind: FluxInstance") {
			t.Fatalf("flux = %+v", f)
		}
		// Automating Flux still works, alone, and the plan says what that means.
		r := e.do("PUT", fluxAuto+"&dryRun=true", "jane", map[string]any{"automated": true})
		var got struct{ Plans []Plan }
		decodeInto(t, r, &got)
		if r.status != http.StatusOK || len(got.Plans) != 1 || len(got.Plans[0].Workloads) != 1 || len(got.Plans[0].Notes) != 1 ||
			!strings.Contains(got.Plans[0].Notes[0], "only as far as the operator that runs installs") {
			t.Fatalf("status = %d, plans = %+v", r.status, got.Plans)
		}
	})
	t.Run("the FluxInstance was applied by hand", func(t *testing.T) {
		e := newFluxEnv(t)
		unlabel(t, e, instance())
		f := info(t, e)
		if f.Install != InstallInstanceNotInGit || f.InGit || !strings.Contains(f.Suggest, "kind: FluxInstance") ||
			!strings.Contains(f.Suggest, "version: 2.6.1") || strings.Contains(f.Suggest, "status") || strings.Contains(f.Suggest, "kind: HelmRelease") {
			t.Fatalf("flux = %+v", f)
		}
		r := e.do("PUT", fluxAuto, "jane", map[string]any{"automated": true})
		if r.status != http.StatusConflict || r.errorCode(t) != flux.ReasonUnmanaged {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})
	t.Run("neither is in Git", func(t *testing.T) {
		e := newFluxEnv(t)
		unlabel(t, e, instance())
		unlabel(t, e, release(t))
		unlabel(t, e, fluxtest.Chart(t, operatorChart()))
		f := info(t, e)
		if f.Install != InstallNeitherInGit || !strings.Contains(f.Suggest, "kind: FluxInstance") || !strings.Contains(f.Suggest, "kind: HelmRelease") ||
			!strings.Contains(f.Suggest, "kind: OCIRepository") {
			t.Fatalf("flux = %+v", f)
		}
	})
	t.Run("no operator is found", func(t *testing.T) {
		e := newFluxEnv(t)
		d := fluxtest.Deployment(t, manifest("flux-operator", "flux-system", "x:1"))
		if err := e.c.Delete(t.Context(), d); err != nil {
			t.Fatal(err)
		}
		if f := info(t, e); f.Install != InstallOperatorNotFound || f.Operator != nil || f.Suggest != "" {
			t.Fatalf("flux = %+v", f)
		}
	})
	t.Run("the operator's chart is already automated: nothing to add", func(t *testing.T) {
		e := newFluxEnv(t)
		e.remote.Push("automate the operator", map[string]string{
			operatorFile: operatorChart(P+`automated: "true"`) + "---\n" + chartUser("flux-system", "flux-operator", "flux-operator"),
		})
		fluxtest.SyncChart(t, e.c, e.remote.SHA(), operatorChart(P+`automated: "true"`))
		r := e.do("PUT", fluxAuto+"&dryRun=true", "jane", map[string]any{"automated": true})
		var got struct{ Plans []Plan }
		decodeInto(t, r, &got)
		if r.status != http.StatusOK || len(got.Plans) != 1 || len(got.Plans[0].Workloads) != 1 || len(got.Plans[0].Notes) != 0 {
			t.Fatalf("status = %d, plans = %+v", r.status, got.Plans)
		}
	})
}
