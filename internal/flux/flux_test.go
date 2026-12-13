package flux_test

import (
	"context"
	"strings"
	"testing"
	"text/template"
	"time"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/kustomize"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
)

const manifest = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: podinfo
  namespace: default
spec:
  template:
    spec:
      containers:
        - name: app
          image: ghcr.io/stefanprodan/podinfo:6.5.0
`

const sha = "4f5c3e1a9b7d2c6e8f0a1b3c5d7e9f1a2b4c6d8e"

func discover(t *testing.T, d *appsv1.Deployment, objs ...client.Object) flux.Source {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(objs...).Build()
	src, err := flux.Discover(context.Background(), c, d)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func TestDiscover(t *testing.T) {
	gr := func(mutate ...func(*sourcev1.GitRepository)) *sourcev1.GitRepository {
		g := fluxtest.GitRepository("https://example.com/fleet.git", sha)
		for _, m := range mutate {
			m(g)
		}
		return g
	}
	ks := func(mutate ...func(*kustomizev1.Kustomization)) *kustomizev1.Kustomization {
		k := fluxtest.Kustomization("./apps", sha)
		for _, m := range mutate {
			m(k)
		}
		return k
	}
	d := fluxtest.Deployment(t, manifest)

	t.Run("DSC-1 DSC-3 DSC-4 DSC-7 DSC-8 a writable source", func(t *testing.T) {
		k := ks(func(k *kustomizev1.Kustomization) {
			k.Spec.TargetNamespace, k.Spec.NamePrefix, k.Spec.NameSuffix = "tenant", "pre-", "-suf"
			k.Spec.Images = []kustomize.Image{{Name: "nginx", NewTag: "1"}}
		})
		g := gr(func(g *sourcev1.GitRepository) { g.Spec.SecretRef = &meta.LocalObjectReference{Name: "creds"} })
		src := discover(t, d, g, k)
		if !src.Writable() {
			t.Fatalf("not writable: %s %s", src.Reason, src.Message)
		}
		if src.GitRepository != fluxtest.GitRepositoryKey || src.Kustomization != fluxtest.KustomizationKey {
			t.Errorf("refs = %v / %v", src.GitRepository, src.Kustomization)
		}
		if src.URL != "https://example.com/fleet.git" || src.Branch != "main" || src.SecretName != "creds" {
			t.Errorf("src = %+v", src)
		}
		l := src.Locate
		if l.Path != "./apps" || l.TargetNamespace != "tenant" || l.NamePrefix != "pre-" || l.NameSuffix != "-suf" ||
			len(l.OverriddenImages) != 1 || l.OverriddenImages[0] != "nginx" {
			t.Errorf("locate = %+v", l)
		}
		if !src.InSync || src.SHA != sha || src.Revision != "main@sha1:"+sha {
			t.Errorf("sync = %v %q %q", src.InSync, src.SHA, src.Revision)
		}
		if ref := src.RepoRef(); ref != (gitops.RepoRef{URL: src.URL, Branch: "main"}) {
			t.Errorf("RepoRef = %+v", ref)
		}
	})
	t.Run("DSC-8 not in sync until the Kustomization applies the artifact", func(t *testing.T) {
		src := discover(t, d, gr(), ks(func(k *kustomizev1.Kustomization) { k.Status.LastAppliedRevision = "main@sha1:older" }))
		if src.InSync || !src.Writable() {
			t.Fatalf("src = %+v", src)
		}
		src = discover(t, d, gr(func(g *sourcev1.GitRepository) { g.Status.Artifact = nil }), ks())
		if src.InSync {
			t.Fatal("in sync without an artifact")
		}
	})
	t.Run("DSC-8 revision formats", func(t *testing.T) {
		for in, want := range map[string]string{
			"main@sha1:abc": "abc", "refs/heads/main@sha256:def": "def", "main/abc": "abc", "abc": "abc", "": "",
		} {
			if got := flux.RevisionSHA(in); got != want {
				t.Errorf("RevisionSHA(%q) = %q, want %q", in, got, want)
			}
		}
	})
	t.Run("DSC-1 no labels, or a Kustomization that is gone", func(t *testing.T) {
		bare := d.DeepCopy()
		bare.Labels = nil
		if src := discover(t, bare, gr(), ks()); src.Reason != flux.ReasonUnmanaged {
			t.Errorf("no labels: %+v", src)
		}
		if src := discover(t, d, gr()); src.Reason != flux.ReasonUnmanaged {
			t.Errorf("missing Kustomization: %+v", src)
		}
	})
	t.Run("DSC-2 Helm-managed", func(t *testing.T) {
		helm := d.DeepCopy()
		helm.Labels = map[string]string{flux.HelmNameLabel: "podinfo"}
		if src := discover(t, helm, gr(), ks()); src.Reason != flux.ReasonHelmManaged {
			t.Errorf("src = %+v", src)
		}
	})
	t.Run("DSC-3 other source kinds", func(t *testing.T) {
		k := ks(func(k *kustomizev1.Kustomization) { k.Spec.SourceRef.Kind = "OCIRepository" })
		if src := discover(t, d, gr(), k); src.Reason != flux.ReasonUnsupportedSource {
			t.Errorf("src = %+v", src)
		}
		if src := discover(t, d, ks()); src.Reason != flux.ReasonUnsupportedSource {
			t.Errorf("missing GitRepository: %+v", src)
		}
	})
	t.Run("DSC-3 sourceRef namespace", func(t *testing.T) {
		g := gr(func(g *sourcev1.GitRepository) { g.Namespace = "sources" })
		k := ks(func(k *kustomizev1.Kustomization) { k.Spec.SourceRef.Namespace = "sources" })
		src := discover(t, d, g, k)
		if !src.Writable() || src.GitRepository != (types.NamespacedName{Namespace: "sources", Name: "fleet"}) {
			t.Errorf("src = %+v", src)
		}
	})
	t.Run("DSC-4 branch refs only", func(t *testing.T) {
		src := discover(t, d, gr(func(g *sourcev1.GitRepository) { g.Spec.Reference = nil }), ks())
		if !src.Writable() || src.Branch != "master" {
			t.Errorf("no ref: %+v", src)
		}
		for name, ref := range map[string]sourcev1.GitRepositoryRef{
			"tag": {Tag: "v1"}, "semver": {SemVer: ">=1"}, "commit": {Branch: "main", Commit: sha}, "name": {Name: "refs/pull/1/head"},
		} {
			src := discover(t, d, gr(func(g *sourcev1.GitRepository) { g.Spec.Reference = &ref }), ks())
			if src.Reason != flux.ReasonUnsupportedRef {
				t.Errorf("%s: %+v", name, src)
			}
		}
	})
	t.Run("DSC-5 providers", func(t *testing.T) {
		if src := discover(t, d, gr(func(g *sourcev1.GitRepository) { g.Spec.Provider = "generic" }), ks()); !src.Writable() {
			t.Errorf("generic refused: %+v", src)
		}
		if src := discover(t, d, gr(func(g *sourcev1.GitRepository) { g.Spec.Provider = "github" }), ks()); src.Reason != flux.ReasonUnsupportedProvider {
			t.Errorf("github accepted: %+v", src)
		}
	})
}

// Spec: DSC-6.
func TestLoadCredentials(t *testing.T) {
	ctx := context.Background()
	secret := fluxtest.Secret("creds", map[string]string{"username": "git", "password": "s3cret"})
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(secret).Build()
	src := flux.Source{GitRepository: fluxtest.GitRepositoryKey, SecretName: "creds"}

	creds, err := flux.LoadCredentials(ctx, c, src)
	if err != nil || creds.Username != "git" || creds.Password != "s3cret" {
		t.Fatalf("creds = %+v, err = %v", creds, err)
	}
	// Read at the moment of use: a rotated secret is seen immediately.
	secret.Data["password"] = []byte("rotated")
	if err := c.Update(ctx, secret); err != nil {
		t.Fatal(err)
	}
	if creds, _ = flux.LoadCredentials(ctx, c, src); creds.Password != "rotated" {
		t.Fatalf("stale credentials: %+v", creds)
	}
	src.SecretName = "missing"
	if _, err := flux.LoadCredentials(ctx, c, src); err == nil {
		t.Fatal("missing secret accepted")
	}
	src.SecretName = ""
	if creds, err := flux.LoadCredentials(ctx, c, src); err != nil || creds.Username != "" || creds.Password != "" || creds.Identity != nil {
		t.Fatalf("anonymous: %+v, %v", creds, err)
	}
	// The secret lives with the GitRepository, not the workload.
	var other corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: "creds"}, &other); err == nil {
		t.Fatal("fixture error: secret should not exist in default")
	}
}

func TestNames(t *testing.T) {
	t.Run("FLX-2 ImageRepository names are DNS labels, stable and distinct", func(t *testing.T) {
		long := "registry.example.com:5000/" + strings.Repeat("very-long-path/", 10) + "app"
		seen := map[string]string{}
		for _, image := range []string{
			"nginx", "ghcr.io/stefanprodan/podinfo", "GHCR.io/Stefanprodan/Podinfo", "localhost:5000/app",
			"a/b", "a-b", "a.b", long, "///",
		} {
			name := flux.ImageRepositoryName(image)
			if len(name) > 63 || name != strings.ToLower(name) || strings.Trim(name, "-") != name ||
				strings.ContainsAny(name, "./:_") {
				t.Errorf("%q -> %q is not a DNS label", image, name)
			}
			if name != flux.ImageRepositoryName(image) {
				t.Errorf("%q: unstable", image)
			}
			if other, dup := seen[name]; dup {
				t.Errorf("%q and %q collide on %q", image, other, name)
			}
			seen[name] = image
		}
		if got := flux.ImageRepositoryName("ghcr.io/stefanprodan/podinfo"); !strings.HasPrefix(got, "ghcr-io-stefanprodan-podinfo-") {
			t.Errorf("name is not readable: %s", got)
		}
	})
	t.Run("FLX-5 ImagePolicy names", func(t *testing.T) {
		if got := flux.ImagePolicyName("podinfo", "app"); got != "podinfo-app" {
			t.Errorf("got %s", got)
		}
		long := flux.ImagePolicyName(strings.Repeat("d", 250), "container")
		if len(long) > 253 || long == flux.ImagePolicyName(strings.Repeat("d", 250), "containes") {
			t.Errorf("long name not handled: %d chars", len(long))
		}
	})
	t.Run("FLX-12 marker references", func(t *testing.T) {
		if got := gitops.MarkerRef("default", "podinfo-app", false); got != "default:podinfo-app" {
			t.Errorf("full reference: %s", got)
		}
		if got := gitops.MarkerRef("default", "podinfo-app", true); got != "default:podinfo-app:tag" {
			t.Errorf("tag only: %s", got)
		}
	})
}

func TestBuilders(t *testing.T) {
	b := flux.Builder{
		ScanInterval: 7 * time.Minute, AutomationInterval: 3 * time.Minute,
		Bot: gitops.Identity{Name: "bot", Email: "bot@example.com"},
	}
	d := fluxtest.Deployment(t, manifest)

	t.Run("FLX-1 FLX-3 ImageRepository", func(t *testing.T) {
		r := b.ImageRepository("default", "nginx", flux.RegistryAuth{})
		if r.Spec.Image != "nginx" || r.Spec.Interval.Duration != 7*time.Minute || !flux.IsManaged(r.Labels) || r.Namespace != "default" {
			t.Fatalf("repo = %+v", r)
		}
		if r.Spec.SecretRef != nil || r.Spec.ServiceAccountName != "" {
			t.Fatalf("unexpected auth: %+v", r.Spec)
		}
	})
	t.Run("FLX-4 registry credentials come from the workload", func(t *testing.T) {
		withSecret := d.DeepCopy()
		withSecret.Spec.Template.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}, {Name: "other"}}
		withSecret.Spec.Template.Spec.ServiceAccountName = "sa"
		auth := flux.RegistryAuthFor(withSecret)
		r := b.ImageRepository("default", "nginx", auth)
		if r.Spec.SecretRef == nil || r.Spec.SecretRef.Name != "regcred" || r.Spec.ServiceAccountName != "" {
			t.Fatalf("pull secret: %+v", r.Spec)
		}
		withSA := d.DeepCopy()
		withSA.Spec.Template.Spec.ServiceAccountName = "sa"
		r = b.ImageRepository("default", "nginx", flux.RegistryAuthFor(withSA))
		if r.Spec.SecretRef != nil || r.Spec.ServiceAccountName != "sa" {
			t.Fatalf("service account: %+v", r.Spec)
		}
	})
	t.Run("FLX-5 FLX-6 FLX-7 ImagePolicy", func(t *testing.T) {
		p := b.ImagePolicy(d, "app", "repo-1", annotations.Policy{SemVer: "^6.0.0"})
		if p.Name != "podinfo-app" || p.Namespace != "default" || !flux.IsManaged(p.Labels) {
			t.Fatalf("meta = %+v", p.ObjectMeta)
		}
		if p.Spec.ImageRepositoryRef.Name != "repo-1" || p.Spec.Policy.SemVer.Range != "^6.0.0" || p.Spec.FilterTags != nil {
			t.Fatalf("spec = %+v", p.Spec)
		}
		o := p.OwnerReferences
		if len(o) != 1 || o[0].Kind != "Deployment" || o[0].Name != "podinfo" || o[0].UID != d.UID || o[0].Controller == nil || !*o[0].Controller {
			t.Fatalf("owner = %+v", o)
		}
		if p.Annotations[b.WorkloadKey()] != "podinfo" || p.Annotations[b.ContainerKey()] != "app" {
			t.Fatalf("annotations = %v", p.Annotations)
		}
		p = b.ImagePolicy(d, "app", "r", annotations.Policy{Numerical: "desc", Filter: "^main-(?P<ts>[0-9]+)$", Extract: "$ts"})
		if p.Spec.Policy.Numerical.Order != "desc" || p.Spec.FilterTags.Pattern != "^main-(?P<ts>[0-9]+)$" || p.Spec.FilterTags.Extract != "$ts" {
			t.Fatalf("numerical = %+v", p.Spec)
		}
		p = b.ImagePolicy(d, "app", "r", annotations.Policy{Alphabetical: "asc", Filter: "^v"})
		if p.Spec.Policy.Alphabetical.Order != "asc" || p.Spec.Policy.SemVer != nil || p.Spec.Policy.Numerical != nil {
			t.Fatalf("alphabetical = %+v", p.Spec)
		}
	})
	t.Run("FLX-9 FLX-10 FLX-11 ImageUpdateAutomation", func(t *testing.T) {
		src := flux.Source{GitRepository: fluxtest.GitRepositoryKey, Branch: "main"}
		a := b.Automation("default", src)
		if a.Namespace != "default" || a.Name != "flux-retro-flux-system-fleet" || !flux.IsManaged(a.Labels) {
			t.Fatalf("meta = %+v", a.ObjectMeta)
		}
		s := a.Spec
		if s.SourceRef.Kind != "GitRepository" || s.SourceRef.Name != "fleet" || s.SourceRef.Namespace != "flux-system" {
			t.Errorf("sourceRef = %+v", s.SourceRef)
		}
		if s.GitSpec.Checkout.Reference.Branch != "main" || s.GitSpec.Push.Branch != "main" {
			t.Errorf("branches = %+v / %+v", s.GitSpec.Checkout, s.GitSpec.Push)
		}
		if s.GitSpec.Commit.Author.Name != "bot" || s.GitSpec.Commit.Author.Email != "bot@example.com" {
			t.Errorf("author = %+v", s.GitSpec.Commit.Author)
		}
		if s.Update.Strategy != "Setters" || s.Update.Path != "" || s.Interval.Duration != 3*time.Minute {
			t.Errorf("update = %+v interval = %v", s.Update, s.Interval)
		}
		if s.PolicySelector == nil || s.PolicySelector.MatchLabels[flux.ManagedByLabel] != flux.ManagedByValue {
			t.Errorf("policySelector = %+v", s.PolicySelector)
		}
	})
	t.Run("FLX-15 the commit message names the setter of every change", func(t *testing.T) {
		a := b.Automation("default", flux.Source{GitRepository: fluxtest.GitRepositoryKey, Branch: "main"})
		tpl, err := template.New("msg").Parse(a.Spec.GitSpec.Commit.MessageTemplate)
		if err != nil {
			t.Fatal(err)
		}
		type change struct{ OldValue, NewValue, Setter string }
		data := map[string]any{"Changed": map[string]any{"Changes": []change{
			{"ghcr.io/x/podinfo:6.5.0", "ghcr.io/x/podinfo:6.7.1", "default:podinfo-app"},
			{"1.0", "1.1", "shop:cart-cart:tag"},
		}}}
		var out strings.Builder
		if err := tpl.Execute(&out, data); err != nil {
			t.Fatal(err)
		}
		want := flux.AutomationSubject + "\n\n" +
			"- default:podinfo-app: ghcr.io/x/podinfo:6.5.0 -> ghcr.io/x/podinfo:6.7.1\n" +
			"- shop:cart-cart:tag: 1.0 -> 1.1\n"
		if out.String() != want {
			t.Fatalf("message:\n%s", out.String())
		}
	})
}

// Spec: CTL-11.
func TestRequestReconcile(t *testing.T) {
	ctx := context.Background()
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).
		WithObjects(fluxtest.GitRepository("https://example.com/fleet.git", sha)).Build()
	if err := flux.RequestReconcile(ctx, c, fluxtest.GitRepositoryKey); err != nil {
		t.Fatal(err)
	}
	var gr sourcev1.GitRepository
	if err := c.Get(ctx, fluxtest.GitRepositoryKey, &gr); err != nil {
		t.Fatal(err)
	}
	at := gr.Annotations["reconcile.fluxcd.io/requestedAt"]
	if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
		t.Fatalf("requestedAt = %q", at)
	}
	if gr.Spec.URL != "https://example.com/fleet.git" {
		t.Fatal("patch clobbered the spec")
	}
}
