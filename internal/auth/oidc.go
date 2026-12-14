package auth

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-logr/logr"
	"golang.org/x/oauth2"
)

const (
	sessionCookie = "fluxretro_session"
	loginCookie   = "fluxretro_login"
	idTokenCookie = "fluxretro_idtoken"
	callbackPath  = "/auth/callback"
	logoutPath    = "/auth/logout"

	loginTTL      = 10 * time.Minute
	maxCookieSize = 3800 // browsers drop cookies over ~4 KiB
)

// Config configures OIDC login.
type Config struct {
	IssuerURL    string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       []string

	// Claim mapping, mirroring kube-apiserver's --oidc-* flags (AUTH-5).
	UsernameClaim  string
	GroupsClaim    string
	UsernamePrefix string
	GroupsPrefix   string

	SessionTTL      time.Duration
	InsecureCookies bool

	// CAFile is a file of PEM certificates trusted, besides the system's, for
	// requests to the issuer (AUTH-13).
	CAFile string

	// Log gets a line for each sign-in (AUTH-16). The zero value logs nothing.
	Log logr.Logger
}

// OIDC is the Authorization Code + PKCE authenticator.
type OIDC struct {
	cfg      Config
	sealer   *Sealer
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	now      func() time.Time

	// client makes the requests to the issuer; nil is the default client.
	client *http.Client
	// endSession is the issuer's end_session_endpoint, if it has one, and
	// afterLogout is where it sends the browser back to (AUTH-12).
	endSession  *url.URL
	afterLogout string

	// revoked holds the IDs of sessions that were signed out, each until its
	// session would have expired (AUTH-11).
	mu      sync.Mutex
	revoked map[string]time.Time
}

// loginState travels in the login cookie between /auth/login and the
// callback (AUTH-1).
type loginState struct {
	State    string    `json:"state"`
	Nonce    string    `json:"nonce"`
	Verifier string    `json:"verifier"`
	ReturnTo string    `json:"returnTo"`
	Expires  time.Time `json:"expires"`
}

// NewOIDC discovers the provider and returns an authenticator.
func NewOIDC(ctx context.Context, cfg Config, sealer *Sealer) (*OIDC, error) {
	if cfg.IssuerURL == "" || cfg.ClientID == "" || cfg.RedirectURL == "" {
		return nil, errors.New("OIDC needs an issuer URL, a client ID and a redirect URL")
	}
	if cfg.UsernameClaim == "" {
		cfg.UsernameClaim = "email"
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 8 * time.Hour
	}
	own, err := url.Parse(cfg.RedirectURL)
	if err != nil || own.Scheme == "" || own.Host == "" {
		return nil, fmt.Errorf("the OIDC redirect URL %q is not an absolute URL", cfg.RedirectURL)
	}
	client, err := issuerClient(cfg.CAFile)
	if err != nil {
		return nil, err
	}
	if client != nil {
		// go-oidc keeps this client for the signing keys as well.
		ctx = oidc.ClientContext(ctx, client)
	}
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery failed for %s: %w", cfg.IssuerURL, err)
	}
	o := &OIDC{
		cfg:    cfg,
		sealer: sealer,
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       cfg.Scopes,
		},
		verifier:    provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		now:         time.Now,
		client:      client,
		afterLogout: (&url.URL{Scheme: own.Scheme, Host: own.Host, Path: "/"}).String(),
	}
	// AUTH-12: RP-initiated logout, where the issuer offers it.
	var discovered struct {
		EndSession string `json:"end_session_endpoint"`
	}
	if err := provider.Claims(&discovered); err == nil && discovered.EndSession != "" {
		if u, err := url.Parse(discovered.EndSession); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
			o.endSession = u
		}
	}
	return o, nil
}

// issuerClient returns the HTTP client for requests to the issuer: nil, which
// is the default one, unless a CA file adds to what is trusted (AUTH-13).
func issuerClient(caFile string) (*http.Client, error) {
	if caFile == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("--oidc-ca-file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("--oidc-ca-file: %s holds no PEM certificate", caFile)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: transport}, nil
}

// issuerContext carries the client for the issuer to go-oidc and oauth2.
func (o *OIDC) issuerContext(ctx context.Context) context.Context {
	if o.client == nil {
		return ctx
	}
	return oidc.ClientContext(ctx, o.client) // oauth2 reads the same key
}

func (o *OIDC) Disabled() bool { return false }

func (o *OIDC) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/login", o.login)
	mux.HandleFunc("GET "+callbackPath, o.callback)
	mux.HandleFunc("POST "+logoutPath, o.logout)
}

