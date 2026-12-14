package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/gittest"
	"github.com/kingdonb/flux-retro/internal/status"
)

const P = annotations.DefaultPrefix + "/"

func manifest(name, namespace, image string, ann ...string) string {
	a := ""
	if len(ann) > 0 {
		a = "  annotations:\n"
		for _, line := range ann {
			a += "    " + line + "\n"
		}
	}
	return `apiVersion: apps/v1
kind: Deployment
metadata:
  name: ` + name + `
  namespace: ` + namespace + `
` + a + `spec:
  template:
    spec:
      containers:
        - name: app
          image: ` + image + `
`
}

// headerAuth signs a request in as whoever X-Test-User names.
type headerAuth struct{}

func (headerAuth) Session(r *http.Request) (*auth.Session, bool) {
	name := r.Header.Get("X-Test-User")
	if name == "" {
		return nil, false
	}
	return &auth.Session{
		User: auth.User{Username: name + "@example.com", Name: strings.ToUpper(name[:1]) + name[1:], Email: name + "@example.com"},
		CSRF: "csrf-" + name,
	}, true
}
func (headerAuth) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/login", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "login page") })
}
func (headerAuth) Disabled() bool { return false }

// tableAuthz: jane may see and change everything in default; bob may only
// look; helen sees only the namespace charts; nobody else sees anything.
// Ivy sees and patches Deployments, HelmReleases and charts, and sees no
// other kind of workload.
// team-b is invisible to bob.
type tableAuthz struct{}

func (tableAuthz) CanView(_ context.Context, u auth.User, ns string) bool {
	switch u.Username {
	case "jane@example.com", "dana@example.com", "cora@example.com", "pat@example.com", "ivy@example.com":
		return true
	case "bob@example.com":
		return ns == "default"
	case "helen@example.com":
		return ns == "charts"
	}
	return false
}

// Nobody but jane and bob sees a kind other than a Deployment, a chart or a
// FluxInstance; dana and cora see those as they see Deployments. Pat sees
// and patches Deployments only (AUTHZ-7).
func (a tableAuthz) CanViewKind(ctx context.Context, u auth.User, kind, ns string) bool {
	switch kind {
	case flux.KindStatefulSet, flux.KindDaemonSet, flux.KindCronJob:
		return u.Username != "pat@example.com" && u.Username != "ivy@example.com" && a.CanView(ctx, u, ns)
	}
	return a.CanView(ctx, u, ns)
}
func (tableAuthz) CanWrite(_ context.Context, u auth.User, ns, name string) bool {
	if u.Username == "pat@example.com" || u.Username == "ivy@example.com" {
		return true
	}
	return u.Username == "jane@example.com" || u.Username == "dana@example.com" || u.Username == "cora@example.com"
}

// Dana may patch Deployments but no HelmRelease.
func (tableAuthz) CanWriteRelease(_ context.Context, u auth.User, ns, name string) bool {
	return u.Username == "jane@example.com" || u.Username == "ivy@example.com"
}

// Jane may patch every chart and FluxInstance; Dana none. Cora may patch
// charts and Deployments, and no HelmRelease.
func (tableAuthz) CanWriteKind(_ context.Context, u auth.User, kind, ns, name string) bool {
	return u.Username == "jane@example.com" || u.Username == "cora@example.com" || u.Username == "ivy@example.com"
}

type env struct {
	t      *testing.T
	remote *gittest.Remote
	c      client.Client
	s      *Server
	srv    *httptest.Server
	now    time.Time
}

func ready(status metav1.ConditionStatus, reason, message string) []metav1.Condition {
	return []metav1.Condition{{Type: "Ready", Status: status, Reason: reason, Message: message}}
}

