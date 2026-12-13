package flux_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

func ociRepository(ref string) string {
	return `apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: podinfo
  namespace: apps
spec:
  url: oci://ghcr.io/stefanprodan/charts/podinfo
  secretRef:
    name: regcred
  ref:
    ` + ref + "\n"
}

// Spec: DSC-10 DSC-11 FLX-18 — what a chart's OCIRepository says about its
// one version line.
func TestForChart(t *testing.T) {
	t.Run("DSC-10 FLX-18 a tag is a pin", func(t *testing.T) {
		w := flux.ForChart(fluxtest.Chart(t, ociRepository(`tag: "6.5.0"`)))
		if !w.Pinned() || w.Images[flux.LineChart] != "ghcr.io/stefanprodan/charts/podinfo:6.5.0" {
			t.Fatalf("%+v", w)
		}
		if got := w.Lines(); len(got) != 1 || got[0] != flux.LineChart {
			t.Errorf("lines = %v", got)
		}
		if w.ID() != "OCIRepository/podinfo" || w.PolicyName(flux.LineChart) != "podinfo.chart" || w.NewestPolicyName(flux.LineChart) != "podinfo.chart.newest" {
			t.Errorf("id %q, policy %q, newest %q", w.ID(), w.PolicyName(flux.LineChart), w.NewestPolicyName(flux.LineChart))
		}
		if auth := w.RegistryAuth(); auth.SecretName != "regcred" {
			t.Errorf("auth = %+v", auth)
		}
	})
	t.Run("FLX-18 a policy name never collides with a Deployment's", func(t *testing.T) {
		// A Deployment "podinfo" with a container "chart" has the policy
		// "podinfo-chart"; no container name holds a dot.
		if flux.ImagePolicyName("podinfo", "chart") == flux.ForChart(fluxtest.Chart(t, ociRepository(`tag: "6.5.0"`))).PolicyName(flux.LineChart) {
			t.Fatal("names collide")
		}
	})
	t.Run("DSC-11 a range is followed by Flux itself", func(t *testing.T) {
		o := fluxtest.Chart(t, ociRepository(`semver: ">=6.0.0"`))
		o.Status.Artifact = fluxtest.Chart(t, ociRepository(`tag: "6.7.1"`)).Status.Artifact
		w := flux.ForChart(o)
		if w.Pinned() || w.Follows != ">=6.0.0" || w.Reason != "" {
			t.Fatalf("%+v", w)
		}
		if w.Images[flux.LineChart] != "ghcr.io/stefanprodan/charts/podinfo:6.7.1" {
			t.Errorf("running = %q", w.Images[flux.LineChart])
		}
	})
	t.Run("DSC-11 a range wins over a tag, a digest over both", func(t *testing.T) {
		o := fluxtest.Chart(t, ociRepository("tag: \"6.5.0\"\n    semver: \"6.x\""))
		if w := flux.ForChart(o); w.Follows != "6.x" {
			t.Fatalf("%+v", w)
		}
		o.Spec.Reference.Digest = "sha256:0123"
		if w := flux.ForChart(o); w.Reason != flux.ReasonDigestPinned || w.Follows != "" {
			t.Fatalf("%+v", w)
		}
	})
	t.Run("DSC-11 no tag at all", func(t *testing.T) {
		o := fluxtest.Chart(t, ociRepository(`tag: "6.5.0"`))
		o.Spec.Reference = nil
		if w := flux.ForChart(o); w.Reason != flux.ReasonVersionUnset {
			t.Fatalf("%+v", w)
		}
	})
}

