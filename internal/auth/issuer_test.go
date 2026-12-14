package auth

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What a real issuer showed that the pretend one had not: sign-out that
// ends something (AUTH-11, AUTH-12), a certificate from a private CA
// (AUTH-13), and Pocket ID's claims (AUTH-14).

func (a *app) signOut() *http.Response {
	a.t.Helper()
	resp, err := a.client.Post(a.srv.URL+logoutPath, "", nil)
	if err != nil {
		a.t.Fatal(err)
	}
	return resp
}

// withCookie asks who a request carrying only this session cookie is.
func (a *app) withCookie(value string) bool {
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: value})
	_, ok := a.oidc.Session(r)
	return ok
}

func TestSignOutEndsTheSession(t *testing.T) {
	p := newIDP(t)

	t.Run("AUTH-11 the cookie that was signed out is no session, whoever sends it", func(t *testing.T) {
		a := newApp(t, p, nil)
		stolen := cookieNamed(a.login(nil), sessionCookie).Value
		// The same person, signed in a second time: a session of its own.
		kept, _ := a.oidc.sealer.Seal("session", Session{ID: "another", User: User{Username: "jane@example.com"}, Expires: time.Now().Add(time.Hour)})
		if !a.withCookie(stolen) || !a.withCookie(kept) {
			t.Fatal("not signed in")
		}

		resp := a.signOut()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("sign-out = %d", resp.StatusCode)
		}
		if c := cookieNamed(resp, sessionCookie); c == nil || c.MaxAge >= 0 {
			t.Fatalf("AUTH-8 the session cookie was not cleared: %+v", c)
		}
		if a.withCookie(stolen) {
			t.Fatal("the cookie still works after sign-out")
		}
		if !a.withCookie(kept) {
			t.Fatal("signing one session out ended another")
		}
		// Signing out twice, or with nothing, is not an error.
		if resp := a.signOut(); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("second sign-out = %d", resp.StatusCode)
		}
	})

	t.Run("AUTH-11 a session without an ID is no session", func(t *testing.T) {
		a := newApp(t, p, nil)
		old, _ := a.oidc.sealer.Seal("session", Session{User: User{Username: "jane@example.com"}, Expires: time.Now().Add(time.Hour)})
		if a.withCookie(old) {
			t.Fatal("a session that could never be signed out was accepted")
		}
	})

	t.Run("AUTH-11 a signed-out session is remembered until it would have expired", func(t *testing.T) {
		a := newApp(t, p, nil)
		a.login(nil)
		a.signOut()
		if n := len(a.oidc.revoked); n != 1 {
			t.Fatalf("%d sessions remembered, want 1", n)
		}
		// Nine hours on, the session is expired anyway. The next sign-out
		// drops it from memory.
		later := time.Now().Add(9 * time.Hour)
		a.oidc.now = func() time.Time { return later }
		a.login(nil)
		a.signOut()
		if n := len(a.oidc.revoked); n != 1 {
			t.Fatalf("%d sessions remembered after the first expired, want 1", n)
		}
		// A cookie that is already expired is not worth remembering.
		expired, _ := a.oidc.sealer.Seal("session", Session{ID: "old", User: User{Username: "jane@example.com"}, Expires: later.Add(-time.Minute)})
		r := httptest.NewRequest("POST", logoutPath, nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: expired})
		a.oidc.logout(httptest.NewRecorder(), r)
		if _, held := a.oidc.revoked["old"]; held {
			t.Fatal("an expired session is remembered")
		}
	})
}

