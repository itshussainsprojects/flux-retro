package controller

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	ctrlevent "sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/gittest"
	"github.com/kingdonb/flux-retro/internal/status"
)

const P = annotations.DefaultPrefix + "/"

// manifest renders a Deployment manifest. ann lines are annotation entries.
func manifest(name, image string, ann ...string) string {
	annotations := ""
	if len(ann) > 0 {
		annotations = "  annotations:\n"
		for _, a := range ann {
			annotations += "    " + a + "\n"
		}
	}
	return `apiVersion: apps/v1
kind: Deployment
metadata:
  name: ` + name + `
  namespace: default
` + annotations + `spec:
  template:
    spec:
      containers:
        - name: app
          image: ` + image + `
`
}

const podinfoImage = "ghcr.io/stefanprodan/podinfo:6.5.0"

var (
	automated = P + `automated: "true"`
	tracked   = P + `automated: "false"`
)

type event struct {
	workload string
	warning  bool
	reason   string
	message  string
	// object is what the event was recorded on.
	object client.Object
}

type sink struct{ events []event }

func (s *sink) Event(o client.Object, warning bool, reason, message string) {
	s.events = append(s.events, event{o.GetName(), warning, reason, message, o})
}

func (s *sink) reasons() []string {
	var out []string
	for _, e := range s.events {
		out = append(out, e.reason)
	}
	return out
}

var manifestKind = regexp.MustCompile(`(?m)^kind: (\S+)$`)

type env struct {
	t      *testing.T
	remote *gittest.Remote
	c      client.Client
	r      *Reconciler
	events *sink
	writes int
	work   string
}

// newEnv creates a Git remote holding files (path -> manifest), a cluster in
// which Flux has applied them, and a reconciler.
func newEnv(t *testing.T, files map[string]string, extra ...client.Object) *env {
	t.Helper()
	e := &env{t: t, events: &sink{}, work: t.TempDir()}
	e.remote = gittest.New(t, files)
	sha := e.remote.SHA()

	objs := []client.Object{
		fluxtest.GitRepository(e.remote.URL(), sha),
		fluxtest.Kustomization("./apps", sha),
	}
	for name, content := range files {
		// Every pod workload under apps/, of whatever kind (DSC-19).
		if m := manifestKind.FindStringSubmatch(content); strings.HasPrefix(name, "apps/") && m != nil && flux.IsPodKind(m[1]) {
			objs = append(objs, fluxtest.Object(t, content))
		}
	}
	objs = append(objs, extra...)

	count := func() { e.writes++ }
	e.c = fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				count()
				return c.Create(ctx, obj, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				count()
				return c.Update(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				count()
				return c.Patch(ctx, obj, patch, opts...)
			},
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				count()
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()

	bot := gitops.Identity{Name: "flux-retro", Email: "bot@example.com"}
	e.r = &Reconciler{
		Client: e.c, APIReader: e.c,
		Builder: flux.Builder{ScanInterval: 5 * time.Minute, AutomationInterval: 5 * time.Minute, Bot: bot},
		Config:  Config{ExcludeNamespaces: []string{"kube-system"}},
		Writer:  &gitops.Writer{Repos: &gitops.Repos{WorkDir: e.work, Bot: bot}},
		Status:  &status.Store{},
		Events:  e.events,
	}
	return e
}

func (e *env) reconcile() reconcile.Result {
	e.t.Helper()
	e.writes = 0
	e.events.events = nil
	res, err := e.r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "default"}})
	if err != nil {
		e.t.Fatalf("Reconcile: %v", err)
	}
	return res
}

// push plays the developer: commit new file contents.
func (e *env) push(files map[string]string) { e.remote.Push("developer change", files) }

// sync plays Flux: fetch the branch head and apply the named manifests.
func (e *env) sync(paths ...string) {
	e.t.Helper()
	var manifests []string
	for _, p := range paths {
		manifests = append(manifests, e.remote.File(p))
	}
	fluxtest.Sync(e.t, e.c, e.remote.SHA(), manifests...)
}

func (e *env) policies() map[string]imagev1.ImagePolicy {
	var l imagev1.ImagePolicyList
	if err := e.c.List(context.Background(), &l, client.InNamespace("default")); err != nil {
		e.t.Fatal(err)
	}
	out := map[string]imagev1.ImagePolicy{}
	for _, p := range l.Items {
		out[p.Name] = p
	}
	return out
}

func (e *env) repos() []imagev1.ImageRepository {
	var l imagev1.ImageRepositoryList
	if err := e.c.List(context.Background(), &l, client.InNamespace("default")); err != nil {
		e.t.Fatal(err)
	}
	return l.Items
}

func (e *env) automations() []autov1.ImageUpdateAutomation {
	var l autov1.ImageUpdateAutomationList
	if err := e.c.List(context.Background(), &l, client.InNamespace("default")); err != nil {
		e.t.Fatal(err)
	}
	return l.Items
}

func (e *env) status(name string) status.Workload {
	return e.r.Status.Get(types.NamespacedName{Namespace: "default", Name: name})
}

func (e *env) reasons(name string) []string {
	var out []string
	for _, r := range e.status(name).Reasons {
		out = append(out, r.Reason)
	}
	return out
}

func (e *env) cloned() bool {
	entries, _ := os.ReadDir(e.work)
	return len(entries) > 0
}