// Spec: DSC-10 — an OCIRepository is a chart when a HelmRelease takes its
// chart from it, in its own namespace or another, or its layer selector
// says so.
func TestIsChart(t *testing.T) {
	var same, cross, other helmv2.HelmRelease
	for hr, body := range map[*helmv2.HelmRelease]string{
		&same:  "metadata: {name: a, namespace: apps}\nspec: {chartRef: {kind: OCIRepository, name: podinfo}}",
		&cross: "metadata: {name: b, namespace: team}\nspec: {chartRef: {kind: OCIRepository, name: podinfo, namespace: apps}}",
		&other: "metadata: {name: c, namespace: apps}\nspec: {chartRef: {kind: HelmChart, name: podinfo}}",
	} {
		if err := yaml.Unmarshal([]byte(body), hr); err != nil {
			t.Fatal(err)
		}
	}
	users := flux.ChartUsers([]helmv2.HelmRelease{cross, other, same})
	key := types.NamespacedName{Namespace: "apps", Name: "podinfo"}
	if got := users[key]; len(got) != 2 || got[0].String() != "apps/a" || got[1].String() != "team/b" {
		t.Fatalf("users = %v", users)
	}
	o := fluxtest.Chart(t, ociRepository(`tag: "6.5.0"`))
	if !flux.IsChart(o, users) {
		t.Error("a chart in use is not seen as one")
	}
	if flux.IsChart(o, nil) {
		t.Error("an OCIRepository nobody uses as a chart is seen as one")
	}
	o.Spec.LayerSelector = &sourcev1.OCILayerSelector{MediaType: "application/vnd.cncf.helm.chart.content.v1.tar+gzip"}
	if !flux.IsChart(o, nil) {
		t.Error("the layer selector is not read")
	}
}

func fluxInstance(distribution string) string {
	return "apiVersion: fluxcd.controlplane.io/v1\nkind: FluxInstance\nmetadata:\n  name: flux\n  namespace: flux-system\nspec:\n  distribution:\n" + distribution
}

// Spec: DSC-12 — what a FluxInstance says about its one version line.
func TestForInstance(t *testing.T) {
	cases := []struct {
		name, distribution string
		pinned             bool
		follows, reason    string
		image              string
	}{
		{"an exact version", "    version: \"2.6.1\"\n    registry: ghcr.io/fluxcd\n", true, "", "", "ghcr.io/fluxcd/flux-manifests:2.6.1"},
		{"with a v", "    version: v2.6.1\n    registry: ghcr.io/fluxcd/\n", true, "", "", "ghcr.io/fluxcd/flux-manifests:v2.6.1"},
		{"a range", "    version: \"2.x\"\n    registry: ghcr.io/fluxcd\n", false, "2.x", "", "ghcr.io/fluxcd/flux-manifests:v2.6.0"},
		{"a partial version is a range", "    version: \"2.6\"\n    registry: ghcr.io/fluxcd\n", false, "2.6", "", "ghcr.io/fluxcd/flux-manifests:v2.6.0"},
		{"another registry", "    version: \"2.6.1\"\n    registry: registry.example.com/flux\n", false, "", flux.ReasonUnsupportedRegistry, "registry.example.com/flux/flux-manifests:v2.6.0"},
		{"no version", "    registry: ghcr.io/fluxcd\n", false, "", flux.ReasonVersionUnset, "ghcr.io/fluxcd/flux-manifests:v2.6.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := fluxtest.Instance(t, fluxInstance(tc.distribution), "v2.6.0")
			w := flux.ForInstance(u)
			if w.Pinned() != tc.pinned || w.Follows != tc.follows || w.Reason != tc.reason || w.Images[flux.LineFlux] != tc.image {
				t.Fatalf("pinned %v follows %q reason %q image %q", w.Pinned(), w.Follows, w.Reason, w.Images[flux.LineFlux])
			}
			if w.ID() != "FluxInstance/flux" || w.PolicyName(flux.LineFlux) != "flux.flux" {
				t.Errorf("id %q policy %q", w.ID(), w.PolicyName(flux.LineFlux))
			}
			if flux.InstanceRunning(u) != "v2.6.0" {
				t.Errorf("running = %q", flux.InstanceRunning(u))
			}
		})
	}
	t.Run("the controllers name their FluxInstance", func(t *testing.T) {
		got := flux.PartOfInstance(map[string]string{flux.InstanceNameLabel: "flux", flux.InstanceNamespaceLabel: "flux-system"})
		if got.String() != "flux-system/flux" {
			t.Fatalf("got %v", got)
		}
		if flux.PartOfInstance(map[string]string{"app": "x"}).Name != "" {
			t.Fatal("a Deployment with no such labels is part of an instance")
		}
	})
}

