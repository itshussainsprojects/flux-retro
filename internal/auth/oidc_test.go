package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
)

// idp is a minimal OpenID Connect provider: discovery, JWKS and a token
// endpoint that enforces PKCE the way a real one does.
type idp struct {
	t      *testing.T
	srv    *httptest.Server
	key    *rsa.PrivateKey
	codes  map[string]issued
	tokens int // successful token requests

	// knobs
	omitIDToken bool
	signWith    *rsa.PrivateKey
	// endSession makes the discovery document name an end_session_endpoint.
	// Discovery is read once, so set it before newApp.
	endSession bool
	// lastIDToken is the ID token most recently issued.
	lastIDToken string
}

type issued struct {
	challenge string
	claims    map[string]any
}

func newIDP(t *testing.T) *idp { return startIDP(t, httptest.NewServer) }

// startIDP serves the provider with start: httptest.NewServer, or
// httptest.NewTLSServer for one whose certificate no system trusts.
func startIDP(t *testing.T, start func(http.Handler) *httptest.Server) *idp {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &idp{t: t, key: key, codes: map[string]issued{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		doc := map[string]any{
			"issuer":                                p.srv.URL,
			"authorization_endpoint":                p.srv.URL + "/authorize",
			"token_endpoint":                        p.srv.URL + "/token",
			"jwks_uri":                              p.srv.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		}
		if p.endSession {
			doc["end_session_endpoint"] = p.srv.URL + "/end-session"
		}
		_ = json.NewEncoder(w).Encode(doc)
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		code, ok := p.codes[r.Form.Get("code")]
		delete(p.codes, r.Form.Get("code"))
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		id, secret, _ := r.BasicAuth()
		if secret == "" {
			id, secret = r.Form.Get("client_id"), r.Form.Get("client_secret")
		}
		if !ok || r.Form.Get("grant_type") != "authorization_code" || b64(sum[:]) != code.challenge ||
			id != "flux-retro" || secret != "s3cret" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		p.tokens++
		resp := map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600}
		if !p.omitIDToken {
			p.lastIDToken = p.sign(code.claims)
			resp["id_token"] = p.lastIDToken
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	p.srv = start(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (p *idp) sign(claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	signing := b64(header) + "." + b64(payload)
	sum := sha256.Sum256([]byte(signing))
	key := p.key
	if p.signWith != nil {
		key = p.signWith
	}
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		p.t.Fatal(err)
	}
	return signing + "." + b64(sig)
}

// app is the system under test: an OIDC authenticator behind a test server,
// with a browser-like client.
type app struct {
	t      *testing.T
	idp    *idp
	oidc   *OIDC
	srv    *httptest.Server
	client *http.Client
}

func newApp(t *testing.T, p *idp, mutate func(*Config)) *app {
	t.Helper()
	a, err := startApp(t, p, mutate)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// startApp is newApp for the tests that expect the authenticator to refuse
// its configuration.
func startApp(t *testing.T, p *idp, mutate func(*Config)) (*app, error) {
	t.Helper()
	a := &app{t: t, idp: p}
	mux := http.NewServeMux()
	a.srv = httptest.NewServer(mux)
	t.Cleanup(a.srv.Close)

	cfg := Config{
		IssuerURL: p.srv.URL, ClientID: "flux-retro", ClientSecret: "s3cret",
		RedirectURL: a.srv.URL + callbackPath, InsecureCookies: true,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	sealer, _ := NewSealer(RandomKey())
	o, err := NewOIDC(context.Background(), cfg, sealer)
	if err != nil {
		return nil, err
	}
	a.oidc = o
	o.Register(mux)
	mux.HandleFunc("GET /whoami", func(w http.ResponseWriter, r *http.Request) {
		s, ok := o.Session(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(s)
	})

	jar, _ := cookiejar.New(nil)
	a.client = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return a, nil
}

func (a *app) get(path string) *http.Response {
	a.t.Helper()
	resp, err := a.client.Get(a.srv.URL + path)
	if err != nil {
		a.t.Fatal(err)
	}
	return resp
}

// startLogin calls /auth/login and returns the parameters sent to the IdP.
func (a *app) startLogin(query string) url.Values {
	a.t.Helper()
	resp := a.get("/auth/login" + query)
	if resp.StatusCode != http.StatusFound {
		a.t.Fatalf("login status = %d", resp.StatusCode)
	}
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(u.String(), a.idp.srv.URL+"/authorize") {
		a.t.Fatalf("login redirect = %q", resp.Header.Get("Location"))
	}
	return u.Query()
}

func (a *app) claims(nonce string, extra map[string]any) map[string]any {
	c := map[string]any{
		"iss": a.idp.srv.URL, "aud": "flux-retro", "sub": "user-1",
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		"nonce": nonce, "email": "jane@example.com", "email_verified": true,
		"name": "Jane Doe", "groups": []string{"dev", "ops"},
	}
	for k, v := range extra {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	return c
}

// finish plays the IdP approving the login and the browser following the
// redirect back to the callback.
func (a *app) finish(q url.Values, claims map[string]any) *http.Response {
	a.t.Helper()
	a.idp.codes["code-1"] = issued{challenge: q.Get("code_challenge"), claims: claims}
	return a.get(callbackPath + "?code=code-1&state=" + url.QueryEscape(q.Get("state")))
}

func (a *app) login(extra map[string]any) *http.Response {
	a.t.Helper()
	q := a.startLogin("")
	return a.finish(q, a.claims(q.Get("nonce"), extra))
}

func (a *app) whoami() (*Session, int) {
	a.t.Helper()
	resp := a.get("/whoami")
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode
	}
	var s Session
	_ = json.NewDecoder(resp.Body).Decode(&s)
	return &s, resp.StatusCode
}

func cookieNamed(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestLoginFlow(t *testing.T) {
	p := newIDP(t)

	t.Run("AUTH-1 login redirects with state, nonce and an S256 PKCE challenge", func(t *testing.T) {
		a := newApp(t, p, nil)
		resp := a.get("/auth/login")
		u, _ := url.Parse(resp.Header.Get("Location"))
		q := u.Query()
		if q.Get("response_type") != "code" || q.Get("client_id") != "flux-retro" || q.Get("code_challenge_method") != "S256" {
			t.Fatalf("query = %v", q)
		}
		if len(q.Get("state")) < 20 || len(q.Get("nonce")) < 20 || len(q.Get("code_challenge")) != 43 {
			t.Fatalf("weak parameters: %v", q)
		}
		if q.Get("redirect_uri") != a.srv.URL+callbackPath || !strings.Contains(q.Get("scope"), "openid") {
			t.Fatalf("query = %v", q)
		}
		c := cookieNamed(resp, loginCookie)
		if c == nil || !c.HttpOnly || c.Path != callbackPath || c.SameSite != http.SameSiteLaxMode || c.MaxAge <= 0 || c.MaxAge > 600 {
			t.Fatalf("login cookie = %+v", c)
		}
		if strings.Contains(c.Value, q.Get("state")) || strings.Contains(c.Value, q.Get("nonce")) {
			t.Fatal("login cookie is not encrypted")
		}
		other := a.startLogin("")
		if other.Get("state") == q.Get("state") || other.Get("nonce") == q.Get("nonce") || other.Get("code_challenge") == q.Get("code_challenge") {
			t.Fatal("parameters are reused between logins")
		}
	})

	t.Run("AUTH-2 AUTH-3 AUTH-5 a successful login creates a session", func(t *testing.T) {
		a := newApp(t, p, nil)
		before := p.tokens
		resp := a.login(nil)
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
			t.Fatalf("callback = %d -> %q", resp.StatusCode, resp.Header.Get("Location"))
		}
		if p.tokens != before+1 {
			t.Fatal("AUTH-2 the code was not exchanged with a valid PKCE verifier")
		}
		c := cookieNamed(resp, sessionCookie)
		if c == nil || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode {
			t.Fatalf("session cookie = %+v", c)
		}
		for _, leak := range []string{"jane", "at", p.srv.URL} {
			if strings.Contains(c.Value, leak) && leak != "at" {
				t.Fatalf("session cookie is not encrypted (found %q)", leak)
			}
		}
		if gone := cookieNamed(resp, loginCookie); gone == nil || gone.MaxAge >= 0 {
			t.Fatal("login cookie was not cleared")
		}
		s, status := a.whoami()
		if status != http.StatusOK {
			t.Fatalf("whoami = %d", status)
		}
		u := s.User
		if u.Username != "jane@example.com" || u.Email != "jane@example.com" || u.Name != "Jane Doe" || strings.Join(u.Groups, ",") != "dev,ops" {
			t.Fatalf("user = %+v", u)
		}
		if len(s.CSRF) < 20 || time.Until(s.Expires) > 8*time.Hour+time.Minute || time.Until(s.Expires) < 7*time.Hour {
			t.Fatalf("AUTH-4 session = %+v", s)
		}
	})

	t.Run("AUTH-6 return_to is honoured only for local paths", func(t *testing.T) {
		a := newApp(t, p, nil)
		q := a.startLogin("?return_to=" + url.QueryEscape("/?filter=prod"))
		resp := a.finish(q, a.claims(q.Get("nonce"), nil))
		if got := resp.Header.Get("Location"); got != "/?filter=prod" {
			t.Fatalf("Location = %q", got)
		}
		for _, evil := range []string{"https://evil.example", "//evil.example", "/\\evil.example", "javascript:alert(1)", "", "/auth/login", "/\t/evil.example", "/\n/evil.example", "/\x7f/evil.example"} {
			if got := SafeReturnTo(evil); got != "/" {
				t.Errorf("SafeReturnTo(%q) = %q", evil, got)
			}
		}
	})

	t.Run("AUTH-3 cookies are Secure unless explicitly allowed otherwise", func(t *testing.T) {
		a := newApp(t, p, func(c *Config) { c.InsecureCookies = false })
		if c := cookieNamed(a.get("/auth/login"), loginCookie); c == nil || !c.Secure {
			t.Fatalf("login cookie = %+v", c)
		}
	})
}

func TestCallbackRejections(t *testing.T) {
	p := newIDP(t)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)

	cases := []struct {
		name string
		run  func(a *app) *http.Response
	}{
		{"AUTH-2 no login in progress", func(a *app) *http.Response {
			return a.get(callbackPath + "?code=x&state=y")
		}},
		{"AUTH-2 state mismatch", func(a *app) *http.Response {
			q := a.startLogin("")
			p.codes["code-1"] = issued{challenge: q.Get("code_challenge"), claims: a.claims(q.Get("nonce"), nil)}
			return a.get(callbackPath + "?code=code-1&state=forged")
		}},
		{"AUTH-2 missing state", func(a *app) *http.Response {
			a.startLogin("")
			return a.get(callbackPath + "?code=code-1")
		}},
		{"AUTH-2 provider error", func(a *app) *http.Response {
			q := a.startLogin("")
			return a.get(callbackPath + "?error=access_denied&state=" + q.Get("state"))
		}},
		{"AUTH-2 missing code", func(a *app) *http.Response {
			q := a.startLogin("")
			return a.get(callbackPath + "?state=" + q.Get("state"))
		}},
		{"AUTH-2 a code issued for another PKCE challenge", func(a *app) *http.Response {
			q := a.startLogin("")
			q.Set("code_challenge", "someone-elses-challenge")
			return a.finish(q, a.claims(q.Get("nonce"), nil))
		}},
		{"AUTH-2 no ID token", func(a *app) *http.Response {
			p.omitIDToken = true
			defer func() { p.omitIDToken = false }()
			return a.login(nil)
		}},
		{"AUTH-2 bad signature", func(a *app) *http.Response {
			p.signWith = other
			defer func() { p.signWith = nil }()
			return a.login(nil)
		}},
		{"AUTH-2 wrong audience", func(a *app) *http.Response {
			return a.login(map[string]any{"aud": "another-client"})
		}},
		{"AUTH-2 wrong issuer", func(a *app) *http.Response {
			return a.login(map[string]any{"iss": "https://evil.example"})
		}},
		{"AUTH-2 expired token", func(a *app) *http.Response {
			return a.login(map[string]any{"exp": time.Now().Add(-time.Hour).Unix()})
		}},
		{"AUTH-2 nonce mismatch", func(a *app) *http.Response {
			return a.login(map[string]any{"nonce": "replayed"})
		}},
		{"AUTH-5 no username claim", func(a *app) *http.Response {
			return a.login(map[string]any{"email": nil})
		}},
		{"AUTH-5 unverified email", func(a *app) *http.Response {
			return a.login(map[string]any{"email_verified": false})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newApp(t, p, nil)
			resp := c.run(a)
			if resp.StatusCode < 400 {
				t.Fatalf("status = %d, want a rejection", resp.StatusCode)
			}
			if cookieNamed(resp, sessionCookie) != nil {
				t.Fatal("a session cookie was set")
			}
			if _, status := a.whoami(); status != http.StatusUnauthorized {
				t.Fatalf("whoami = %d after a rejected login", status)
			}
		})
	}

	t.Run("AUTH-2 a login attempt cannot be replayed", func(t *testing.T) {
		a := newApp(t, p, nil)
		q := a.startLogin("")
		claims := a.claims(q.Get("nonce"), nil)
		if resp := a.finish(q, claims); resp.StatusCode != http.StatusFound {
			t.Fatalf("first callback = %d", resp.StatusCode)
		}
		// Same state again: the login cookie is gone.
		if resp := a.finish(q, claims); resp.StatusCode < 400 {
			t.Fatalf("replayed callback = %d", resp.StatusCode)
		}
	})
}

func TestClaimMapping(t *testing.T) {
	p := newIDP(t)

	t.Run("AUTH-5 custom claims and prefixes", func(t *testing.T) {
		a := newApp(t, p, func(c *Config) {
			c.UsernameClaim, c.GroupsClaim = "preferred_username", "roles"
			c.UsernamePrefix, c.GroupsPrefix = "oidc:", "oidc:"
		})
		a.login(map[string]any{"preferred_username": "jane", "roles": []string{"admin"}, "email_verified": false})
		s, status := a.whoami()
		if status != http.StatusOK {
			t.Fatalf("whoami = %d", status)
		}
		if s.User.Username != "oidc:jane" || strings.Join(s.User.Groups, ",") != "oidc:admin" || s.User.Email != "" {
			// The address is not verified, so it is not used (AUTH-15).
			t.Fatalf("user = %+v", s.User)
		}
	})
	t.Run("AUTH-5 a single group as a string, and no groups at all", func(t *testing.T) {
		a := newApp(t, p, nil)
		a.login(map[string]any{"groups": "solo"})
		if s, _ := a.whoami(); len(s.User.Groups) != 1 || s.User.Groups[0] != "solo" {
			t.Fatalf("groups = %v", s.User.Groups)
		}
		a = newApp(t, p, nil)
		a.login(map[string]any{"groups": nil, "name": nil})
		if s, _ := a.whoami(); len(s.User.Groups) != 0 || s.User.Name != "jane@example.com" {
			t.Fatalf("user = %+v", s.User)
		}
	})
	t.Run("AUTH-16 a sign-in is logged with the user name and groups, and nothing else", func(t *testing.T) {
		var lines []string
		log := funcr.New(func(prefix, args string) { lines = append(lines, args) }, funcr.Options{})
		a := newApp(t, p, func(c *Config) {
			c.UsernameClaim, c.GroupsPrefix, c.Log = "preferred_username", "oidc:", log
		})
		a.login(map[string]any{"preferred_username": "kim", "groups": []string{"flux_retro_admins"}, "email": "kim@example.com"})
		if len(lines) != 1 {
			t.Fatalf("lines = %q", lines)
		}
		for _, want := range []string{`"signed in"`, `"username"="kim"`, `"groups"=["oidc:flux_retro_admins"]`} {
			if !strings.Contains(lines[0], want) {
				t.Errorf("line lacks %s: %s", want, lines[0])
			}
		}
		if strings.Contains(lines[0], "kim@example.com") || strings.Contains(lines[0], "s3cret") {
			t.Errorf("line says more than who: %s", lines[0])
		}
		// A refused sign-in is not one.
		lines = nil
		a = newApp(t, p, func(c *Config) { c.UsernameClaim, c.Log = "preferred_username", log })
		if resp := a.login(map[string]any{"preferred_username": ""}); resp.StatusCode != http.StatusForbidden || len(lines) != 0 {
			t.Fatalf("status = %d, lines = %q", resp.StatusCode, lines)
		}
	})
	t.Run("AUTH-3 a session too large for a cookie is refused, not silently dropped", func(t *testing.T) {
		a := newApp(t, p, nil)
		var many []string
		for i := 0; i < 400; i++ {
			many = append(many, "group-with-a-long-name-"+strings.Repeat("x", 10))
		}
		resp := a.login(map[string]any{"groups": many})
		if resp.StatusCode != http.StatusForbidden || cookieNamed(resp, sessionCookie) != nil {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	})
}

func TestSessions(t *testing.T) {
	p := newIDP(t)

	t.Run("AUTH-3 tampered, foreign and expired cookies are no session", func(t *testing.T) {
		a := newApp(t, p, nil)
		resp := a.login(nil)
		good := cookieNamed(resp, sessionCookie).Value
		check := func(name, value string, want bool) {
			t.Helper()
			r := httptest.NewRequest("GET", "/", nil)
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: value})
			if _, ok := a.oidc.Session(r); ok != want {
				t.Errorf("%s: session = %v, want %v", name, ok, want)
			}
		}
		check("valid", good, true)

		raw, _ := base64.RawURLEncoding.DecodeString(good)
		raw[len(raw)/2] ^= 1
		check("bit flip", base64.RawURLEncoding.EncodeToString(raw), false)
		check("truncated", good[:len(good)-4], false)
		check("garbage", "not-a-cookie", false)
		check("empty", "", false)

		otherSealer, _ := NewSealer(RandomKey())
		forged, _ := otherSealer.Seal("session", Session{User: User{Username: "admin"}, Expires: time.Now().Add(time.Hour)})
		check("sealed with another key", forged, false)

		// A login cookie must not work as a session cookie.
		asLogin, _ := a.oidc.sealer.Seal("login", Session{User: User{Username: "admin"}, Expires: time.Now().Add(time.Hour)})
		check("wrong purpose", asLogin, false)

		a.oidc.now = func() time.Time { return time.Now().Add(9 * time.Hour) }
		check("AUTH-4 expired", good, false)
	})

	t.Run("AUTH-4 session TTL is configurable", func(t *testing.T) {
		a := newApp(t, p, func(c *Config) { c.SessionTTL = 15 * time.Minute })
		resp := a.login(nil)
		if c := cookieNamed(resp, sessionCookie); c.MaxAge != 900 {
			t.Fatalf("MaxAge = %d", c.MaxAge)
		}
		s, _ := a.whoami()
		if time.Until(s.Expires) > 16*time.Minute {
			t.Fatalf("expires in %v", time.Until(s.Expires))
		}
	})

	t.Run("AUTH-8 logout clears the session", func(t *testing.T) {
		a := newApp(t, p, nil)
		a.login(nil)
		if _, status := a.whoami(); status != http.StatusOK {
			t.Fatal("not signed in")
		}
		resp, err := a.client.Post(a.srv.URL+"/auth/logout", "", nil)
		if err != nil || resp.StatusCode != http.StatusNoContent {
			t.Fatalf("logout = %v, %v", resp.StatusCode, err)
		}
		if _, status := a.whoami(); status != http.StatusUnauthorized {
			t.Fatalf("whoami = %d after logout", status)
		}
	})
}

func TestSealerAndKeys(t *testing.T) {
	t.Run("AUTH-4 keys", func(t *testing.T) {
		key := RandomKey()
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawURLEncoding} {
			got, err := ParseKey(enc.EncodeToString(key))
			if err != nil || string(got) != string(key) {
				t.Errorf("ParseKey round trip failed: %v", err)
			}
		}
		for _, bad := range []string{"", "short", base64.StdEncoding.EncodeToString(make([]byte, 16)), "!!!"} {
			if _, err := ParseKey(bad); err == nil {
				t.Errorf("ParseKey(%q) accepted", bad)
			}
		}
		if _, err := NewSealer(make([]byte, 16)); err == nil {
			t.Error("16-byte key accepted")
		}
		if string(RandomKey()) == string(RandomKey()) {
			t.Error("RandomKey is not random")
		}
	})
	t.Run("AUTH-3 sealing is randomised", func(t *testing.T) {
		s, _ := NewSealer(RandomKey())
		a, _ := s.Seal("session", "x")
		b, _ := s.Seal("session", "x")
		if a == b {
			t.Error("two seals of the same value are identical")
		}
	})
}

// Spec: AUTH-9.
func TestNoAuth(t *testing.T) {
	n := NewNoAuth("dev@localhost")
	s, ok := n.Session(httptest.NewRequest("GET", "/", nil))
	if !ok || s.User.Username != "dev@localhost" || s.CSRF == "" || !n.Disabled() {
		t.Fatalf("session = %+v", s)
	}
	for _, ok := range []string{"127.0.0.1:9080", "localhost:9080", "[::1]:9080"} {
		if err := CheckNoAuthBind(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{":9080", "0.0.0.0:9080", "10.0.0.5:9080", "[::]:9080", "example.com:80", "nonsense"} {
		if err := CheckNoAuthBind(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
