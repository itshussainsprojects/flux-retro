package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/authz"
)

// Spec: AUTH-10 WEB-1 — in LAN mode the whole server, pages and API alike,
// is behind the host name and plain-HTTP guard, and says which mode it is in.
func TestLANMode(t *testing.T) {
	e := newEnv(t)
	lan, err := auth.NewLAN("lan@localhost", []string{"flux-retro.home.arpa"})
	if err != nil {
		t.Fatal(err)
	}
	e.s.Authn, e.s.Authz = lan, authz.AllowAll{}
	h := e.s.Handler()
	get := func(host, path string, headers ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = host
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	t.Run("its own name is served without sign-in, as the LAN user", func(t *testing.T) {
		w := get("flux-retro.home.arpa", "/api/v1/me")
		var me map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil || w.Code != http.StatusOK {
			t.Fatalf("me = %d %s", w.Code, w.Body)
		}
		if me["authMode"] != "lan" || me["authDisabled"] != true || me["username"] != "lan@localhost" || me["csrfToken"] == "" {
			t.Errorf("me = %v", me)
		}
		if w := get("flux-retro.home.arpa", "/"); w.Code != http.StatusOK {
			t.Errorf("page = %d", w.Code)
		}
		if w := get("flux-retro.home.arpa", "/api/v1/workloads"); w.Code != http.StatusOK {
			t.Errorf("workloads = %d", w.Code)
		}
	})
	t.Run("nothing is served for another name, or over https", func(t *testing.T) {
		for _, path := range []string{"/", "/api/v1/me", "/api/v1/workloads", "/static/app.js", "/auth/login"} {
			if w := get("attacker.example", path); w.Code != http.StatusForbidden {
				t.Errorf("another name, %s = %d", path, w.Code)
			}
			if w := get("flux-retro.home.arpa", path, "X-Forwarded-Proto", "https"); w.Code != http.StatusForbidden {
				t.Errorf("https, %s = %d", path, w.Code)
			}
		}
	})
	t.Run("a change still needs the CSRF token", func(t *testing.T) {
		r := httptest.NewRequest("PUT", "/api/v1/workloads/default/behind/lock", nil)
		r.Host = "flux-retro.home.arpa"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("a change without the token = %d %s", w.Code, w.Body)
		}
	})
}

// Spec: WEB-1 — the modes that are not LAN mode.
func TestAuthMode(t *testing.T) {
	e := newEnv(t)
	if got := e.s.authMode(); got != "oidc" {
		t.Errorf("signed-in server reports %q", got)
	}
	e.s.Authn = auth.NewNoAuth("dev@localhost")
	if got := e.s.authMode(); got != "none" {
		t.Errorf("no-auth server reports %q", got)
	}
}