const marker = ` # {"$imagepolicy": "default:podinfo-app"}`

// TestLifecycle walks one workload through every state, with the test
// playing the developer (git push) and Flux (sync).
func TestLifecycle(t *testing.T) {
	const file = "apps/podinfo.yaml"
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage)})
	seed := e.remote.Commits()

	t.Run("FLX-13 CTL-7 an untracked workload gets nothing and Git is never read", func(t *testing.T) {
		e.reconcile()
		if len(e.policies()) != 0 || len(e.repos()) != 0 || len(e.automations()) != 0 || e.writes != 0 {
			t.Fatalf("objects were created (%d writes)", e.writes)
		}
		if e.cloned() {
			t.Fatal("the repository was cloned for an untracked workload")
		}
	})

	t.Run("tracked: scanner objects only", func(t *testing.T) {
		e.push(map[string]string{file: manifest("podinfo", podinfoImage, tracked, P+`policy: "semver:^6.0.0"`)})
		e.sync(file)
		e.reconcile()

		repos, pols := e.repos(), e.policies()
		if len(repos) != 1 || repos[0].Spec.Image != "ghcr.io/stefanprodan/podinfo" {
			t.Fatalf("FLX-1 repos = %+v", repos)
		}
		pol, ok := pols["podinfo-app"]
		if !ok || pol.Spec.ImageRepositoryRef.Name != repos[0].Name || pol.Spec.Policy.SemVer.Range != "^6.0.0" {
			t.Fatalf("FLX-6 policies = %+v", pols)
		}
		if len(e.automations()) != 0 || e.remote.Commits() != seed+1 {
			t.Fatal("CTL-7 a tracked workload must not be automated or committed to")
		}
		if e.cloned() {
			t.Fatal("CTL-7 the repository was cloned for a workload that is not automated")
		}
	})

	t.Run("automated: marker committed, policy marked, automation created", func(t *testing.T) {
		e.push(map[string]string{file: manifest("podinfo", podinfoImage, automated, P+`policy: "semver:^6.0.0"`)})
		e.sync(file)
		before := e.remote.Commits()
		e.reconcile()

		if e.remote.Commits() != before+1 {
			t.Fatalf("CTL-7 commits %d -> %d", before, e.remote.Commits())
		}
		want := manifest("podinfo", podinfoImage+marker, automated, P+`policy: "semver:^6.0.0"`)
		if got := e.remote.File(file); got != want {
			t.Fatalf("CTL-7 remote file:\n%s", got)
		}
		head := e.remote.Head()
		if !strings.HasPrefix(head.Message, "flux-retro: automate default/podinfo\n") || head.Author.Name != "flux-retro" {
			t.Errorf("GIT-5 commit = %q by %s", head.Message, head.Author.Name)
		}
		if pol := e.policies()["podinfo-app"]; pol.Annotations[P+"marked"] != "true" {
			t.Errorf("CTL-6 policy annotations = %v", pol.Annotations)
		}
		autos := e.automations()
		if len(autos) != 1 || autos[0].Spec.SourceRef.Name != "fleet" || autos[0].Spec.GitSpec.Push.Branch != "main" {
			t.Fatalf("FLX-9 CTL-8 automations = %+v", autos)
		}
		var gr sourcev1.GitRepository
		_ = e.c.Get(context.Background(), fluxtest.GitRepositoryKey, &gr)
		if gr.Annotations["reconcile.fluxcd.io/requestedAt"] == "" {
			t.Error("CTL-11 no reconcile was requested")
		}
		if st := e.status("podinfo"); st.LastCommit != head.Hash.String() || len(st.Reasons) != 0 {
			t.Errorf("CTL-10 status = %+v", st)
		}
		if got := e.events.reasons(); len(got) != 1 || got[0] != ReasonCommitted || e.events.events[0].warning {
			t.Errorf("CTL-10 events = %+v", e.events.events)
		}
	})

	t.Run("CTL-5 no Git writes while Flux is behind the branch", func(t *testing.T) {
		before := e.remote.Commits()
		res := e.reconcile()
		if res.RequeueAfter == 0 {
			t.Error("no requeue while waiting")
		}
		if got := e.reasons("podinfo"); len(got) != 1 || got[0] != ReasonWaitingForSync {
			t.Errorf("reasons = %v", got)
		}
		if !e.status("podinfo").Reasons[0].Waiting || e.events.events[0].warning {
			t.Error("waiting must not be reported as a refusal")
		}
		if e.remote.Commits() != before || e.writes != 0 {
			t.Errorf("wrote while waiting: commits %d -> %d, %d cluster writes", before, e.remote.Commits(), e.writes)
		}
		if e.status("podinfo").LastCommit == "" {
			t.Error("CTL-10 the last commit was forgotten")
		}
	})

	t.Run("CTL-3 a second reconcile of unchanged input writes nothing", func(t *testing.T) {
		e.sync(file)
		before := e.remote.Commits()
		res := e.reconcile()
		if e.writes != 0 || e.remote.Commits() != before || res.RequeueAfter != 0 {
			t.Fatalf("%d cluster writes, commits %d -> %d, requeue %v", e.writes, before, e.remote.Commits(), res.RequeueAfter)
		}
		if got := e.reasons("podinfo"); len(got) != 0 {
			t.Fatalf("reasons = %v", got)
		}
		e.reconcile()
		if e.writes != 0 || len(e.events.events) != 0 {
			t.Fatalf("third reconcile: %d writes, events %v", e.writes, e.events.events)
		}
	})

	t.Run("automation bumps the tag: the marker survives and nothing is rewritten", func(t *testing.T) {
		bumped := strings.Replace(e.remote.File(file), "podinfo:6.5.0", "podinfo:6.7.1", 1)
		e.push(map[string]string{file: bumped})
		e.sync(file)
		before := e.remote.Commits()
		e.reconcile()
		if e.remote.Commits() != before || e.writes != 0 {
			t.Fatalf("commits %d -> %d, %d writes", before, e.remote.Commits(), e.writes)
		}
	})

	t.Run("FLX-9 CTL-6 CTL-7 de-automated: marker removed, automation deleted, scanner kept", func(t *testing.T) {
		off := strings.Replace(e.remote.File(file), `automated: "true"`, `automated: "false"`, 1)
		e.push(map[string]string{file: off})
		e.sync(file)
		before := e.remote.Commits()
		e.reconcile()

		if e.remote.Commits() != before+1 || strings.Contains(e.remote.File(file), "$imagepolicy") {
			t.Fatalf("marker not removed:\n%s", e.remote.File(file))
		}
		if !strings.HasPrefix(e.remote.Head().Message, "flux-retro: stop automating default/podinfo\n") {
			t.Errorf("message = %q", e.remote.Head().Message)
		}
		pol, ok := e.policies()["podinfo-app"]
		if !ok || pol.Annotations[P+"marked"] != "" {
			t.Errorf("policy = %v, annotations %v", ok, pol.Annotations)
		}
		if len(e.automations()) != 0 || len(e.repos()) != 1 {
			t.Errorf("automations = %d, repos = %d", len(e.automations()), len(e.repos()))
		}
	})

	t.Run("FLX-14 untracked again: everything is pruned", func(t *testing.T) {
		e.sync(file)
		e.push(map[string]string{file: manifest("podinfo", "ghcr.io/stefanprodan/podinfo:6.7.1")})
		e.sync(file)
		before := e.remote.Commits()
		e.reconcile()
		if len(e.policies()) != 0 || len(e.repos()) != 0 || len(e.automations()) != 0 {
			t.Fatalf("left behind: %d policies, %d repos, %d automations", len(e.policies()), len(e.repos()), len(e.automations()))
		}
		if e.remote.Commits() != before {
			t.Fatal("an unnecessary commit was made")
		}
	})
}