func policy(name, repo, latest string, conditions []metav1.Condition) *imagev1.ImagePolicy {
	p := &imagev1.ImagePolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: flux.ManagedLabels},
		Spec:       imagev1.ImagePolicySpec{ImageRepositoryRef: meta.NamespacedObjectReference{Name: repo}},
		Status:     imagev1.ImagePolicyStatus{Conditions: conditions},
	}
	if latest != "" {
		p.Status.LatestRef = &imagev1.ImageRef{Name: "img", Tag: latest}
	}
	return p
}

func repository(name string, tags []string, conditions []metav1.Condition) *imagev1.ImageRepository {
	r := &imagev1.ImageRepository{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: flux.ManagedLabels},
		Status:     imagev1.ImageRepositoryStatus{Conditions: conditions},
	}
	if tags != nil {
		r.Status.LastScanResult = &imagev1.ScanResult{LatestTags: tags, TagCount: len(tags), ScanTime: metav1.Now()}
	}
	return r
}

var files = map[string]string{
	"apps/plain.yaml":     manifest("plain", "default", "nginx:1.25.0"),
	"apps/behind.yaml":    manifest("behind", "default", "ghcr.io/stefanprodan/podinfo:6.5.0", P+`automated: "false"`, P+`policy: "semver:^6.0.0"`),
	"apps/current.yaml":   manifest("current", "default", "redis:7.2.4", P+`automated: "false"`),
	"apps/auto.yaml":      manifest("auto", "default", "ghcr.io/org/api:1.0.0 # {\"$imagepolicy\": \"default:auto-app\"}", P+`automated: "true"`),
	"apps/broken.yaml":    manifest("broken", "default", "private.example.com/app:1", P+`automated: "false"`),
	"apps/fresh.yaml":     manifest("fresh", "default", "busybox:1.36", P+`automated: "false"`),
	"apps/invalid.yaml":   manifest("invalid", "default", "busybox:1.36", P+`automated: "maybe"`),
	"apps/theirs.yaml":    manifest("theirs", "default", "envoy:v1.30.0 # {\"$imagepolicy\": \"flux-system:handwritten\"}"),
	"apps/elsewhere.yaml": manifest("elsewhere", "team-b", "api:1"),
	"apps/system.yaml":    manifest("coredns", "kube-system", "coredns:1"),
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, now: time.Now()}
	e.remote = gittest.New(t, files)
	sha := e.remote.SHA()

	objs := []client.Object{
		fluxtest.GitRepository(e.remote.URL(), sha),
		fluxtest.Kustomization("./apps", sha),
		policy("behind-app", "podinfo", "6.7.1", ready(metav1.ConditionTrue, "Succeeded", "")),
		repository("podinfo", []string{"sha256-ff3d3e14728f75476ed4d43c14f80d52d81d36bc16906843463d464c6146f0d8", "6.7.1", "6.7.0", "6.6.3"}, ready(metav1.ConditionTrue, "Succeeded", "")),
		policy("current-app", "redis", "7.2.4", ready(metav1.ConditionTrue, "Succeeded", "")),
		repository("redis", []string{"7.2.4"}, nil),
		policy("auto-app", "api", "1.2.0", nil),
		repository("api", []string{"1.2.0", "1.1.0"}, nil),
		policy("broken-app", "private", "", ready(metav1.ConditionFalse, "DependencyNotReady", "repository not ready")),
		repository("private", nil, ready(metav1.ConditionFalse, "AuthenticationFailed", "401 Unauthorized")),
		policy("fresh-app", "busybox", "", ready(metav1.ConditionFalse, "Progressing", "reconciliation in progress")),
		repository("busybox", nil, nil),
	}
	for _, content := range files {
		objs = append(objs, fluxtest.Deployment(t, content))
	}
	unmanaged := fluxtest.Deployment(t, manifest("manual", "default", "busybox:1"))
	unmanaged.Labels = nil
	objs = append(objs, unmanaged)

	e.c = fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(objs...).Build()
	st := &status.Store{}
	w := status.Workload{}
	w.Add("app", "ForeignMarker", "already has a marker")
	st.Set(types.NamespacedName{Namespace: "default", Name: "theirs"}, w)

	e.s = &Server{
		Reader: e.c, Client: e.c, APIReader: e.c,
		Watches: func(ns string) bool { return ns != "kube-system" },
		Status:  st,
		Writer:  &gitops.Writer{Repos: &gitops.Repos{WorkDir: t.TempDir(), Bot: gitops.Identity{Name: "flux-retro", Email: "bot@example.com"}}},
		Authn:   headerAuth{}, Authz: tableAuthz{},
		UI: fstest.MapFS{
			"index.html": {Data: []byte("<!doctype html><title>flux-retro</title>")},
			"app.js":     {Data: []byte("console.log('hi')")},
		},
		Log: logr.Discard(),
		now: func() time.Time { return e.now },
	}
	e.srv = httptest.NewServer(e.s.Handler())
	t.Cleanup(e.srv.Close)
	return e
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (r response) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("not JSON (%d): %s", r.status, r.body)
	}
	return m
}