// Spec: FLX-19 — the newest Flux an operator is known to install, and a
// range narrowed to it.
func TestInstanceCap(t *testing.T) {
	ctx := context.Background()
	u := fluxtest.Instance(t, fluxInstance("    version: \"2.6.1\"\n    registry: ghcr.io/fluxcd\n"), "v2.6.0")
	event := func(name, kind, object, reason, message string) *corev1.Event {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Namespace: "flux-system", Name: name},
			InvolvedObject: corev1.ObjectReference{Kind: kind, Name: object},
			Reason:         reason, Message: message,
		}
	}
	msg := "Flux v2.6.1 is outdated, the latest stable version is v2.6.4"

	t.Run("without events it is what runs or is asked for", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).Build()
		if got := flux.InstanceCap(ctx, c, u, ""); got != "2.6.1" {
			t.Fatalf("cap = %q", got)
		}
		if got := flux.InstanceCap(ctx, c, u, "2.7.0"); got != "2.7.0" {
			t.Fatalf("the cap known before is not kept: %q", got)
		}
	})
	t.Run("the operator's event raises it; other events do not", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(
			event("a", "FluxInstance", "flux", flux.OutdatedReason, msg),
			event("b", "FluxInstance", "other", flux.OutdatedReason, "Flux v2.6.1 is outdated, the latest stable version is v2.9.0"),
			event("c", "Deployment", "flux", flux.OutdatedReason, "Flux v2.6.1 is outdated, the latest stable version is v2.9.0"),
			event("d", "FluxInstance", "flux", "ReconciliationSucceeded", "the latest stable version is v2.9.0"),
		).Build()
		if got := flux.InstanceCap(ctx, c, u, ""); got != "2.6.4" {
			t.Fatalf("cap = %q", got)
		}
	})
	t.Run("a range is not a version to count", func(t *testing.T) {
		r := fluxtest.Instance(t, fluxInstance("    version: \"2.x\"\n    registry: ghcr.io/fluxcd\n"), "")
		c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).Build()
		if got := flux.InstanceCap(ctx, c, r, ""); got != "" {
			t.Fatalf("cap = %q", got)
		}
	})

	t.Run("every alternative of a range is narrowed, and still selects", func(t *testing.T) {
		for in, want := range map[string]string{
			"*":                "<=2.6.4",
			"^2.0.0":           "^2.0.0 <=2.6.4",
			"~2.5.0 || ^2.6.0": "~2.5.0 <=2.6.4 || ^2.6.0 <=2.6.4",
			">=2.4.0 <3.0.0":   ">=2.4.0 <3.0.0 <=2.6.4",
		} {
			got := flux.Capped(annotations.Policy{SemVer: in}, "2.6.4").SemVer
			if got != want {
				t.Errorf("Capped(%q) = %q, want %q", in, got, want)
			}
			// Flux's image-reflector-controller reads the range with this library.
			c, err := semver.NewConstraint(got)
			if err != nil {
				t.Fatalf("%q does not parse: %v", got, err)
			}
			if !c.Check(semver.MustParse("v2.6.4")) || c.Check(semver.MustParse("v2.6.5")) || c.Check(semver.MustParse("v2.10.0")) {
				t.Errorf("%q selects the wrong side of the cap", got)
			}
		}
		if got := flux.Capped(annotations.Policy{SemVer: "^2.0.0"}, ""); got.SemVer != "^2.0.0" {
			t.Errorf("no cap changed the range to %q", got.SemVer)
		}
	})
	t.Run("the cap is recorded on the policy, and not on the one that looks past it", func(t *testing.T) {
		w := flux.ForInstance(u)
		w.Cap = "2.6.4"
		b := flux.Builder{}
		pol := b.Policy(w, flux.LineFlux, "repo", annotations.Policy{SemVer: "*"})
		if pol.Spec.Policy.SemVer.Range != "<=2.6.4" || pol.Annotations[b.CapKey()] != "2.6.4" {
			t.Fatalf("policy = %+v %v", pol.Spec.Policy.SemVer, pol.Annotations)
		}
		newest := b.Newest(w, flux.LineFlux, "repo", annotations.Policy{SemVer: "*"})
		if newest == nil || newest.Spec.Policy.SemVer.Range != "*" || newest.Annotations[b.CapKey()] != "" || newest.Name != "flux.flux.newest" {
			t.Fatalf("newest = %+v", newest)
		}
	})
}