func TestUntrackWhileMarked(t *testing.T) {
	const file = "apps/podinfo.yaml"
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
	e.reconcile()
	e.sync(file)
	e.reconcile()
	if !strings.Contains(e.remote.File(file), "$imagepolicy") {
		t.Fatal("setup: marker missing")
	}

	// The developer deletes the annotation but leaves the marker behind.
	e.push(map[string]string{file: manifest("podinfo", podinfoImage+marker)})

	t.Run("FLX-14 the policy is kept until its marker is gone", func(t *testing.T) {
		// source-controller has fetched the commit and the manifest is
		// applied, but the Kustomization has not reported it yet.
		var gr sourcev1.GitRepository
		_ = e.c.Get(context.Background(), fluxtest.GitRepositoryKey, &gr)
		gr.Status.Artifact.Revision = fluxtest.Revision(e.remote.SHA())
		_ = e.c.Update(context.Background(), &gr)
		var d appsv1.Deployment
		key := types.NamespacedName{Namespace: "default", Name: "podinfo"}
		_ = e.c.Get(context.Background(), key, &d)
		d.Annotations = nil
		_ = e.c.Update(context.Background(), &d)

		res := e.reconcile()
		if _, ok := e.policies()["podinfo-app"]; !ok {
			t.Fatal("policy pruned while its marker is still in Git")
		}
		if res.RequeueAfter == 0 {
			t.Error("not waiting for sync")
		}
	})
	t.Run("CTL-7 FLX-14 once in sync the marker is removed and the policy pruned", func(t *testing.T) {
		e.sync(file)
		e.reconcile()
		if strings.Contains(e.remote.File(file), "$imagepolicy") {
			t.Fatalf("marker left behind:\n%s", e.remote.File(file))
		}
		if len(e.policies()) != 0 || len(e.repos()) != 0 || len(e.automations()) != 0 {
			t.Fatal("objects left behind")
		}
	})
}

func TestScanAll(t *testing.T) {
	e := newEnv(t, map[string]string{"apps/podinfo.yaml": manifest("podinfo", podinfoImage)})
	e.r.Config.ScanAll = true
	e.reconcile()
	pol, ok := e.policies()["podinfo-app"]
	if !ok || pol.Spec.Policy.SemVer == nil || pol.Spec.Policy.SemVer.Range != "*" || len(e.repos()) != 1 {
		t.Fatalf("FLX-13 policies = %+v", e.policies())
	}
	if len(e.automations()) != 0 || e.remote.Commits() != 1 || e.cloned() {
		t.Fatal("FLX-13 scan-all must not automate or touch Git")
	}
}