func (r response) errorCode(t *testing.T) string {
	t.Helper()
	e, _ := r.json(t)["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// do sends a request. user "" is anonymous; mutating requests carry the
// user's CSRF token unless headers override it.
func (e *env) do(method, path, user string, body any, headers ...string) response {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if user != "" {
		req.Header.Set("X-Test-User", user)
		req.Header.Set("X-CSRF-Token", "csrf-"+user)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i+1] == "" {
			req.Header.Del(headers[i])
		} else {
			req.Header.Set(headers[i], headers[i+1])
		}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return response{resp.StatusCode, resp.Header, raw}
}

func (e *env) workloads(user string) map[string]Workload {
	e.t.Helper()
	r := e.do("GET", "/api/v1/workloads", user, nil)
	if r.status != http.StatusOK {
		e.t.Fatalf("list = %d: %s", r.status, r.body)
	}
	var out struct{ Workloads []Workload }
	if err := json.Unmarshal(r.body, &out); err != nil {
		e.t.Fatal(err)
	}
	m := map[string]Workload{}
	for _, w := range out.Workloads {
		m[w.Namespace+"/"+w.Name] = w
	}
	return m
}

func (e *env) sync(paths ...string) {
	e.t.Helper()
	var manifests []string
	for _, p := range paths {
		manifests = append(manifests, e.remote.File(p))
	}
	fluxtest.Sync(e.t, e.c, e.remote.SHA(), manifests...)
}

const automationPath = "/api/v1/workloads/default/%s/automation"

func auto(name string) string  { return strings.Replace(automationPath, "%s", name, 1) }
func image(name string) string { return "/api/v1/workloads/default/" + name + "/image" }

func TestReadEndpoints(t *testing.T) {
	e := newEnv(t)

	t.Run("WEB-1 me", func(t *testing.T) {
		m := e.do("GET", "/api/v1/me", "jane", nil).json(t)
		if m["username"] != "jane@example.com" || m["name"] != "Jane" || m["csrfToken"] != "csrf-jane" || m["authDisabled"] != false {
			t.Fatalf("me = %v", m)
		}
	})

	t.Run("WEB-2 the workload view", func(t *testing.T) {
		ws := e.workloads("jane")
		w := ws["default/behind"]
		src := w.Source
		if !src.Writable || src.Kustomization != "flux-system/apps" || src.GitRepository != "flux-system/fleet" ||
			src.URL != e.remote.URL() || src.Branch != "main" || src.Path != "./apps" {
			t.Errorf("source = %+v", src)
		}
		if !w.Tracked || w.Automated || !w.InSync || !w.CanWrite {
			t.Errorf("flags = %+v", w)
		}
		c := w.Containers[0]
		if c.Name != "app" || c.Image != "ghcr.io/stefanprodan/podinfo" || c.Tag != "6.5.0" || !c.Selected ||
			c.Policy != "semver:^6.0.0" || c.PolicyDefaulted || c.LastScan == nil {
			t.Errorf("container = %+v", c)
		}
		if d := ws["default/current"].Containers[0]; d.Policy != "semver:*" || !d.PolicyDefaulted {
			t.Errorf("defaulted policy = %+v", d)
		}
		if got := ws["default/theirs"].Reasons; len(got) != 1 || got[0].Reason != "ForeignMarker" || got[0].Container != "app" {
			t.Errorf("CTL-10 reasons = %+v", got)
		}
		if u := ws["default/manual"].Source; u.Writable || u.Reason != flux.ReasonUnmanaged {
			t.Errorf("DSC-1 unmanaged source = %+v", u)
		}
		if _, ok := ws["kube-system/coredns"]; ok {
			t.Error("CTL-2 an excluded namespace is listed")
		}
		if ws["default/invalid"].Invalid == "" || ws["default/invalid"].Tracked {
			t.Errorf("ANN-2 invalid = %+v", ws["default/invalid"])
		}
	})

	t.Run("WEB-3 container status", func(t *testing.T) {
		ws := e.workloads("jane")
		want := map[string]string{
			"plain": StatusUntracked, "behind": StatusUpdateAvailable, "current": StatusUpToDate,
			"auto": StatusAutomated, "broken": StatusError, "fresh": StatusScanning,
		}
		for name, status := range want {
			if got := ws["default/"+name].Containers[0].Status; got != status {
				t.Errorf("%s: status = %q, want %q", name, got, status)
			}
		}
		b := ws["default/behind"].Containers[0]
		if b.Latest != "6.7.1" || strings.Join(b.Candidates, ",") != "6.7.1,6.7.0,6.6.3" {
			t.Errorf("latest = %q, candidates = %v (want latest first, no duplicates, no signature tag: FLX-20)", b.Latest, b.Candidates)
		}
		if msg := ws["default/broken"].Containers[0].Message; msg != "401 Unauthorized" {
			t.Errorf("error message = %q, want the repository's", msg)
		}
		if a := ws["default/auto"].Containers[0]; a.Latest != "1.2.0" || a.Tag != "1.0.0" {
			t.Errorf("automated container = %+v", a)
		}
	})

	t.Run("AUTHZ-1 AUTHZ-2 visibility and write permission follow the authorizer", func(t *testing.T) {
		jane, bob := e.workloads("jane"), e.workloads("bob")
		if _, ok := jane["team-b/elsewhere"]; !ok {
			t.Error("jane should see team-b")
		}
		if _, ok := bob["team-b/elsewhere"]; ok {
			t.Error("bob sees a namespace he may not list")
		}
		if !jane["default/behind"].CanWrite || bob["default/behind"].CanWrite {
			t.Error("canWrite is wrong")
		}
		if got := e.workloads("mallory"); len(got) != 0 {
			t.Errorf("mallory sees %d workloads", len(got))
		}
	})
}

func TestAuthentication(t *testing.T) {
	e := newEnv(t)

	t.Run("AUTH-6 the API answers 401 with JSON", func(t *testing.T) {
		for _, path := range []string{"/api/v1/me", "/api/v1/workloads"} {
			r := e.do("GET", path, "", nil)
			if r.status != http.StatusUnauthorized || r.errorCode(t) != "Unauthenticated" {
				t.Errorf("%s = %d %s", path, r.status, r.body)
			}
		}
		r := e.do("PUT", auto("behind"), "", map[string]any{"automated": true})
		if r.status != http.StatusUnauthorized {
			t.Errorf("anonymous write = %d", r.status)
		}
	})
	t.Run("AUTH-6 pages redirect to login and back", func(t *testing.T) {
		r := e.do("GET", "/?q=prod", "", nil)
		if r.status != http.StatusFound || r.header.Get("Location") != "/auth/login?return_to=%2F%3Fq%3Dprod" {
			t.Fatalf("%d -> %q", r.status, r.header.Get("Location"))
		}
		r = e.do("GET", "/", "jane", nil)
		if r.status != http.StatusOK || !strings.Contains(string(r.body), "flux-retro") {
			t.Fatalf("signed-in page = %d", r.status)
		}
	})
	t.Run("AUTH-7 writes need the session's CSRF token", func(t *testing.T) {
		before := e.remote.SHA()
		body := map[string]any{"automated": true}
		for name, token := range map[string]string{"missing": "", "wrong": "csrf-bob", "guessable": "csrf"} {
			r := e.do("PUT", auto("behind"), "jane", body, "X-CSRF-Token", token)
			if r.status != http.StatusForbidden || r.errorCode(t) != "CSRF" {
				t.Errorf("%s token: %d %s", name, r.status, r.body)
			}
		}
		for _, m := range []string{"DELETE"} {
			if r := e.do(m, auto("behind"), "jane", nil, "X-CSRF-Token", ""); r.status != http.StatusForbidden {
				t.Errorf("%s without token = %d", m, r.status)
			}
		}
		if r := e.do("POST", image("behind"), "jane", map[string]string{"container": "app", "tag": "6.7.1"}, "X-CSRF-Token", ""); r.status != http.StatusForbidden {
			t.Errorf("image without token = %d", r.status)
		}
		if e.remote.SHA() != before {
			t.Fatal("a commit was made without a CSRF token")
		}
		// Reads do not need it.
		if r := e.do("GET", "/api/v1/workloads", "jane", nil, "X-CSRF-Token", ""); r.status != http.StatusOK {
			t.Errorf("read without token = %d", r.status)
		}
	})
}

func TestSetAutomation(t *testing.T) {
	e := newEnv(t)
	const file = "apps/behind.yaml"

	var commit string
	t.Run("WEB-4 GIT-10 ticking the box commits annotation and marker as the user", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("PUT", auto("behind"), "jane", map[string]any{"automated": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		commit, _ = r.json(t)["commit"].(string)
		if commit != e.remote.SHA() || e.remote.Commits() != n+1 {
			t.Fatalf("commit = %q, head = %q", commit, e.remote.SHA())
		}
		want := manifest("behind", "default",
			`ghcr.io/stefanprodan/podinfo:6.5.0 # {"$imagepolicy": "default:behind-app"}`,
			P+`automated: "true"`, P+`policy: "semver:^6.0.0"`)
		if got := e.remote.File(file); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		head := e.remote.Head()
		if head.Author.Name != "Jane" || head.Author.Email != "jane@example.com" || head.Committer.Name != "flux-retro" {
			t.Errorf("GIT-4 author = %s <%s>, committer = %s", head.Author.Name, head.Author.Email, head.Committer.Name)
		}
		if !strings.Contains(head.Message, "flux-retro: automate default/behind\n") ||
			!strings.Contains(head.Message, "Requested-by: Jane <jane@example.com>") {
			t.Errorf("GIT-5 message = %q", head.Message)
		}
	})

	t.Run("WEB-9 CTL-11 the change is pending and a reconcile was requested", func(t *testing.T) {
		var gr sourcev1.GitRepository
		_ = e.c.Get(context.Background(), fluxtest.GitRepositoryKey, &gr)
		if gr.Annotations["reconcile.fluxcd.io/requestedAt"] == "" {
			t.Error("no reconcile requested")
		}
		w := e.workloads("jane")["default/behind"]
		if w.Pending == nil || w.Pending.Action != "automate" || w.Pending.Commit != commit {
			t.Fatalf("pending = %+v", w.Pending)
		}
		if w.Automated {
			t.Fatal("the live workload should not be automated before Flux syncs")
		}
		if e.workloads("bob")["default/behind"].Pending == nil {
			t.Error("pending changes should be visible to every viewer")
		}
	})

	t.Run("WEB-9 pending clears once the live workload reflects the change", func(t *testing.T) {
		e.sync(file)
		w := e.workloads("jane")["default/behind"]
		if w.Pending != nil || !w.Automated {
			t.Fatalf("pending = %+v, automated = %v", w.Pending, w.Automated)
		}
	})

	t.Run("WEB-8 repeating the request changes nothing and answers 200", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("PUT", auto("behind"), "jane", map[string]any{"automated": true})
		if r.status != http.StatusOK || r.json(t)["changed"] != false || e.remote.Commits() != n {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if e.workloads("jane")["default/behind"].Pending != nil {
			t.Error("a no-op left a pending change")
		}
	})

	t.Run("UI-6 WEB-4 editing the policy rewrites only the policy annotation", func(t *testing.T) {
		r := e.do("PUT", auto("behind"), "jane", map[string]any{"automated": true, "policy": "semver:~6.5"})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		got := e.remote.File(file)
		if !strings.Contains(got, P+`policy: "semver:~6.5"`) || !strings.Contains(got, `{"$imagepolicy": "default:behind-app"}`) {
			t.Fatalf("remote file:\n%s", got)
		}
		e.sync(file)
		// Asking for the default removes the annotation rather than spelling it out.
		r = e.do("PUT", auto("behind"), "jane", map[string]any{"automated": true, "policy": "semver:*"})
		if r.status != http.StatusAccepted || strings.Contains(e.remote.File(file), P+"policy") {
			t.Fatalf("ANN-15 status = %d\n%s", r.status, e.remote.File(file))
		}
		e.sync(file)
	})

	t.Run("WEB-4 unticking removes the marker and keeps tracking", func(t *testing.T) {
		r := e.do("PUT", auto("behind"), "jane", map[string]any{"automated": false})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		want := manifest("behind", "default", "ghcr.io/stefanprodan/podinfo:6.5.0", P+`automated: "false"`)
		if got := e.remote.File(file); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		if !strings.Contains(e.remote.Head().Message, "stop automating default/behind") {
			t.Errorf("message = %q", e.remote.Head().Message)
		}
		e.sync(file)
	})

	t.Run("WEB-4 automated=false on an untracked workload starts tracking", func(t *testing.T) {
		r := e.do("PUT", auto("plain"), "jane", map[string]any{"automated": false, "policy": "semver:^1.25"})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		want := manifest("plain", "default", "nginx:1.25.0", P+`automated: "false"`, P+`policy: "semver:^1.25"`)
		if got := e.remote.File("apps/plain.yaml"); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		if p := e.workloads("jane")["default/plain"].Pending; p == nil || p.Action != "track" {
			t.Fatalf("pending = %+v", p)
		}
	})

	t.Run("WEB-5 untrack removes every annotation of ours and the marker", func(t *testing.T) {
		r := e.do("DELETE", auto("auto"), "jane", nil)
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got := e.remote.File("apps/auto.yaml"); got != manifest("auto", "default", "ghcr.io/org/api:1.0.0") {
			t.Fatalf("remote file:\n%s", got)
		}
		if p := e.workloads("jane")["default/auto"].Pending; p == nil || p.Action != "untrack" {
			t.Fatalf("pending = %+v", p)
		}
		e.sync("apps/auto.yaml")
		if w := e.workloads("jane")["default/auto"]; w.Pending != nil || w.Tracked {
			t.Fatalf("after sync: %+v", w)
		}
	})

	t.Run("WEB-9 a pending change is forgotten after ten minutes", func(t *testing.T) {
		if e.workloads("jane")["default/plain"].Pending == nil {
			t.Fatal("setup: plain should still be pending")
		}
		e.now = e.now.Add(11 * time.Minute)
		if p := e.workloads("jane")["default/plain"].Pending; p != nil {
			t.Fatalf("pending = %+v", p)
		}
	})
}

func TestSetImage(t *testing.T) {
	e := newEnv(t)

	t.Run("WEB-6 GIT-11 update now commits the chosen tag", func(t *testing.T) {
		r := e.do("POST", image("behind"), "jane", map[string]string{"container": "app", "tag": "6.7.1"})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got := e.remote.File("apps/behind.yaml"); !strings.Contains(got, "image: ghcr.io/stefanprodan/podinfo:6.7.1\n") {
			t.Fatalf("remote file:\n%s", got)
		}
		if msg := e.remote.Head().Message; !strings.Contains(msg, "flux-retro: update default/behind app to 6.7.1") {
			t.Errorf("message = %q", msg)
		}
		w := e.workloads("jane")["default/behind"]
		if w.Pending == nil || w.Pending.Action != "update" {
			t.Fatalf("pending = %+v", w.Pending)
		}
		e.sync("apps/behind.yaml")
		w = e.workloads("jane")["default/behind"]
		if w.Pending != nil || w.Containers[0].Tag != "6.7.1" || w.Containers[0].Status != StatusUpToDate {
			t.Fatalf("after sync: %+v", w)
		}
	})
	t.Run("WEB-6 refused for an automated workload", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("POST", image("auto"), "jane", map[string]string{"container": "app", "tag": "1.2.0"})
		if r.status != http.StatusConflict || r.errorCode(t) != "Automated" || e.remote.Commits() != n {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})
	t.Run("WEB-6 works on an untracked workload too", func(t *testing.T) {
		r := e.do("POST", image("plain"), "jane", map[string]string{"container": "app", "tag": "1.27.3"})
		if r.status != http.StatusAccepted || !strings.Contains(e.remote.File("apps/plain.yaml"), "image: nginx:1.27.3\n") {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})
}

func TestWriteValidation(t *testing.T) {
	e := newEnv(t)
	before := e.remote.SHA()
	on := map[string]any{"automated": true}

	cases := []struct {
		name           string
		method, path   string
		user           string
		body           any
		status         int
		code           string
		contentTypeOff bool
	}{
		{"WEB-7 unknown workload", "PUT", auto("nope"), "jane", on, 404, "NotFound", false},
		{"WEB-7 excluded namespace", "PUT", "/api/v1/workloads/kube-system/coredns/automation", "jane", on, 404, "NotFound", false},
		{"AUTHZ-1 a namespace the user cannot see looks absent", "PUT", "/api/v1/workloads/team-b/elsewhere/automation", "bob", on, 404, "NotFound", false},
		{"AUTHZ-2 a viewer cannot write", "PUT", auto("behind"), "bob", on, 403, "Forbidden", false},
		{"AUTHZ-2 a viewer cannot untrack", "DELETE", auto("behind"), "bob", nil, 403, "Forbidden", false},
		{"AUTHZ-2 a viewer cannot set a tag", "POST", image("behind"), "bob", map[string]string{"container": "app", "tag": "6.7.1"}, 403, "Forbidden", false},
		{"WEB-7 DSC-1 no writable source", "PUT", auto("manual"), "jane", on, 409, flux.ReasonUnmanaged, false},
		{"WEB-7 ANN-13 invalid policy", "PUT", auto("behind"), "jane", map[string]any{"automated": true, "policy": "newest"}, 400, "InvalidAnnotations", false},
		{"WEB-7 ANN-7 semver without a range", "PUT", auto("behind"), "jane", map[string]any{"automated": true, "policy": "semver:"}, 400, "InvalidAnnotations", false},
		{"WEB-7 automated is required", "PUT", auto("behind"), "jane", map[string]any{"policy": "semver:^6"}, 400, "BadRequest", false},
		{"WEB-7 unknown field", "PUT", auto("behind"), "jane", map[string]any{"automated": true, "force": true}, 400, "BadRequest", false},
		{"WEB-7 not JSON", "PUT", auto("behind"), "jane", "automated=true", 400, "BadRequest", false},
		{"WEB-7 trailing data", "PUT", auto("behind"), "jane", `{"automated":true}{"automated":false}`, 400, "BadRequest", false},
		{"WEB-7 wrong content type", "PUT", auto("behind"), "jane", `{"automated":true}`, 400, "BadRequest", true},
		{"WEB-7 oversized body", "PUT", auto("behind"), "jane", `{"automated":true,"policy":"` + strings.Repeat("x", 70<<10) + `"}`, 400, "BadRequest", false},
		{"WEB-7 GIT-11 invalid tag", "POST", image("behind"), "jane", map[string]string{"container": "app", "tag": "6.7.1 # oops"}, 400, "InvalidTag", false},
		{"WEB-7 empty tag", "POST", image("behind"), "jane", map[string]string{"container": "app"}, 400, "InvalidTag", false},
		{"WEB-7 unknown container", "POST", image("behind"), "jane", map[string]string{"container": "ghost", "tag": "1"}, 400, "BadRequest", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var headers []string
			if c.contentTypeOff {
				headers = []string{"Content-Type", "text/plain"}
			}
			r := e.do(c.method, c.path, c.user, c.body, headers...)
			if r.status != c.status || r.errorCode(t) != c.code {
				t.Fatalf("got %d %s, want %d %s\n%s", r.status, r.errorCode(t), c.status, c.code, r.body)
			}
		})
	}
	if e.remote.SHA() != before {
		t.Fatal("WEB-7 a rejected request reached Git")
	}

	t.Run("WEB-8 GIT-12 a refusal from the Git layers answers 422 with reasons", func(t *testing.T) {
		r := e.do("PUT", auto("theirs"), "jane", on)
		if r.status != http.StatusUnprocessableEntity || r.errorCode(t) != "ForeignMarker" {
			t.Fatalf("got %d: %s", r.status, r.body)
		}
		reasons, _ := r.json(t)["error"].(map[string]any)["reasons"].([]any)
		if len(reasons) != 1 || reasons[0].(map[string]any)["container"] != "app" {
			t.Fatalf("reasons = %v", reasons)
		}
		if e.remote.SHA() != before || e.workloads("jane")["default/theirs"].Pending != nil {
			t.Fatal("a refused change was committed or left pending")
		}
	})
	t.Run("WEB-8 CTL-4 the live image must match Git when automating from the UI", func(t *testing.T) {
		e.remote.Push("bump", map[string]string{"apps/current.yaml": manifest("current", "default", "redis:7.4.0", P+`automated: "false"`)})
		r := e.do("PUT", auto("current"), "jane", on)
		if r.status != http.StatusUnprocessableEntity || r.errorCode(t) != gitops.ReasonImageMismatch {
			t.Fatalf("got %d: %s", r.status, r.body)
		}
	})
	t.Run("WEB-7 unknown API paths are JSON 404s", func(t *testing.T) {
		r := e.do("GET", "/api/v1/nope", "jane", nil)
		if r.status != http.StatusNotFound || r.errorCode(t) != "NotFound" {
			t.Fatalf("got %d: %s", r.status, r.body)
		}
	})
}

// Spec: WEB-10.
func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ path, user string }{
		{"/", "jane"}, {"/", ""}, {"/api/v1/me", "jane"}, {"/api/v1/me", ""}, {"/static/app.js", ""}, {"/auth/login", ""}, {"/missing", ""},
	} {
		r := e.do("GET", c.path, c.user, nil)
		h := r.header
		csp := h.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("%s: CSP = %q", c.path, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: headers = %v", c.path, h)
		}
		if strings.HasPrefix(c.path, "/api/") && h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control = %q", c.path, h.Get("Cache-Control"))
		}
	}
	if r := e.do("GET", "/static/app.js", "", nil); r.status != http.StatusOK || !strings.Contains(r.header.Get("Content-Type"), "javascript") {
		t.Errorf("static asset = %d %s", r.status, r.header.Get("Content-Type"))
	}
}