// Session returns the session in the request's cookie, if it is authentic,
// has not expired (AUTH-3) and was not signed out (AUTH-11).
func (o *OIDC) Session(r *http.Request) (*Session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, false
	}
	var s Session
	if o.sealer.Open("session", c.Value, &s) != nil || !o.now().Before(s.Expires) || s.User.Username == "" {
		return nil, false
	}
	if s.ID == "" || o.isRevoked(s.ID) {
		return nil, false
	}
	return &s, true
}

// revoke remembers a signed-out session until it would have expired, and
// forgets the ones that have.
func (o *OIDC) revoke(id string, until time.Time) {
	now := o.now()
	o.mu.Lock()
	defer o.mu.Unlock()
	for known, expires := range o.revoked {
		if !now.Before(expires) {
			delete(o.revoked, known)
		}
	}
	if !now.Before(until) {
		return
	}
	if o.revoked == nil {
		o.revoked = map[string]time.Time{}
	}
	o.revoked[id] = until
}

func (o *OIDC) isRevoked(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, revoked := o.revoked[id]
	return revoked
}

func (o *OIDC) cookie(name, value, path string, ttl time.Duration) *http.Cookie {
	c := &http.Cookie{
		Name: name, Value: value, Path: path,
		HttpOnly: true, Secure: !o.cfg.InsecureCookies, SameSite: http.SameSiteLaxMode,
		MaxAge: int(ttl.Seconds()),
	}
	if ttl <= 0 {
		c.MaxAge = -1
	}
	return c
}

func (o *OIDC) login(w http.ResponseWriter, r *http.Request) {
	st := loginState{
		State:    randomToken(),
		Nonce:    randomToken(),
		Verifier: oauth2.GenerateVerifier(),
		ReturnTo: SafeReturnTo(r.URL.Query().Get("return_to")),
		Expires:  o.now().Add(loginTTL),
	}
	sealed, err := o.sealer.Seal("login", st)
	if err != nil {
		http.Error(w, "could not start login", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, o.cookie(loginCookie, sealed, callbackPath, loginTTL))
	http.Redirect(w, r, o.oauth.AuthCodeURL(st.State, oidc.Nonce(st.Nonce), oauth2.S256ChallengeOption(st.Verifier)), http.StatusFound)
}

func (o *OIDC) callback(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, msg string) {
		http.SetCookie(w, o.cookie(loginCookie, "", callbackPath, 0))
		http.Error(w, "Login failed: "+msg, status)
	}

	c, err := r.Cookie(loginCookie)
	if err != nil {
		fail(http.StatusBadRequest, "no login in progress; start again at /auth/login")
		return
	}
	var st loginState
	if o.sealer.Open("login", c.Value, &st) != nil || !o.now().Before(st.Expires) {
		fail(http.StatusBadRequest, "the login attempt expired; start again at /auth/login")
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.State)) != 1 {
		fail(http.StatusBadRequest, "state mismatch")
		return
	}
	if e := q.Get("error"); e != "" {
		fail(http.StatusForbidden, "the identity provider returned "+e)
		return
	}
	if q.Get("code") == "" {
		fail(http.StatusBadRequest, "no authorization code")
		return
	}

	ctx := o.issuerContext(r.Context())
	token, err := o.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		fail(http.StatusBadGateway, "code exchange failed")
		return
	}
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		fail(http.StatusBadGateway, "the identity provider returned no ID token")
		return
	}
	idToken, err := o.verifier.Verify(ctx, raw)
	if err != nil {
		fail(http.StatusForbidden, "the ID token is not valid")
		return
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(st.Nonce)) != 1 {
		fail(http.StatusForbidden, "nonce mismatch")
		return
	}
	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		fail(http.StatusForbidden, "the ID token has unreadable claims")
		return
	}
	user, err := o.userFromClaims(claims)
	if err != nil {
		fail(http.StatusForbidden, err.Error())
		return
	}

	sealed, err := o.sealer.Seal("session", Session{ID: randomToken(), User: user, CSRF: randomToken(), Expires: o.now().Add(o.cfg.SessionTTL)})
	if err != nil {
		fail(http.StatusInternalServerError, "could not create a session")
		return
	}
	if len(sealed) > maxCookieSize {
		fail(http.StatusForbidden, fmt.Sprintf("the %q claim is too large for a session cookie; narrow the groups the provider sends", o.cfg.GroupsClaim))
		return
	}
	// AUTH-16: who arrived, as Kubernetes will be asked about them. A group
	// bound under another spelling than the issuer's shows here.
	o.cfg.Log.Info("signed in", "username", user.Username, "groups", user.Groups)
	http.SetCookie(w, o.cookie(loginCookie, "", callbackPath, 0))
	http.SetCookie(w, o.cookie(sessionCookie, sealed, "/", o.cfg.SessionTTL))
	if o.endSession != nil {
		// AUTH-12: kept only to name this session to the issuer at sign-out.
		// One too large for a cookie is not kept; sign-out then goes without.
		hint, err := o.sealer.Seal("idtoken", raw)
		if err != nil || len(hint) > maxCookieSize {
			http.SetCookie(w, o.cookie(idTokenCookie, "", logoutPath, 0))
		} else {
			http.SetCookie(w, o.cookie(idTokenCookie, hint, logoutPath, o.cfg.SessionTTL))
		}
	}
	http.Redirect(w, r, st.ReturnTo, http.StatusFound)
}