func TestSharedRepository(t *testing.T) {
	e := newEnv(t, map[string]string{
		"apps/a.yaml": manifest("a", "nginx:1.25", tracked),
		"apps/b.yaml": manifest("b", "nginx:1.27", tracked),
		"apps/c.yaml": manifest("c", "docker.io/library/nginx:1.27", tracked),
	})
	// b has pull credentials, a does not; a sorts first and decides.
	var b appsv1.Deployment
	_ = e.c.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "b"}, &b)
	b.Spec.Template.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}}
	_ = e.c.Update(context.Background(), &b)

	e.reconcile()
	repos := e.repos()
	if len(repos) != 2 {
		t.Fatalf("FLX-1 want one repository per distinct image name, got %d", len(repos))
	}
	pols := e.policies()
	if pols["a-app"].Spec.ImageRepositoryRef.Name != pols["b-app"].Spec.ImageRepositoryRef.Name {
		t.Fatal("FLX-1 a and b should share a repository")
	}
	for _, r := range repos {
		if r.Spec.Image == "nginx" && r.Spec.SecretRef != nil {
			t.Fatalf("FLX-4 the first workload by name should decide credentials: %+v", r.Spec)
		}
	}
	for name, p := range pols {
		if len(p.OwnerReferences) != 1 || p.OwnerReferences[0].Name != strings.TrimSuffix(name, "-app") {
			t.Fatalf("FLX-7 %s owner = %+v", name, p.OwnerReferences)
		}
	}
}

func TestPolicyUpdate(t *testing.T) {
	const file = "apps/podinfo.yaml"
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, tracked)})
	e.reconcile()

	// The API server defaults fields flux-retro does not set; those must not
	// look like drift.
	pol := e.policies()["podinfo-app"]
	pol.Spec.DigestReflectionPolicy = imagev1.ReflectNever
	_ = e.c.Update(context.Background(), &pol)
	repo := e.repos()[0]
	repo.Spec.Provider = "generic"
	_ = e.c.Update(context.Background(), &repo)
	e.reconcile()
	if e.writes != 0 {
		t.Fatalf("CTL-3 defaulted fields caused %d writes", e.writes)
	}

	// FLX-20: a repository made by an earlier flux-retro has only Flux's
	// default exclusion. It gains the full list, in one write.
	repo = e.repos()[0]
	repo.Spec.ExclusionList = []string{`^.*\.sig$`}
	_ = e.c.Update(context.Background(), &repo)
	e.reconcile()
	if got := e.repos()[0].Spec.ExclusionList; len(got) != len(flux.ScanExclusions) || e.writes != 1 {
		t.Fatalf("FLX-20 exclusions = %q after %d writes", got, e.writes)
	}
	e.reconcile()
	if e.writes != 0 {
		t.Fatalf("FLX-20 the list is written once, not on every reconcile: %d more writes", e.writes)
	}

	e.push(map[string]string{file: manifest("podinfo", podinfoImage, tracked, P+`policy: "numerical:desc"`, P+`filter: "^[0-9]+$"`)})
	e.sync(file)
	e.reconcile()
	pol = e.policies()["podinfo-app"]
	if pol.Spec.Policy.Numerical == nil || pol.Spec.Policy.SemVer != nil || pol.Spec.FilterTags.Pattern != "^[0-9]+$" {
		t.Fatalf("FLX-6 policy not updated: %+v", pol.Spec)
	}
	if pol.Spec.DigestReflectionPolicy != imagev1.ReflectNever {
		t.Fatal("CTL-3 update clobbered a field flux-retro does not own")
	}
}

func TestInvalidAnnotationsChangeNothing(t *testing.T) {
	const file = "apps/podinfo.yaml"
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
	e.reconcile()
	e.sync(file)
	e.reconcile()

	e.push(map[string]string{file: strings.Replace(e.remote.File(file), `automated: "true"`, `automated: "yes"`, 1)})
	e.sync(file)
	before := e.remote.Commits()
	e.reconcile()

	if got := e.reasons("podinfo"); len(got) != 1 || got[0] != ReasonInvalidAnnotations {
		t.Fatalf("ANN-2 reasons = %v", got)
	}
	if len(e.policies()) != 1 || len(e.repos()) != 1 || len(e.automations()) != 1 || e.writes != 0 {
		t.Fatalf("ANN-2 objects changed: %d policies, %d repos, %d automations, %d writes",
			len(e.policies()), len(e.repos()), len(e.automations()), e.writes)
	}
	if e.remote.Commits() != before || !strings.Contains(e.remote.File(file), "$imagepolicy") {
		t.Fatal("ANN-2 Git was changed")
	}
	if len(e.events.events) != 1 || !e.events.events[0].warning {
		t.Fatalf("CTL-10 events = %+v", e.events.events)
	}

	t.Run("ANN-6 an unknown container name is handled the same way", func(t *testing.T) {
		e.push(map[string]string{file: strings.Replace(e.remote.File(file), `automated: "yes"`, `automated: "true"`+"\n    "+P+`containers: "nope"`, 1)})
		e.sync(file)
		e.reconcile()
		if got := e.reasons("podinfo"); len(got) != 1 || got[0] != ReasonInvalidAnnotations || len(e.policies()) != 1 {
			t.Fatalf("reasons = %v, policies = %d", got, len(e.policies()))
		}
	})
}