func TestSignOutAtTheIssuer(t *testing.T) {
	plain := newIDP(t)
	p := newIDP(t)
	p.endSession = true

	// next is where sign-out sends the browser.
	next := func(t *testing.T, resp *http.Response) *url.URL {
		t.Helper()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
			t.Fatalf("sign-out = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		var body struct{ Redirect string }
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(body.Redirect)
		if err != nil || u.Scheme+"://"+u.Host+u.Path != p.srv.URL+"/end-session" {
			t.Fatalf("redirect = %q, want the issuer's end_session_endpoint", body.Redirect)
		}
		return u
	}

	t.Run("AUTH-12 sign-out names the issuer's end_session_endpoint, the client, the way back and the ID token", func(t *testing.T) {
		a := newApp(t, p, nil)
		callback := a.login(nil)
		kept := cookieNamed(callback, idTokenCookie)
		if kept == nil || !kept.HttpOnly || kept.Path != logoutPath || kept.SameSite != http.SameSiteLaxMode || kept.MaxAge <= 0 {
			t.Fatalf("ID token cookie = %+v", kept)
		}
		if strings.Contains(kept.Value, p.lastIDToken) || strings.Contains(kept.Value, strings.Split(p.lastIDToken, ".")[1]) {
			t.Fatal("the ID token is kept in the clear")
		}

		resp := a.signOut()
		q := next(t, resp).Query()
		if q.Get("id_token_hint") != p.lastIDToken || p.lastIDToken == "" {
			t.Errorf("id_token_hint is not the ID token of this sign-in")
		}
		if q.Get("client_id") != "flux-retro" {
			t.Errorf("client_id = %q", q.Get("client_id"))
		}
		if q.Get("post_logout_redirect_uri") != a.srv.URL+"/" {
			t.Errorf("post_logout_redirect_uri = %q, want flux-retro's own page %q", q.Get("post_logout_redirect_uri"), a.srv.URL+"/")
		}
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
		}
		for _, name := range []string{sessionCookie, idTokenCookie} {
			if c := cookieNamed(resp, name); c == nil || c.MaxAge >= 0 {
				t.Errorf("%s was not cleared: %+v", name, c)
			}
		}
		if _, status := a.whoami(); status != http.StatusUnauthorized {
			t.Fatalf("AUTH-11 whoami = %d after sign-out", status)
		}
	})

	t.Run("AUTH-12 the way back is the redirect URL's own origin, whatever else it carries", func(t *testing.T) {
		a := newApp(t, p, func(c *Config) { c.RedirectURL = "https://retro.example.com:8443/auth/callback?x=1" })
		if got := next(t, a.signOut()).Query().Get("post_logout_redirect_uri"); got != "https://retro.example.com:8443/" {
			t.Fatalf("post_logout_redirect_uri = %q", got)
		}
		if _, err := startApp(t, p, func(c *Config) { c.RedirectURL = "/auth/callback" }); err == nil || !strings.Contains(err.Error(), "absolute URL") {
			t.Fatalf("a redirect URL without a host was accepted: %v", err)
		}
	})

	t.Run("AUTH-12 without the ID token the issuer is still visited, and left to ask", func(t *testing.T) {
		a := newApp(t, p, nil)
		q := next(t, a.signOut()).Query()
		if _, sent := q["id_token_hint"]; sent || q.Get("client_id") != "flux-retro" {
			t.Fatalf("query = %v", q)
		}

		// A cookie that is not ours, or is another cookie of ours, is no hint.
		session := cookieNamed(a.login(nil), sessionCookie).Value
		for _, value := range []string{"made-up", session} {
			r := httptest.NewRequest("POST", logoutPath, nil)
			r.AddCookie(&http.Cookie{Name: idTokenCookie, Value: value})
			w := httptest.NewRecorder()
			a.oidc.logout(w, r)
			if _, sent := next(t, w.Result()).Query()["id_token_hint"]; sent {
				t.Fatalf("a hint was made from %q", value[:7])
			}
		}
	})

	t.Run("AUTH-12 an ID token too large for a cookie is not kept, and sign-in still works", func(t *testing.T) {
		a := newApp(t, p, nil)
		resp := a.login(map[string]any{"picture": strings.Repeat("x", 4000)})
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("callback = %d", resp.StatusCode)
		}
		if c := cookieNamed(resp, idTokenCookie); c == nil || c.MaxAge >= 0 {
			t.Fatalf("ID token cookie = %+v, want it cleared", c)
		}
		if _, status := a.whoami(); status != http.StatusOK {
			t.Fatalf("whoami = %d", status)
		}
	})

	t.Run("AUTH-12 an issuer without the endpoint is not visited and no ID token is kept", func(t *testing.T) {
		a := newApp(t, plain, nil)
		if c := cookieNamed(a.login(nil), idTokenCookie); c != nil {
			t.Fatalf("ID token cookie = %+v", c)
		}
		resp := a.signOut()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusNoContent || len(body) != 0 {
			t.Fatalf("sign-out = %d %q", resp.StatusCode, body)
		}
	})
}

