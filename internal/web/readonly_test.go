package web

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/fluxcd/pkg/apis/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/authz"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
)

// untouchable is the reader of Secrets a read-only server must never use.
type untouchable struct{ t *testing.T }

func (u untouchable) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	u.t.Errorf("a read-only server read %T %s without the cache", obj, key)
	return nil
}

func (u untouchable) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	u.t.Errorf("a read-only server listed %T without the cache", list)
	return nil
}

// readOnlyEnv is a server as a read-only instance has it: the GitRepository
// names a secret, and anything that would read it or ask the Git host fails
// the test. The authorizer allows everything, as with no sign-in.
func readOnlyEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	gr := fluxtest.GitRepository(e.remote.URL(), e.remote.SHA())
	if err := e.c.Get(context.Background(), client.ObjectKeyFromObject(gr), gr); err != nil {
		t.Fatal(err)
	}
	gr.Spec.SecretRef = &meta.LocalObjectReference{Name: "flux-system"}
	if err := e.c.Update(context.Background(), gr); err != nil {
		t.Fatal(err)
	}
	e.s.ReadOnly = true
	e.s.Authz = authz.AllowAll{}
	e.s.APIReader = untouchable{t}
	e.s.CanPush = func(_ context.Context, url string, _ gitops.Credentials) gitops.PushCheck {
		t.Errorf("a read-only server asked the Git host about %s", url)
		return gitops.PushCheck{}
	}
	return e
}

// writes is every route that changes something, with a body it would take.
var writes = []struct {
	method, path string
	body         any
}{
	{"PUT", auto("behind"), map[string]any{"automated": true}},
	{"DELETE", auto("behind"), nil},
	{"POST", image("behind"), map[string]any{"container": "app", "tag": "6.7.1"}},
	{"PUT", lock("behind"), map[string]any{"locked": true, "message": "freeze"}},
	{"POST", "/api/v1/releases", map[string]any{"updates": []any{map[string]any{"namespace": "default", "name": "behind", "container": "app", "tag": "6.7.1"}}}},
	{"POST", "/api/v1/tracks", map[string]any{"workloads": []any{map[string]any{"namespace": "default", "name": "plain"}}}},
}