func TestNameConflict(t *testing.T) {
	const file = "apps/podinfo.yaml"
	theirs := &imagev1.ImagePolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "podinfo-app"},
		Spec:       imagev1.ImagePolicySpec{Policy: imagev1.ImagePolicyChoice{SemVer: &imagev1.SemVerPolicy{Range: "1.x"}}},
	}
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)}, theirs)
	e.reconcile()

	pol := e.policies()["podinfo-app"]
	if flux.IsManaged(pol.Labels) || pol.Spec.Policy.SemVer.Range != "1.x" || len(pol.OwnerReferences) != 0 {
		t.Fatalf("FLX-8 someone else's policy was modified: %+v", pol)
	}
	if got := e.reasons("podinfo"); len(got) != 1 || got[0] != ReasonNameConflict {
		t.Fatalf("FLX-8 reasons = %v", got)
	}
	if e.remote.Commits() != 1 || len(e.automations()) != 0 {
		t.Fatal("FLX-8 a marker for a policy that is not ours must not be committed")
	}
}

func TestGuards(t *testing.T) {
	const file = "apps/podinfo.yaml"

	t.Run("CTL-4 CTL-8 Git and the cluster disagree about the image", func(t *testing.T) {
		e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
		var d appsv1.Deployment
		key := types.NamespacedName{Namespace: "default", Name: "podinfo"}
		_ = e.c.Get(context.Background(), key, &d)
		d.Spec.Template.Spec.Containers[0].Image = "mirror.local/podinfo:6.5.0"
		_ = e.c.Update(context.Background(), &d)

		e.reconcile()
		if got := e.reasons("podinfo"); len(got) != 1 || got[0] != gitops.ReasonImageMismatch {
			t.Fatalf("reasons = %v", got)
		}
		if e.status("podinfo").Reasons[0].Container != "app" {
			t.Errorf("reason is not attributed to the container: %+v", e.status("podinfo").Reasons)
		}
		if e.remote.Commits() != 1 {
			t.Fatal("CTL-4 a marker was committed")
		}
		if len(e.automations()) != 0 {
			t.Fatal("CTL-8 an automation exists with no confirmed marker")
		}
		if pol := e.policies()["podinfo-app"]; pol.Annotations[P+"marked"] != "" {
			t.Fatal("CTL-6 policy marked without a marker")
		}
	})

	t.Run("CTL-5 the Kustomization has not applied the artifact yet", func(t *testing.T) {
		e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
		var ks kustomizev1.Kustomization
		_ = e.c.Get(context.Background(), fluxtest.KustomizationKey, &ks)
		ks.Status.LastAppliedRevision = fluxtest.Revision("0000000000000000000000000000000000000000")
		_ = e.c.Update(context.Background(), &ks)

		res := e.reconcile()
		if got := e.reasons("podinfo"); len(got) != 1 || got[0] != ReasonWaitingForSync || res.RequeueAfter == 0 {
			t.Fatalf("reasons = %v, requeue = %v", got, res.RequeueAfter)
		}
		if e.remote.Commits() != 1 || e.cloned() {
			t.Fatal("Git was touched before sync")
		}
		// The scanner objects do not wait for Git.
		if len(e.policies()) != 1 || len(e.repos()) != 1 {
			t.Fatal("CTL-3 scanner objects should exist regardless of sync")
		}
	})

	t.Run("source discovery reasons surface for automated workloads", func(t *testing.T) {
		e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
		var gr sourcev1.GitRepository
		_ = e.c.Get(context.Background(), fluxtest.GitRepositoryKey, &gr)
		gr.Spec.Reference = &sourcev1.GitRepositoryRef{Tag: "v1.0.0"}
		_ = e.c.Update(context.Background(), &gr)
		e.reconcile()
		if got := e.reasons("podinfo"); len(got) != 1 || got[0] != flux.ReasonUnsupportedRef {
			t.Fatalf("DSC-4 reasons = %v", got)
		}
		if e.cloned() {
			t.Fatal("cloned a source that cannot be written")
		}
	})
}

