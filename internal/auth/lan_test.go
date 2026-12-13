package auth

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Spec: AUTH-10 — LAN mode: no sign-in, one shared user, and only for the
// host names it was given, over plain HTTP.
func TestLAN(t *testing.T) {
	l, err := NewLAN("lan@localhost", []string{"Flux-Retro.Home.Arpa.", " retro.lan ", ""})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("everyone is one user, and login is off", func(t *testing.T) {
		s, ok := l.Session(httptest.NewRequest("GET", "/", nil))
		if !ok || s.User.Username != "lan@localhost" || s.CSRF == "" || !l.Disabled() || l.Mode() != "lan" {
			t.Fatalf("session = %+v, mode %q", s, l.Mode())
		}
		if got := strings.Join(l.Hosts(), ","); got != "flux-retro.home.arpa,retro.lan" {
			t.Errorf("hosts = %s", got)
		}
	})
	t.Run("it needs a user and a host name, and takes no patterns", func(t *testing.T) {
		for name, c := range map[string]struct {
			user  string
			hosts []string
		}{
			"no hosts":   {"lan", nil},
			"only blank": {"lan", []string{"", " "}},
			"no user":    {" ", []string{"retro.lan"}},
			"a wildcard": {"lan", []string{"*.lan"}},
			"a URL":      {"lan", []string{"http://retro.lan"}},
			"a port":     {"lan", []string{"retro.lan:8080"}},
			"a path":     {"lan", []string{"retro.lan/ui"}},
		} {
			if _, err := NewLAN(c.user, c.hosts); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
	})

	served := 0
	h := l.Guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { served++ }))
	get := func(host string, edit func(*http.Request)) int {
		r := httptest.NewRequest("GET", "/api/v1/workloads", nil)
		r.Host = host
		if edit != nil {
			edit(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	t.Run("its own names are served, however they are written", func(t *testing.T) {
		for _, host := range []string{"flux-retro.home.arpa", "FLUX-RETRO.home.arpa", "flux-retro.home.arpa:80", "flux-retro.home.arpa.", "retro.lan:8080"} {
			if code := get(host, nil); code != http.StatusOK {
				t.Errorf("%s = %d", host, code)
			}
		}
	})
	t.Run("a port-forward is served", func(t *testing.T) {
		for _, host := range []string{"localhost:9080", "127.0.0.1:9080", "[::1]:9080", "localhost"} {
			if code := get(host, nil); code != http.StatusOK {
				t.Errorf("%s = %d", host, code)
			}
		}
	})
	t.Run("any other name is refused: a rebound name, the bare address, none", func(t *testing.T) {
		before := served
		for _, host := range []string{"attacker.example", "192.168.1.20", "192.168.1.20:80", "evil.flux-retro.home.arpa", "flux-retro.home.arpa.attacker.example", ""} {
			if code := get(host, nil); code != http.StatusForbidden {
				t.Errorf("%q = %d, want 403", host, code)
			}
		}
		if served != before {
			t.Error("a refused request reached the handler")
		}
	})
	t.Run("a request that arrived over https is refused", func(t *testing.T) {
		before := served
		for name, edit := range map[string]func(*http.Request){
			"proxy says https":       func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") },
			"first of several":       func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "HTTPS, http") },
			"TLS on the listener":    func(r *http.Request) { r.TLS = &tls.ConnectionState{} },
			"https through loopback": func(r *http.Request) { r.Host = "localhost:9080"; r.Header.Set("X-Forwarded-Proto", "https") },
		} {
			if code := get("flux-retro.home.arpa", edit); code != http.StatusForbidden {
				t.Errorf("%s = %d, want 403", name, code)
			}
		}
		if served != before {
			t.Error("a refused request reached the handler")
		}
		if code := get("flux-retro.home.arpa", func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "http") }); code != http.StatusOK {
			t.Errorf("plain http through a proxy = %d", code)
		}
	})
}