// Spec: WEB-29 — a read-only server refuses every write before it does
// anything else, a dry run included, and neither its Git writer nor its
// credentials are ever reached.
func TestReadOnlyRefusesEveryWrite(t *testing.T) {
	refused := func(t *testing.T, e *env) {
		t.Helper()
		for _, w := range writes {
			for _, query := range []string{"", "?dryRun=true"} {
				r := e.do(w.method, w.path+query, "jane", w.body)
				if r.status != http.StatusForbidden || r.errorCode(t) != "ReadOnly" {
					t.Errorf("%s %s%s = %d %s", w.method, w.path, query, r.status, r.body)
				}
				if !strings.Contains(string(r.body), "read-only") {
					t.Errorf("%s %s%s does not say why: %s", w.method, w.path, query, r.body)
				}
			}
		}
		// Refused whatever the request looks like: nothing of it is read.
		if r := e.do("PUT", auto("behind"), "jane", "not json", "X-CSRF-Token", "wrong"); r.errorCode(t) != "ReadOnly" {
			t.Errorf("a malformed write = %d %s", r.status, r.body)
		}
		if r := e.do("PUT", auto("behind"), "", nil); r.status != http.StatusUnauthorized {
			t.Errorf("an anonymous write = %d, want 401", r.status)
		}
	}

	t.Run("with no writer at all, as it is started", func(t *testing.T) {
		e := readOnlyEnv(t)
		// A write that got past the refusal would panic on these.
		e.s.Writer, e.s.Client = nil, nil
		refused(t, e)
	})
	t.Run("the refusal alone is enough: a writer that is there is not used", func(t *testing.T) {
		e := readOnlyEnv(t)
		before := e.remote.SHA()
		refused(t, e)
		if entries, err := os.ReadDir(e.s.Writer.Repos.WorkDir); err != nil || len(entries) != 0 {
			t.Errorf("a refused write cloned something: %v %v", entries, err)
		}
		if after := e.remote.SHA(); after != before {
			t.Errorf("a refused write made commit %s", after)
		}
	})
	t.Run("the credentials alone are out of reach", func(t *testing.T) {
		e := readOnlyEnv(t)
		var src Source
		rows, err := e.s.visible(context.Background(), auth.User{Username: "jane@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range rows {
			if w.Namespace == "default" && w.Name == "behind" {
				src = w.Source
			}
		}
		if !src.Writable || src.src.SecretName == "" {
			t.Fatalf("the source should be one with credentials: %+v", src)
		}
		if _, err := e.s.credentials(context.Background(), src.src); err == nil {
			t.Error("a read-only server loaded credentials")
		}
		if check, _, err := e.s.pushCheck(context.Background(), src.src); err == nil || check.OK {
			t.Errorf("a read-only server checked a push: %+v %v", check, err)
		}
		if _, err := e.s.log(context.Background(), src.src); err == nil {
			t.Error("a read-only server read a Git log")
		}
		// And a server that was given no reader of Secrets has none, whether
		// or not it was told it is read-only.
		e.s.ReadOnly, e.s.APIReader = false, nil
		if _, err := e.s.credentials(context.Background(), src.src); err == nil {
			t.Error("a server without a reader of Secrets loaded credentials")
		}
	})
}

// Spec: WEB-29 — what a read-only server shows: every row, none of them
// writable, no push verdict, a setup guide that checks no push and an empty
// history that says why. None of it reads a Secret or asks a Git host.
func TestReadOnlyShows(t *testing.T) {
	e := readOnlyEnv(t)
	e.s.Writer, e.s.Client = nil, nil

	me := e.do("GET", "/api/v1/me", "jane", nil).json(t)
	if me["readOnly"] != true {
		t.Errorf("me.readOnly = %v", me["readOnly"])
	}

	rows := e.workloads("jane")
	if len(rows) == 0 || rows["default/behind"].Containers == nil {
		t.Fatalf("a read-only server lists the workloads: %v", rows)
	}
	for key, w := range rows {
		if w.CanWrite {
			t.Errorf("%s: canWrite is true on a read-only server, where the authorizer allows everything", key)
		}
		if w.Source.Push != nil {
			t.Errorf("%s: carries the push verdict %+v, which nobody checked", key, w.Source.Push)
		}
	}
	if _, hidden := rows["kube-system/coredns"]; hidden {
		t.Error("a namespace that is not watched is listed")
	}

	t.Run("view checks still apply", func(t *testing.T) {
		e := readOnlyEnv(t)
		e.s.Authz = tableAuthz{}
		rows := e.workloads("bob")
		if _, ok := rows["team-b/elsewhere"]; ok || len(rows) == 0 {
			t.Errorf("bob sees %d rows, team-b among them: %v", len(rows), ok)
		}
		for key, w := range e.workloads("jane") {
			if w.CanWrite {
				t.Errorf("%s: canWrite is true for someone who may patch it", key)
			}
		}
	})

	t.Run("the setup guide checks no push", func(t *testing.T) {
		r := e.do("GET", "/api/v1/setup", "jane", nil)
		if r.status != http.StatusOK {
			t.Fatalf("setup = %d %s", r.status, r.body)
		}
		for _, raw := range r.json(t)["steps"].([]any) {
			st := raw.(map[string]any)
			if st["id"] != "git-write" {
				continue
			}
			detail, _ := st["detail"].(string)
			if st["state"] != StepDone || st["sources"] != nil || !strings.Contains(detail, "read-only") {
				t.Errorf("git-write = %v", st)
			}
			if title, _ := st["title"].(string); strings.Contains(title, "can push") {
				t.Errorf("git-write claims %q, which nobody checked", title)
			}
		}
	})

	t.Run("the history is empty and says why", func(t *testing.T) {
		r := e.do("GET", "/api/v1/history", "jane", nil)
		if r.status != http.StatusOK {
			t.Fatalf("history = %d %s", r.status, r.body)
		}
		body := r.json(t)
		entries, ok := body["entries"].([]any)
		why, _ := body["unavailable"].(string)
		if !ok || len(entries) != 0 || !strings.Contains(why, "read-only") {
			t.Errorf("history = %s", r.body)
		}
	})
}