// Spec: CTL-5. A push that lands after Flux last synced must not be built on,
// even though every status the controller can see still says "in sync".
func TestCommitOnlyOnTheSyncedRevision(t *testing.T) {
	const file = "apps/podinfo.yaml"
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
	// Prime the clone at the synced revision so the check is answered locally.
	e.r.Config.ScanAll = false
	synced := e.remote.SHA()
	if err := e.r.Writer.Repos.Inspect(context.Background(), gitops.RepoRef{URL: e.remote.URL(), Branch: "main"},
		gitops.Credentials{}, synced, func(string, *gitops.Tree) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// A developer turns automation off; Flux has not fetched it yet.
	e.push(map[string]string{file: manifest("podinfo", podinfoImage, tracked)})
	pushed := e.remote.SHA()

	res := e.reconcile()
	if e.remote.SHA() != pushed {
		t.Fatalf("the controller committed on top of an unsynced revision:\n%s", e.remote.File(file))
	}
	if got := e.reasons("podinfo"); len(got) != 1 || got[0] != ReasonWaitingForSync || res.RequeueAfter == 0 {
		t.Fatalf("reasons = %v, requeue = %v", got, res.RequeueAfter)
	}
	// Once Flux catches up the workload is merely tracked; nothing to commit.
	e.sync(file)
	e.reconcile()
	if e.remote.SHA() != pushed || len(e.reasons("podinfo")) != 0 || len(e.automations()) != 0 {
		t.Fatalf("after sync: head moved = %v, reasons = %v", e.remote.SHA() != pushed, e.reasons("podinfo"))
	}
}

func TestOneWorkloadDoesNotBlockAnother(t *testing.T) {
	e := newEnv(t, map[string]string{
		"apps/bad.yaml":  manifest("bad", "busybox:${TAG}", automated),
		"apps/good.yaml": manifest("good", "nginx:1.27.0", automated),
	})
	e.reconcile()
	if got := e.reasons("bad"); len(got) != 1 || got[0] != "Substituted" {
		t.Fatalf("CTL-9 bad reasons = %v", got)
	}
	if got := e.reasons("good"); len(got) != 0 {
		t.Fatalf("CTL-9 good reasons = %v", got)
	}
	if !strings.Contains(e.remote.File("apps/good.yaml"), `{"$imagepolicy": "default:good-app"}`) {
		t.Fatal("CTL-9 the healthy workload was not automated")
	}
	if strings.Contains(e.remote.File("apps/bad.yaml"), "$imagepolicy") {
		t.Fatal("GIT-12 the refused workload was edited")
	}
	if len(e.automations()) != 1 {
		t.Fatalf("automations = %d", len(e.automations()))
	}
	var warned bool
	for _, ev := range e.events.events {
		warned = warned || (ev.workload == "bad" && ev.warning && ev.reason == "Substituted")
	}
	if !warned {
		t.Fatalf("CTL-10 events = %+v", e.events.events)
	}
}

func TestNamespaceScope(t *testing.T) {
	c := Config{ExcludeNamespaces: []string{"kube-system"}}
	if !c.Watches("default") || c.Watches("kube-system") {
		t.Error("CTL-2 exclude list")
	}
	c = Config{WatchNamespaces: []string{"a", "b"}, ExcludeNamespaces: []string{"b"}}
	if !c.Watches("a") || c.Watches("b") || c.Watches("c") {
		t.Error("CTL-2 watch list")
	}

	e := newEnv(t, map[string]string{"apps/podinfo.yaml": manifest("podinfo", podinfoImage, tracked)})
	e.r.Config.ExcludeNamespaces = []string{"default"}
	e.reconcile()
	if len(e.policies()) != 0 {
		t.Fatal("CTL-2 an excluded namespace was reconciled")
	}
}

// Spec: CTL-1.
func TestTriggers(t *testing.T) {
	e := newEnv(t, map[string]string{"apps/podinfo.yaml": manifest("podinfo", podinfoImage, tracked)})
	other := fluxtest.Deployment(t, strings.Replace(manifest("api", "api:1"), "namespace: default", "namespace: team-b", 1))
	sys := fluxtest.Deployment(t, strings.Replace(manifest("dns", "dns:1"), "namespace: default", "namespace: kube-system", 1))
	unrelated := fluxtest.Deployment(t, strings.Replace(manifest("x", "x:1"), "namespace: default", "namespace: team-c", 1))
	unrelated.Labels[flux.KustomizeNameLabel] = "something-else"
	for _, d := range []*appsv1.Deployment{other, sys, unrelated} {
		if err := e.c.Create(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}

	var ks kustomizev1.Kustomization
	_ = e.c.Get(context.Background(), fluxtest.KustomizationKey, &ks)
	got := map[string]bool{}
	for _, req := range e.r.forKustomization(context.Background(), &ks) {
		if req.Namespace != "" {
			t.Errorf("request %v should be keyed by namespace name only", req)
		}
		got[req.Name] = true
	}
	want := map[string]bool{"default": true, "team-b": true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("a Kustomization change should enqueue the namespaces of its Deployments: got %v, want %v", got, want)
	}
	if reqs := e.r.requestsFor("default", "default", "kube-system", ""); len(reqs) != 1 || reqs[0].Name != "default" {
		t.Fatalf("requestsFor = %v", reqs)
	}
}

// Spec: CTL-15 — what Flux's automation pushes is fetched without waiting
// for the source interval.
func TestFetchAfterAutomationPush(t *testing.T) {
	const file = "apps/podinfo.yaml"
	ctx := context.Background()
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
	e.reconcile() // the marker is committed and the automation created
	e.sync(file)

	requestedAt := func() string {
		t.Helper()
		var gr sourcev1.GitRepository
		if err := e.c.Get(ctx, fluxtest.GitRepositoryKey, &gr); err != nil {
			t.Fatal(err)
		}
		return gr.Annotations["reconcile.fluxcd.io/requestedAt"]
	}
	// automationPushes plays image-automation-controller: a commit on the
	// branch, reported in the automation's status.
	automationPushes := func(tag string, at time.Time) string {
		t.Helper()
		e.remote.Push("flux-retro: update images", map[string]string{
			file: regexp.MustCompile(`podinfo:[0-9.]+`).ReplaceAllString(e.remote.File(file), "podinfo:"+tag),
		})
		autos := e.automations()
		if len(autos) != 1 {
			t.Fatalf("automations = %d", len(autos))
		}
		autos[0].Status.LastPushCommit = e.remote.SHA()
		autos[0].Status.LastPushTime = &metav1.Time{Time: at}
		if err := e.c.Update(ctx, &autos[0]); err != nil {
			t.Fatal(err)
		}
		return e.remote.SHA()
	}

	t.Run("a pushed commit the source does not hold is asked for, once", func(t *testing.T) {
		before := requestedAt()
		automationPushes("6.7.1", time.Now())
		e.reconcile()
		first := requestedAt()
		if first == "" || first == before || e.writes != 1 {
			t.Fatalf("requestedAt %q -> %q, %d writes", before, first, e.writes)
		}
		e.reconcile()
		if got := requestedAt(); got != first || e.writes != 0 {
			t.Fatalf("asked again: requestedAt %q -> %q, %d writes", first, got, e.writes)
		}
	})

	t.Run("nothing is asked once the source holds it", func(t *testing.T) {
		before := requestedAt()
		e.sync(file)
		e.reconcile()
		if got := requestedAt(); got != before || e.writes != 0 {
			t.Fatalf("requestedAt %q -> %q, %d writes", before, got, e.writes)
		}
	})

	t.Run("nor when the source has fetched something newer since the push", func(t *testing.T) {
		before := requestedAt()
		pushed := time.Now().Add(-time.Hour)
		automationPushes("6.7.2", pushed)
		e.push(map[string]string{"apps/other.yaml": "# a later commit by someone else\n"})
		var gr sourcev1.GitRepository
		if err := e.c.Get(ctx, fluxtest.GitRepositoryKey, &gr); err != nil {
			t.Fatal(err)
		}
		gr.Status.Artifact = &meta.Artifact{Revision: fluxtest.Revision(e.remote.SHA()), LastUpdateTime: metav1.Time{Time: pushed.Add(time.Minute)}}
		if err := e.c.Update(ctx, &gr); err != nil {
			t.Fatal(err)
		}
		e.reconcile()
		if got := requestedAt(); got != before {
			t.Fatalf("requestedAt %q -> %q", before, got)
		}
	})

	t.Run("an automation flux-retro does not manage is left alone", func(t *testing.T) {
		before := requestedAt()
		foreign := &autov1.ImageUpdateAutomation{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "hand-written"},
			Spec: autov1.ImageUpdateAutomationSpec{
				SourceRef: autov1.CrossNamespaceSourceReference{Kind: "GitRepository", Name: fluxtest.GitRepositoryKey.Name, Namespace: fluxtest.GitRepositoryKey.Namespace},
			},
			Status: autov1.ImageUpdateAutomationStatus{LastPushCommit: strings.Repeat("ab", 20), LastPushTime: &metav1.Time{Time: time.Now().Add(time.Hour)}},
		}
		if err := e.c.Create(ctx, foreign); err != nil {
			t.Fatal(err)
		}
		e.reconcile()
		if got := requestedAt(); got != before {
			t.Fatalf("requestedAt %q -> %q", before, got)
		}
	})
}

// Spec: DSC-15 FLX-10 CTL-11 CTL-15 — commits are pushed with the
// GitRepository that has credentials, and the one the workloads are applied
// from is the one asked to fetch them.
func TestPushWithAnotherGitRepository(t *testing.T) {
	const file = "apps/podinfo.yaml"
	ctx := context.Background()
	pushKey := types.NamespacedName{Namespace: fluxtest.GitRepositoryKey.Namespace, Name: "fleet-push"}
	requestedAt := func(e *env, key types.NamespacedName) string {
		t.Helper()
		var gr sourcev1.GitRepository
		if err := e.c.Get(ctx, key, &gr); err != nil {
			t.Fatal(err)
		}
		return gr.Annotations["reconcile.fluxcd.io/requestedAt"]
	}

	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)}, fluxtest.Secret("fleet-push-auth", nil))
	push := fluxtest.GitRepository(e.remote.URL(), e.remote.SHA())
	push.Name = pushKey.Name
	push.Spec.SecretRef = &meta.LocalObjectReference{Name: "fleet-push-auth"}
	if err := e.c.Create(ctx, push); err != nil {
		t.Fatal(err)
	}

	e.reconcile() // the marker is committed, with the other one's credentials
	if !strings.Contains(e.remote.File(file), "$imagepolicy") {
		t.Fatalf("no marker committed:\n%s", e.remote.File(file))
	}
	if requestedAt(e, fluxtest.GitRepositoryKey) == "" || requestedAt(e, pushKey) != "" {
		t.Fatalf("after flux-retro's commit: reader asked %q, pusher asked %q", requestedAt(e, fluxtest.GitRepositoryKey), requestedAt(e, pushKey))
	}
	e.sync(file)

	autos := e.automations()
	if len(autos) != 1 {
		t.Fatalf("automations = %d", len(autos))
	}
	a := autos[0]
	if a.Name != flux.AutomationName(fluxtest.GitRepositoryKey) || a.Spec.SourceRef.Name != pushKey.Name ||
		a.Annotations[e.r.Builder.AppliedFromKey()] != fluxtest.GitRepositoryKey.String() {
		t.Fatalf("automation %s: sourceRef %+v, annotations %v", a.Name, a.Spec.SourceRef, a.Annotations)
	}

	// image-automation-controller pushes: the reader is asked to fetch.
	before := requestedAt(e, fluxtest.GitRepositoryKey)
	e.remote.Push("flux-retro: update images", map[string]string{
		file: regexp.MustCompile(`podinfo:[0-9.]+`).ReplaceAllString(e.remote.File(file), "podinfo:6.7.1"),
	})
	a.Status.LastPushCommit = e.remote.SHA()
	a.Status.LastPushTime = &metav1.Time{Time: time.Now()}
	if err := e.c.Update(ctx, &a); err != nil {
		t.Fatal(err)
	}
	e.reconcile()
	if got := requestedAt(e, fluxtest.GitRepositoryKey); got == before || requestedAt(e, pushKey) != "" {
		t.Fatalf("after the automation's push: reader %q -> %q, pusher asked %q", before, got, requestedAt(e, pushKey))
	}

	// The pusher goes away: the automation goes back to the reader.
	if err := e.c.Delete(ctx, push); err != nil {
		t.Fatal(err)
	}
	e.sync(file)
	e.reconcile()
	autos = e.automations()
	if len(autos) != 1 || autos[0].Spec.SourceRef.Name != fluxtest.GitRepositoryKey.Name || autos[0].Annotations[e.r.Builder.AppliedFromKey()] != "" {
		t.Fatalf("automations = %+v", autos)
	}
}