// Spec: DSC-14 — how the Flux Operator got into the cluster.
func TestFindOperator(t *testing.T) {
	ctx := context.Background()
	apis := flux.APIs{Flux: true, Helm: true, Charts: true}
	deployment := func(labels map[string]string) *appsv1.Deployment {
		d := fluxtest.Deployment(t, `metadata: {name: flux-operator, namespace: flux-system}
spec: {template: {spec: {containers: [{name: manager, image: "ghcr.io/controlplaneio-fluxcd/flux-operator:v0.20.0"}]}}}`)
		d.Labels = map[string]string{"app.kubernetes.io/name": "flux-operator"}
		for k, v := range labels {
			d.Labels[k] = v
		}
		return d
	}
	find := func(objs ...client.Object) flux.Operator {
		t.Helper()
		op, err := flux.FindOperator(ctx, fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(objs...).Build(), apis)
		if err != nil {
			t.Fatal(err)
		}
		return op
	}

	t.Run("none", func(t *testing.T) {
		if op := find(); op.Found() {
			t.Fatalf("%+v", op)
		}
	})
	t.Run("installed by hand", func(t *testing.T) {
		op := find(deployment(nil))
		if !op.Found() || op.Version != "0.20.0" || op.HelmRelease.Name != "" || op.InGit {
			t.Fatalf("%+v", op)
		}
	})
	helmLabels := map[string]string{flux.HelmNameLabel: "flux-operator", flux.HelmNamespaceLabel: "flux-system"}
	release := `metadata: {name: flux-operator, namespace: flux-system}
spec: {chartRef: {kind: OCIRepository, name: flux-operator}}`
	chart := fluxtest.Chart(t, `metadata: {name: flux-operator, namespace: flux-system}
spec: {url: "oci://ghcr.io/controlplaneio-fluxcd/charts/flux-operator", ref: {tag: "0.20.0"}}`)
	t.Run("a HelmRelease from Git, with its chart in an OCIRepository", func(t *testing.T) {
		op := find(deployment(helmLabels), fluxtest.HelmRelease(t, release), chart)
		if op.HelmRelease.String() != "flux-system/flux-operator" || !op.InGit || op.Chart.String() != "flux-system/flux-operator" || !op.ChartInGit {
			t.Fatalf("%+v", op)
		}
	})
	t.Run("a HelmRelease someone applied by hand", func(t *testing.T) {
		hr := fluxtest.HelmRelease(t, release)
		hr.Labels = nil
		op := find(deployment(helmLabels), hr, chart)
		if op.HelmRelease.Name == "" || op.InGit {
			t.Fatalf("%+v", op)
		}
	})
	t.Run("a HelmRelease whose chart is not in an OCIRepository", func(t *testing.T) {
		hr := fluxtest.HelmRelease(t, `metadata: {name: flux-operator, namespace: flux-system}
spec: {chart: {spec: {chart: flux-operator, sourceRef: {kind: HelmRepository, name: cp}}}}`)
		op := find(deployment(helmLabels), hr)
		if op.HelmRelease.Name == "" || op.Chart.Name != "" {
			t.Fatalf("%+v", op)
		}
	})
	t.Run("the manifests to add name the version that runs", func(t *testing.T) {
		got := flux.OperatorManifests("flux-system", "0.20.0")
		var o sourcev1.OCIRepository
		if err := yaml.Unmarshal([]byte(strings.Split(got, "---\n")[0]), &o); err != nil {
			t.Fatal(err)
		}
		if o.Spec.Reference.Tag != "0.20.0" || o.Namespace != "flux-system" || !flux.IsChart(&o, nil) {
			t.Fatalf("%+v", o.Spec)
		}
		var hr helmv2.HelmRelease
		if err := yaml.Unmarshal([]byte(strings.Split(got, "---\n")[1]), &hr); err != nil {
			t.Fatal(err)
		}
		if hr.Spec.ChartRef == nil || hr.Spec.ChartRef.Name != o.Name {
			t.Fatalf("%+v", hr.Spec)
		}
	})
}
