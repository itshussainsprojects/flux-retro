package flux_test

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"text/template"
	"time"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/kustomize"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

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

const releaseManifest = `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: podinfo
  namespace: releases
  annotations:
    flux-retro.dev/automated: "true"
spec:
  targetNamespace: default
  values:
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0
`

func TestDiscoverThroughHelmRelease(t *testing.T) {
	release := func(mutate ...func(*helmv2.HelmRelease)) *helmv2.HelmRelease {
		hr := fluxtest.HelmRelease(t, releaseManifest)
		for _, m := range mutate {
			m(hr)
		}
		return hr
	}
	gr := fluxtest.GitRepository("https://example.com/fleet.git", sha)
	ks := fluxtest.Kustomization("./releases", sha)
	d := fluxtest.Rendered(t, release(), manifest)
	d.Annotations = map[string]string{"flux-retro.dev/automated": "false"}

	t.Run("DSC-2 the source is the HelmRelease's", func(t *testing.T) {
		src := discover(t, d, release(), gr, ks)
		if !src.Writable() {
			t.Fatalf("not writable: %s %s", src.Reason, src.Message)
		}
		if src.HelmRelease != (types.NamespacedName{Namespace: "releases", Name: "podinfo"}) {
			t.Errorf("HelmRelease = %v", src.HelmRelease)
		}
		if src.Kustomization != fluxtest.KustomizationKey || src.GitRepository != fluxtest.GitRepositoryKey {
			t.Errorf("chain = %v -> %v", src.Kustomization, src.GitRepository)
		}
		if src.Locate.Path != "./releases" || src.Branch != "main" || !src.InSync {
			t.Errorf("src = %+v", src)
		}
	})

	t.Run("DSC-2 a Deployment that is not rendered names no HelmRelease", func(t *testing.T) {
		plain := fluxtest.Deployment(t, manifest)
		if src := discover(t, plain, gr, ks); src.HelmRelease.Name != "" || !src.Writable() {
			t.Errorf("src = %+v", src)
		}
	})

	t.Run("DSC-2 a HelmRelease nothing applies from Git", func(t *testing.T) {
		byHand := release(func(hr *helmv2.HelmRelease) { hr.Labels = nil })
		src := discover(t, d, byHand, gr, ks)
		if src.Reason != flux.ReasonUnmanaged || !strings.Contains(src.Message, "HelmRelease releases/podinfo") {
			t.Errorf("src = %+v", src)
		}
		// Its Kustomization is gone.
		if src := discover(t, d, release(), gr); src.Reason != flux.ReasonUnmanaged {
			t.Errorf("missing Kustomization: %+v", src)
		}
	})

	t.Run("DSC-2 a cluster that does not serve HelmReleases", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(gr, ks).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*helmv2.HelmRelease); ok {
						return &apimeta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "helm.toolkit.fluxcd.io", Kind: "HelmRelease"}}
					}
					return c.Get(ctx, key, obj, opts...)
				},
			}).Build()
		src, err := flux.Discover(context.Background(), c, d)
		if err != nil || src.Reason != flux.ReasonHelmManaged {
			t.Fatalf("src = %+v, err = %v", src, err)
		}
	})

	t.Run("DSC-3 to DSC-5 apply from the HelmRelease's Kustomization on", func(t *testing.T) {
		oci := ks.DeepCopy()
		oci.Spec.SourceRef.Kind = "OCIRepository"
		if src := discover(t, d, release(), gr, oci); src.Reason != flux.ReasonUnsupportedSource {
			t.Errorf("src = %+v", src)
		}
	})

	t.Run("DSC-9 in sync only once the release has been upgraded", func(t *testing.T) {
		pending := release(func(hr *helmv2.HelmRelease) { hr.Generation = 2 })
		if src := discover(t, d, pending, gr, ks); src.InSync || !src.Writable() {
			t.Errorf("a generation helm-controller has not seen: %+v", src)
		}
		failing := release(func(hr *helmv2.HelmRelease) { hr.Status.Conditions[0].Status = "False" })
		if src := discover(t, d, failing, gr, ks); src.InSync {
			t.Errorf("not Ready: %+v", src)
		}
		behind := ks.DeepCopy()
		behind.Status.LastAppliedRevision = "main@sha1:older"
		if src := discover(t, d, release(), gr, behind); src.InSync {
			t.Errorf("Kustomization behind: %+v", src)
		}
	})

	t.Run("DSC-2 what is wanted is read from the HelmRelease, not the rendered Deployment", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(release()).Build()
		ann, err := flux.Intent(context.Background(), c, d)
		if err != nil || ann["flux-retro.dev/automated"] != "true" {
			t.Fatalf("annotations = %v, err = %v", ann, err)
		}
		// Without its HelmRelease a rendered Deployment asks for nothing.
		empty := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).Build()
		if ann, err := flux.Intent(context.Background(), empty, d); err != nil || len(ann) != 0 {
			t.Fatalf("annotations = %v, err = %v", ann, err)
		}
		plain := fluxtest.Deployment(t, manifest)
		plain.Annotations = map[string]string{"k": "v"}
		if ann, _ := flux.Intent(context.Background(), empty, plain); ann["k"] != "v" {
			t.Fatalf("annotations = %v", ann)
		}
	})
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
	t.Run("DSC-2 a Helm release that is not a HelmRelease here", func(t *testing.T) {
		helm := d.DeepCopy()
		helm.Labels = map[string]string{flux.HelmNameLabel: "podinfo"}
		if src := discover(t, helm, gr(), ks()); src.Reason != flux.ReasonHelmManaged {
			t.Errorf("no namespace label: %+v", src)
		}
		helm.Labels[flux.HelmNamespaceLabel] = "default"
		if src := discover(t, helm, gr(), ks()); src.Reason != flux.ReasonHelmManaged || src.Writable() {
			t.Errorf("no such HelmRelease: %+v", src)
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
		// A branch is one however it is written. The Flux Operator's sync
		// writes it as a reference name, and that outranks `branch`.
		for name, c := range map[string]struct {
			ref  sourcev1.GitRepositoryRef
			want string
		}{
			"by name":             {sourcev1.GitRepositoryRef{Name: "refs/heads/main"}, "main"},
			"a name with slashes": {sourcev1.GitRepositoryRef{Name: "refs/heads/release/1.x"}, "release/1.x"},
			"name over branch":    {sourcev1.GitRepositoryRef{Branch: "old", Name: "refs/heads/main"}, "main"},
			"an empty reference":  {sourcev1.GitRepositoryRef{}, "master"},
		} {
			src := discover(t, d, gr(func(g *sourcev1.GitRepository) { g.Spec.Reference = &c.ref }), ks())
			if !src.Writable() || src.Branch != c.want {
				t.Errorf("%s: %+v", name, src)
			}
		}
		for name, ref := range map[string]sourcev1.GitRepositoryRef{
			"tag": {Tag: "v1"}, "semver": {SemVer: ">=1"}, "commit": {Branch: "main", Commit: sha}, "name": {Name: "refs/pull/1/head"},
			"a tag by name": {Name: "refs/tags/v1"}, "tag over branch": {Branch: "main", Tag: "v1"}, "heads alone": {Name: "refs/heads/"},
		} {
			src := discover(t, d, gr(func(g *sourcev1.GitRepository) { g.Spec.Reference = &ref }), ks())
			if src.Reason != flux.ReasonUnsupportedRef || !strings.Contains(src.Message, "not a branch") {
				t.Errorf("%s: %+v", name, src)
			}
		}
	})
	t.Run("DSC-15 a GitRepository beside the one Flux reads with is pushed with", func(t *testing.T) {
		// What Flux applies from: no credentials, which is enough to read.
		reader := func() *sourcev1.GitRepository {
			return gr(func(g *sourcev1.GitRepository) {
				g.Spec.URL = "https://github.com/acme/fleet"
				g.Spec.Reference = &sourcev1.GitRepositoryRef{Name: "refs/heads/main"}
			})
		}
		push := func(name string, mutate ...func(*sourcev1.GitRepository)) *sourcev1.GitRepository {
			g := gr(func(g *sourcev1.GitRepository) {
				g.Name = name
				g.Spec.URL = "ssh://git@github.com/acme/fleet.git"
				g.Spec.SecretRef = &meta.LocalObjectReference{Name: name + "-auth"}
			})
			for _, m := range mutate {
				m(g)
			}
			return g
		}
		src := discover(t, d, reader(), push("fleet-push"), ks())
		if !src.Writable() || src.GitRepository != fluxtest.GitRepositoryKey ||
			src.PushRepository != (types.NamespacedName{Namespace: "flux-system", Name: "fleet-push"}) || src.Pusher() != src.PushRepository {
			t.Fatalf("src = %+v", src)
		}
		if src.URL != "ssh://git@github.com/acme/fleet.git" || src.SecretName != "fleet-push-auth" || src.Branch != "main" ||
			src.RepoRef() != (gitops.RepoRef{URL: "ssh://git@github.com/acme/fleet.git", Branch: "main"}) {
			t.Errorf("pushes with %q, secret %q, branch %q", src.URL, src.SecretName, src.Branch)
		}
		// Where the workload comes from is not changed by it.
		if !src.InSync || src.SHA != sha {
			t.Errorf("sync = %v %q", src.InSync, src.SHA)
		}

		// The first by name, whatever order they are listed in.
		if src := discover(t, d, reader(), push("zz"), push("aa"), ks()); src.PushRepository.Name != "aa" || src.SecretName != "aa-auth" {
			t.Errorf("chose %v", src.PushRepository)
		}

		// Credentials of its own: the GitRepository is pushed with as before.
		own := reader()
		own.Spec.SecretRef = &meta.LocalObjectReference{Name: "creds"}
		if src := discover(t, d, own, push("fleet-push"), ks()); src.PushRepository.Name != "" || src.Pusher() != fluxtest.GitRepositoryKey ||
			src.SecretName != "creds" || src.URL != "https://github.com/acme/fleet" {
			t.Errorf("src = %+v", src)
		}

		// Nothing else is borrowed from.
		for name, other := range map[string]*sourcev1.GitRepository{
			"another branch":     push("p", func(g *sourcev1.GitRepository) { g.Spec.Reference.Branch = "staging" }),
			"a tag":              push("p", func(g *sourcev1.GitRepository) { g.Spec.Reference = &sourcev1.GitRepositoryRef{Tag: "v1"} }),
			"another repository": push("p", func(g *sourcev1.GitRepository) { g.Spec.URL = "ssh://git@github.com/acme/other.git" }),
			"another host":       push("p", func(g *sourcev1.GitRepository) { g.Spec.URL = "ssh://git@gitlab.com/acme/fleet.git" }),
			"another namespace":  push("p", func(g *sourcev1.GitRepository) { g.Namespace = "default" }),
			"no credentials":     push("p", func(g *sourcev1.GitRepository) { g.Spec.SecretRef = nil }),
			"a provider":         push("p", func(g *sourcev1.GitRepository) { g.Spec.Provider = "github" }),
		} {
			src := discover(t, d, reader(), other, ks())
			if !src.Writable() || src.PushRepository.Name != "" || src.SecretName != "" || src.URL != "https://github.com/acme/fleet" {
				t.Errorf("%s: src = %+v", name, src)
			}
		}
	})

	t.Run("DSC-15 one repository, however it is addressed", func(t *testing.T) {
		for _, c := range []struct {
			a, b string
			same bool
		}{
			{"https://github.com/acme/fleet", "ssh://git@github.com/acme/fleet.git", true},
			{"https://GitHub.com/acme/fleet.git/", "ssh://git@github.com:22/acme/fleet", true},
			{"https://user:token@git.example.com:8443/team/sub/fleet", "ssh://git@git.example.com/team/sub/fleet.git", true},
			{"https://github.com/acme/fleet", "https://github.com/acme/Fleet", false},
			{"https://github.com/acme/fleet", "https://github.com/acme/fleet-push", false},
			{"https://github.com/acme/fleet", "https://gitlab.com/acme/fleet", false},
			{"https://github.com/", "https://github.com", false},
			{"", "", false},
			{"https://github.com/acme/fleet", "://nonsense", false},
		} {
			if got := flux.SameRepository(c.a, c.b); got != c.same {
				t.Errorf("SameRepository(%q, %q) = %v", c.a, c.b, got)
			}
			if got := flux.SameRepository(c.b, c.a); got != c.same {
				t.Errorf("SameRepository(%q, %q) = %v", c.b, c.a, got)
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
	// DSC-15: pushed with another GitRepository, it is that one's secret.
	pushed := flux.Source{GitRepository: types.NamespacedName{Namespace: "apps", Name: "reader"}, PushRepository: fluxtest.GitRepositoryKey, SecretName: "creds"}
	if creds, err := flux.LoadCredentials(ctx, c, pushed); err != nil || creds.Password != "rotated" {
		t.Fatalf("creds = %+v, err = %v", creds, err)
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
	t.Run("FLX-20 a scan leaves out what is attached to an image", func(t *testing.T) {
		r := b.ImageRepository("default", "ghcr.io/acme/charts/app", flux.RegistryAuth{})
		if len(r.Spec.ExclusionList) != 2 || r.Spec.ExclusionList[0] != `^.*\.sig$` {
			t.Fatalf("exclusions = %q: Flux's default must stay in the list", r.Spec.ExclusionList)
		}
		digest := "sha256-ff3d3e14728f75476ed4d43c14f80d52d81d36bc16906843463d464c6146f0d8"
		for tag, version := range map[string]bool{
			"7.0.0": true, "v2.10.1": true, "main-1a2b3c4d-1700000000": true, "latest": true,
			"sha256-abc": true, // too short to be a digest: someone's own tag
			digest:       false, digest + ".sig": false, digest + ".att": false, digest + ".sbom": false,
			"6.5.0.sig": false,
		} {
			if flux.IsVersionTag(tag) != version {
				t.Errorf("IsVersionTag(%q) = %v, want %v", tag, !version, version)
			}
			excluded := false
			for _, e := range r.Spec.ExclusionList {
				excluded = excluded || regexp.MustCompile(e).MatchString(tag)
			}
			if excluded == version {
				t.Errorf("the exclusion list and IsVersionTag disagree on %q", tag)
			}
		}
	})
	t.Run("FLX-4 registry credentials come from the workload", func(t *testing.T) {
		withSecret := d.DeepCopy()
		withSecret.Spec.Template.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}, {Name: "other"}}
		withSecret.Spec.Template.Spec.ServiceAccountName = "sa"
		auth := flux.RegistryAuthFor(&withSecret.Spec.Template.Spec)
		r := b.ImageRepository("default", "nginx", auth)
		if r.Spec.SecretRef == nil || r.Spec.SecretRef.Name != "regcred" || r.Spec.ServiceAccountName != "" {
			t.Fatalf("pull secret: %+v", r.Spec)
		}
		withSA := d.DeepCopy()
		withSA.Spec.Template.Spec.ServiceAccountName = "sa"
		r = b.ImageRepository("default", "nginx", flux.RegistryAuthFor(&withSA.Spec.Template.Spec))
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
	t.Run("FLX-17 a second policy looks past a semver range", func(t *testing.T) {
		d := fluxtest.Deployment(t, manifest)
		ranged := annotations.Policy{SemVer: "^6.0.0", Filter: "^v?(?P<v>.*)$", Extract: "$v"}
		own := b.ImagePolicy(d, "app", "podinfo", ranged)
		past := b.NewestPolicy(d, "app", "podinfo", ranged)
		if past == nil {
			t.Fatal("no second policy")
		}
		if past.Name != "podinfo-app.newest" || past.Name != flux.NewestPolicyName("podinfo", "app") || past.Namespace != own.Namespace {
			t.Errorf("name = %s/%s", past.Namespace, past.Name)
		}
		if past.Spec.Policy.SemVer == nil || past.Spec.Policy.SemVer.Range != "*" {
			t.Errorf("policy = %+v", past.Spec.Policy)
		}
		if past.Spec.ImageRepositoryRef != own.Spec.ImageRepositoryRef || past.Spec.FilterTags == nil ||
			*past.Spec.FilterTags != *own.Spec.FilterTags {
			t.Errorf("repository %v, filter %+v", past.Spec.ImageRepositoryRef, past.Spec.FilterTags)
		}
		if len(past.OwnerReferences) != 1 || past.OwnerReferences[0].UID != d.UID || !flux.IsManaged(past.Labels) {
			t.Errorf("owner %+v, labels %v", past.OwnerReferences, past.Labels)
		}
		if own.Spec.Policy.SemVer.Range != "^6.0.0" {
			t.Errorf("the container's own policy was changed: %+v", own.Spec.Policy)
		}
		for name, p := range map[string]annotations.Policy{
			"every version": {SemVer: "*"},
			"spaced":        {SemVer: " * "},
			"numerical":     {Numerical: "asc"},
			"alphabetical":  {Alphabetical: "asc"},
		} {
			if b.NewestPolicy(d, "app", "podinfo", p) != nil {
				t.Errorf("%s: a second policy with nothing to look past", name)
			}
		}
		if long := flux.NewestPolicyName(strings.Repeat("d", 250), "app"); len(long) > 253 || !strings.HasSuffix(long, ".newest") {
			t.Errorf("long name = %d characters: %s", len(long), long)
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
	t.Run("FLX-10 it pushes with the GitRepository that has the credentials", func(t *testing.T) {
		src := flux.Source{GitRepository: fluxtest.GitRepositoryKey, Branch: "main"}
		if a := b.Automation("default", src); len(a.Annotations) != 0 {
			t.Errorf("annotations = %v", a.Annotations)
		}
		src.PushRepository = types.NamespacedName{Namespace: "flux-system", Name: "fleet-push"}
		a := b.Automation("default", src)
		// Named for what the workloads are applied from, as before.
		if a.Name != "flux-retro-flux-system-fleet" || a.Annotations[b.AppliedFromKey()] != "flux-system/fleet" {
			t.Errorf("meta = %+v", a.ObjectMeta)
		}
		if a.Spec.SourceRef.Name != "fleet-push" || a.Spec.SourceRef.Namespace != "flux-system" ||
			a.Spec.GitSpec.Checkout.Reference.Branch != "main" || a.Spec.GitSpec.Push.Branch != "main" {
			t.Errorf("spec = %+v", a.Spec)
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
