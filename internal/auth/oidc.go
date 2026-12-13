package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	sessionCookie = "fluxretro_session"
	loginCookie   = "fluxretro_login"
	callbackPath  = "/auth/callback"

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
}

// OIDC is the Authorization Code + PKCE authenticator.
type OIDC struct {
	cfg      Config
	sealer   *Sealer
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	now      func() time.Time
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
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery failed for %s: %w", cfg.IssuerURL, err)
	}
	return &OIDC{
		cfg:    cfg,
		sealer: sealer,
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       cfg.Scopes,
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		now:      time.Now,
	}, nil
}

func (o *OIDC) Disabled() bool { return false }

func (o *OIDC) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/login", o.login)
	mux.HandleFunc("GET "+callbackPath, o.callback)
	mux.HandleFunc("POST /auth/logout", o.logout)
}

// Session returns the session in the request's cookie, if it is authentic
// and has not expired (AUTH-3).
func (o *OIDC) Session(r *http.Request) (*Session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, false
	}
	var s Session
	if o.sealer.Open("session", c.Value, &s) != nil || !o.now().Before(s.Expires) || s.User.Username == "" {
		return nil, false
	}
	return &s, true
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

	token, err := o.oauth.Exchange(r.Context(), q.Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		fail(http.StatusBadGateway, "code exchange failed")
		return
	}
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		fail(http.StatusBadGateway, "the identity provider returned no ID token")
		return
	}
	idToken, err := o.verifier.Verify(r.Context(), raw)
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

	sealed, err := o.sealer.Seal("session", Session{User: user, CSRF: randomToken(), Expires: o.now().Add(o.cfg.SessionTTL)})
	if err != nil {
		fail(http.StatusInternalServerError, "could not create a session")
		return
	}
	if len(sealed) > maxCookieSize {
		fail(http.StatusForbidden, fmt.Sprintf("the %q claim is too large for a session cookie; narrow the groups the provider sends", o.cfg.GroupsClaim))
		return
	}
	http.SetCookie(w, o.cookie(loginCookie, "", callbackPath, 0))
	http.SetCookie(w, o.cookie(sessionCookie, sealed, "/", o.cfg.SessionTTL))
	http.Redirect(w, r, st.ReturnTo, http.StatusFound)
}

func (o *OIDC) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, o.cookie(sessionCookie, "", "/", 0))
	w.WriteHeader(http.StatusNoContent)
}

// userFromClaims maps ID token claims to a User (AUTH-5).
func (o *OIDC) userFromClaims(claims map[string]any) (User, error) {
	username, _ := claims[o.cfg.UsernameClaim].(string)
	if username == "" {
		return User{}, fmt.Errorf("the ID token has no %q claim", o.cfg.UsernameClaim)
	}
	// As kube-apiserver does: an email used as identity must be verified.
	if o.cfg.UsernameClaim == "email" {
		if verified, present := claims["email_verified"]; present && verified != true {
			return User{}, errors.New("the email address is not verified")
		}
	}
	u := User{Username: o.cfg.UsernamePrefix + username}
	u.Name, _ = claims["name"].(string)
	u.Email, _ = claims["email"].(string)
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
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") ||
		strings.ContainsAny(target, "\\\r\n") || strings.HasPrefix(target, "/auth/") {
		return "/"
	}
	return target
}