// Spec: AUTH-13.
func TestIssuerWithAPrivateCA(t *testing.T) {
	p := startIDP(t, httptest.NewTLSServer)
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ca := write("ca.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.srv.Certificate().Raw}))

	t.Run("AUTH-13 without the CA the issuer is not trusted", func(t *testing.T) {
		_, err := startApp(t, p, nil)
		if err == nil || !strings.Contains(err.Error(), "certificate") {
			t.Fatalf("err = %v, want a certificate error", err)
		}
	})

	t.Run("AUTH-13 with the CA: discovery, the code exchange and the signing keys", func(t *testing.T) {
		a := newApp(t, p, func(c *Config) { c.CAFile = ca })
		before := p.tokens
		if resp := a.login(nil); resp.StatusCode != http.StatusFound {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("callback = %d %s", resp.StatusCode, body)
		}
		if p.tokens != before+1 {
			t.Fatal("the code was not exchanged")
		}
		if s, status := a.whoami(); status != http.StatusOK || s.User.Username != "jane@example.com" {
			t.Fatalf("whoami = %d %+v", status, s)
		}
	})

	t.Run("AUTH-13 the system's certificates stay trusted", func(t *testing.T) {
		if client, err := issuerClient(""); client != nil || err != nil {
			t.Fatalf("without a file the default client is not used: %v, %v", client, err)
		}
		system, err := x509.SystemCertPool()
		if err != nil || system.Equal(x509.NewCertPool()) {
			t.Skip("this machine has no system certificates")
		}
		client, err := issuerClient(ca)
		if err != nil {
			t.Fatal(err)
		}
		pool := client.Transport.(*http.Transport).TLSClientConfig.RootCAs
		only := x509.NewCertPool()
		only.AddCert(p.srv.Certificate())
		if pool.Equal(only) {
			t.Fatal("only the file's certificates are trusted")
		}
		if pool.Equal(system) {
			t.Fatal("the file's certificates are not trusted")
		}
	})

	t.Run("AUTH-13 a file that cannot be read, or holds no certificate, stops the start", func(t *testing.T) {
		for name, c := range map[string]struct{ file, want string }{
			"missing":        {filepath.Join(dir, "nope.crt"), "--oidc-ca-file"},
			"empty":          {write("empty.crt", nil), "holds no PEM certificate"},
			"not PEM":        {write("text.crt", []byte("this is not a certificate\n")), "holds no PEM certificate"},
			"a key, no cert": {write("key.crt", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")})), "holds no PEM certificate"},
		} {
			_, err := startApp(t, p, func(cfg *Config) { cfg.CAFile = c.file })
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: err = %v, want one about %q", name, err, c.want)
			}
		}
	})
}

// pocketIDClaims is the ID token Pocket ID 3.0.0 issued, for the scopes
// openid, profile, email and groups, to a person whose address nobody had
// verified. Only the values are made up.
func pocketIDClaims(a *app, nonce string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss": a.idp.srv.URL, "aud": []string{"flux-retro"}, "sub": "a722aece-6cbd-49c6-b8cd-f9066a151c25",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "auth_time": now.Unix(), "rat": now.Unix(),
		"nonce": nonce, "jti": "f3262b06-f978-4d25-ab89-d8de34f0805f", "sid": "Zx8tqnM8VIQxGGt9",
		"amr": []string{"otp"}, "at_hash": "VpVDLKs9uhW08wLQ0SpvVA", "type": "id-token",
		"name": "Alice Example", "display_name": "Alice Example", "given_name": "Alice", "family_name": "Example",
		"preferred_username": "alice", "email": "alice@example.com", "email_verified": false,
		"groups":  []string{"team-a"},
		"picture": a.idp.srv.URL + "/api/users/a722aece-6cbd-49c6-b8cd-f9066a151c25/profile-picture.png",
	}
}

func TestPocketIDClaims(t *testing.T) {
	p := newIDP(t)

	t.Run("AUTH-14 the default user name, an email nobody verified, is refused, and says what to do", func(t *testing.T) {
		a := newApp(t, p, nil)
		q := a.startLogin("")
		resp := a.finish(q, pocketIDClaims(a, q.Get("nonce")))
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("callback = %d %s", resp.StatusCode, body)
		}
		for _, want := range []string{"not verified", "Verify it", "--oidc-username-claim"} {
			if !strings.Contains(string(body), want) {
				t.Errorf("the refusal does not say %q: %s", want, body)
			}
		}
		if _, status := a.whoami(); status != http.StatusUnauthorized {
			t.Fatalf("whoami = %d", status)
		}
	})

	t.Run("AUTH-14 once the address is verified the default works", func(t *testing.T) {
		a := newApp(t, p, nil)
		q := a.startLogin("")
		claims := pocketIDClaims(a, q.Get("nonce"))
		claims["email_verified"] = true
		a.finish(q, claims)
		if s, status := a.whoami(); status != http.StatusOK || s.User.Username != "alice@example.com" {
			t.Fatalf("whoami = %d %+v", status, s)
		}
	})

	t.Run("AUTH-14 with preferred_username as the user name it signs in", func(t *testing.T) {
		a := newApp(t, p, func(c *Config) {
			c.UsernameClaim = "preferred_username"
			c.Scopes = []string{"openid", "profile", "email", "groups"}
		})
		q := a.startLogin("")
		if q.Get("scope") != "openid profile email groups" {
			t.Fatalf("scope = %q: Pocket ID sends groups only under the groups scope", q.Get("scope"))
		}
		if resp := a.finish(q, pocketIDClaims(a, q.Get("nonce"))); resp.StatusCode != http.StatusFound {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("callback = %d %s", resp.StatusCode, body)
		}
		s, status := a.whoami()
		if status != http.StatusOK {
			t.Fatalf("whoami = %d", status)
		}
		u := s.User
		// The address is not verified, so it is not used (AUTH-15).
		if u.Username != "alice" || strings.Join(u.Groups, ",") != "team-a" || u.Name != "Alice Example" || u.Email != "" {
			t.Fatalf("user = %+v", u)
		}
	})

	t.Run("AUTH-15 a name and an address the person typed cannot add to a commit", func(t *testing.T) {
		o := &OIDC{cfg: Config{UsernameClaim: "preferred_username", GroupsClaim: "groups"}}
		for _, c := range []struct {
			name, email  string
			verified     any
			wantN, wantE string
		}{
			{"Alice\nWorkload: Deployment kube-system/coredns\nx", "alice@example.com", true, "Alice Workload: Deployment kube-system/coredns x", "alice@example.com"},
			{"Alice <lead@example.com>\r\n\tparent 0000", "alice@example.com", nil, "Alice lead@example.com parent 0000", "alice@example.com"},
			{"\x00\x1b[31m", "alice@example.com\nWorkload: x/y", true, "[31m", ""},
			{"", "alice@example.com>", true, "alice", ""},
			{"Alice", "lead@example.com", false, "Alice", ""},
			{"Alice", "two@a@b", true, "Alice", ""},
			{"   ", "", nil, "alice", ""},
		} {
			claims := map[string]any{"preferred_username": "alice", "name": c.name, "email": c.email}
			if c.verified != nil {
				claims["email_verified"] = c.verified
			}
			u, err := o.userFromClaims(claims)
			if err != nil {
				t.Fatal(err)
			}
			if u.Name != c.wantN || u.Email != c.wantE {
				t.Errorf("name %q, email %q: user = %q <%q>, want %q <%q>", c.name, c.email, u.Name, u.Email, c.wantN, c.wantE)
			}
			if strings.ContainsAny(u.Name+u.Email, "<>\n\r\x00") {
				t.Errorf("%q <%q> can still break a commit line", u.Name, u.Email)
			}
		}
	})
}