// Spec: CTL-1 CTL-15 — a status-only update of an automation wakes the
// controller only when it reports a new push.
func TestAutomationPushedTrigger(t *testing.T) {
	auto := func(commit string) *autov1.ImageUpdateAutomation {
		return &autov1.ImageUpdateAutomation{Status: autov1.ImageUpdateAutomationStatus{LastPushCommit: commit}}
	}
	for name, c := range map[string]struct {
		was, is client.Object
		want    bool
	}{
		"first push":                {auto(""), auto("aaa"), true},
		"another push":              {auto("aaa"), auto("bbb"), true},
		"a run that pushed nothing": {auto("aaa"), auto("aaa"), false},
		"never pushed":              {auto(""), auto(""), false},
		"not an automation":         {&appsv1.Deployment{}, &appsv1.Deployment{}, false},
	} {
		if got := automationPushed(ctrlevent.UpdateEvent{ObjectOld: c.was, ObjectNew: c.is}); got != c.want {
			t.Errorf("%s: automationPushed = %v, want %v", name, got, c.want)
		}
	}
}

// Spec: CTL-12.
func TestLockedWorkload(t *testing.T) {
	const file = "apps/podinfo.yaml"
	const marker = ` # {"$imagepolicy": "default:podinfo-app"}`
	locked := P + `locked: "true"`
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
	e.sync(file)
	e.reconcile()
	if !strings.Contains(e.remote.File(file), "$imagepolicy") || len(e.automations()) != 1 {
		t.Fatalf("setup: not automated:\n%s", e.remote.File(file))
	}

	t.Run("locking removes the marker and the automation, keeps the scanner", func(t *testing.T) {
		e.push(map[string]string{file: manifest("podinfo", podinfoImage+marker, automated, locked)})
		e.sync(file)
		before := e.remote.Commits()
		e.reconcile()
		if e.remote.Commits() != before+1 || strings.Contains(e.remote.File(file), "$imagepolicy") {
			t.Fatalf("marker not removed:\n%s", e.remote.File(file))
		}
		if !strings.Contains(e.remote.File(file), `locked: "true"`) || !strings.Contains(e.remote.File(file), `automated: "true"`) {
			t.Fatalf("annotations were touched:\n%s", e.remote.File(file))
		}
		if pol, ok := e.policies()["podinfo-app"]; !ok || pol.Annotations[P+"marked"] != "" {
			t.Errorf("policy = %v, annotations %v", ok, pol.Annotations)
		}
		if len(e.automations()) != 0 || len(e.repos()) != 1 {
			t.Errorf("automations = %d, repos = %d", len(e.automations()), len(e.repos()))
		}
	})
	t.Run("a locked workload stays unmarked", func(t *testing.T) {
		e.sync(file)
		before := e.remote.Commits()
		e.reconcile()
		if e.remote.Commits() != before {
			t.Fatalf("commits %d -> %d", before, e.remote.Commits())
		}
	})
	t.Run("unlocking automates it again", func(t *testing.T) {
		e.push(map[string]string{file: manifest("podinfo", podinfoImage, automated)})
		e.sync(file)
		e.reconcile()
		if !strings.Contains(e.remote.File(file), "$imagepolicy") {
			t.Fatalf("marker not restored:\n%s", e.remote.File(file))
		}
		e.sync(file)
		e.reconcile()
		if len(e.automations()) != 1 {
			t.Errorf("automations = %d", len(e.automations()))
		}
	})
}

// Spec: CTL-14 — a Git failure is retried without waiting for the cluster to
// change.
func TestGitFailureIsRetried(t *testing.T) {
	const file = "apps/podinfo.yaml"
	e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
	e.sync(file)

	away := e.remote.Dir + ".away"
	if err := os.Rename(e.remote.Dir, away); err != nil {
		t.Fatal(err)
	}
	res := e.reconcile()
	if got := e.reasons("podinfo"); !slices.Contains(got, ReasonGitError) {
		t.Fatalf("reasons = %v, want %s", got, ReasonGitError)
	}
	if res.RequeueAfter != gitRetry {
		t.Fatalf("RequeueAfter = %v, want %v: nothing else would bring the workload back", res.RequeueAfter, gitRetry)
	}

	if err := os.Rename(away, e.remote.Dir); err != nil {
		t.Fatal(err)
	}
	res = e.reconcile()
	if !strings.Contains(e.remote.File(file), "$imagepolicy") {
		t.Fatalf("the retry did not commit the marker:\n%s", e.remote.File(file))
	}
	if slices.Contains(e.reasons("podinfo"), ReasonGitError) {
		t.Errorf("reasons after recovery = %v", e.reasons("podinfo"))
	}
}