func (o *OIDC) logout(w http.ResponseWriter, r *http.Request) {
	// AUTH-11: the session ends here, whoever else holds its cookie.
	if c, err := r.Cookie(sessionCookie); err == nil {
		var s Session
		if o.sealer.Open("session", c.Value, &s) == nil && s.ID != "" {
			o.revoke(s.ID, s.Expires)
		}
	}
	http.SetCookie(w, o.cookie(sessionCookie, "", "/", 0))
	w.Header().Set("Cache-Control", "no-store")
	if o.endSession == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// AUTH-12: and at the issuer, which the browser has to visit for that.
	next := *o.endSession
	q := next.Query()
	q.Set("client_id", o.cfg.ClientID)
	q.Set("post_logout_redirect_uri", o.afterLogout)
	if c, err := r.Cookie(idTokenCookie); err == nil {
		var raw string
		if o.sealer.Open("idtoken", c.Value, &raw) == nil && raw != "" {
			q.Set("id_token_hint", raw)
		}
	}
	next.RawQuery = q.Encode()
	http.SetCookie(w, o.cookie(idTokenCookie, "", logoutPath, 0))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]string{"redirect": next.String()})
}

// userFromClaims maps ID token claims to a User (AUTH-5).
func (o *OIDC) userFromClaims(claims map[string]any) (User, error) {
	username, _ := claims[o.cfg.UsernameClaim].(string)
	if username == "" {
		return User{}, fmt.Errorf("the ID token has no %q claim", o.cfg.UsernameClaim)
	}
	// As kube-apiserver does: an email used as identity must be verified
	// (AUTH-14).
	if o.cfg.UsernameClaim == "email" {
		if verified, present := claims["email_verified"]; present && verified != true {
			return User{}, errors.New("the email address is not verified at the issuer. Verify it there, or have flux-retro take the user name from another claim (--oidc-username-claim)")
		}
	}
	u := User{Username: o.cfg.UsernamePrefix + username}
	name, _ := claims["name"].(string)
	u.Name = identity(name)
	// An address the issuer says is not verified, or one that is not a plain
	// address, does not become the author of commits (AUTH-15).
	if email, _ := claims["email"].(string); identity(email) == email && strings.Count(email, "@") == 1 && !strings.Contains(email, " ") {
		if verified, present := claims["email_verified"]; !present || verified == true {
			u.Email = email
		}
	}
	if u.Name == "" {
		u.Name = username
	}
	switch g := claims[o.cfg.GroupsClaim].(type) {
	case []any:
		for _, v := range g {
			if s, ok := v.(string); ok && s != "" {
				u.Groups = append(u.Groups, o.cfg.GroupsPrefix+s)
			}
		}
	case string:
		if g != "" {
			u.Groups = []string{o.cfg.GroupsPrefix + g}
		}
	}
	return u, nil
}

// SafeReturnTo accepts only local paths as post-login destinations (AUTH-6).
func SafeReturnTo(target string) string {
	// A browser drops tabs and line breaks from an address, so "/\t/host"
	// would be read as "//host": any control character refuses the target.
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") ||
		strings.ContainsAny(target, "\\") || strings.HasPrefix(target, "/auth/") ||
		strings.IndexFunc(target, unicode.IsControl) >= 0 {
		return "/"
	}
	return target
}

// identity makes a name or an address from the issuer fit to stand in a
// commit's author line and trailer (AUTH-15): control characters, angle
// brackets and runs of spaces would let it add lines or fields there.
func identity(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r), unicode.IsSpace(r):
			return ' '
		case r == '<' || r == '>':
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
