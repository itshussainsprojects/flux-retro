// Package auth implements login and sessions (docs/spec/05-web.md, AUTH-*).
package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// User is a signed-in identity, named the way Kubernetes RBAC will see it.
type User struct {
	Username string   `json:"username"`
	Name     string   `json:"name,omitempty"`
	Email    string   `json:"email,omitempty"`
	Groups   []string `json:"groups,omitempty"`
}

// Session is what the session cookie holds: identity and expiry, never the
// provider's tokens (AUTH-3).
type Session struct {
	// ID names the session, so that signing out can end it (AUTH-11).
	ID      string    `json:"id,omitempty"`
	User    User      `json:"user"`
	CSRF    string    `json:"csrf"`
	Expires time.Time `json:"expires"`
}

// Authenticator resolves the session of a request and serves the login
// endpoints.
type Authenticator interface {
	// Session returns the request's valid session, if any.
	Session(r *http.Request) (*Session, bool)
	// Register adds the /auth/ routes.
	Register(mux *http.ServeMux)
	// Disabled reports whether authentication is turned off.
	Disabled() bool
}

// Sealer encrypts and authenticates cookie values with AES-256-GCM.
type Sealer struct {
	aead cipher.AEAD
}

// NewSealer returns a Sealer for a 32-byte key.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("session key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// RandomKey returns a fresh 32-byte key.
func RandomKey() []byte {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return key
}

// ParseKey decodes a base64 session key (standard or URL alphabet).
func ParseKey(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if key, err := enc.DecodeString(s); err == nil && len(key) == 32 {
			return key, nil
		}
	}
	return nil, errors.New("session key must be base64 of exactly 32 bytes")
}

// Seal encrypts v. purpose binds the ciphertext to one use, so a value
// sealed as a login cookie cannot be replayed as a session cookie.
func (s *Sealer) Seal(purpose string, v any) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(s.aead.Seal(nonce, nonce, plain, []byte(purpose))), nil
}

// Open reverses Seal. Any tampering, wrong key or wrong purpose is an error.
func (s *Sealer) Open(purpose, sealed string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil || len(raw) < s.aead.NonceSize() {
		return errors.New("malformed cookie")
	}
	nonce, ciphertext := raw[:s.aead.NonceSize()], raw[s.aead.NonceSize():]
	plain, err := s.aead.Open(nil, nonce, ciphertext, []byte(purpose))
	if err != nil {
		return errors.New("cookie failed authentication")
	}
	return json.Unmarshal(plain, v)
}

func randomToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// NoAuth is the --insecure-no-auth authenticator: every request is one fixed
// user (AUTH-9).
type NoAuth struct {
	User User
	csrf string
}

// NewNoAuth returns an authenticator that signs everyone in as username.
func NewNoAuth(username string) *NoAuth {
	return &NoAuth{User: User{Username: username, Name: username, Email: username}, csrf: randomToken()}
}

func (n *NoAuth) Session(*http.Request) (*Session, bool) {
	return &Session{User: n.User, CSRF: n.csrf, Expires: time.Now().Add(time.Hour)}, true
}

func (n *NoAuth) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/login", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/", http.StatusFound) })
	mux.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
}

func (n *NoAuth) Disabled() bool { return true }

// Mode names the kind of authentication for the UI.
func (n *NoAuth) Mode() string { return "none" }

// CheckNoAuthBind refuses --insecure-no-auth on anything but a loopback
// listener (AUTH-9).
func CheckNoAuthBind(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid web bind address %q: %w", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("--insecure-no-auth requires the web listener on a loopback address, not %q", addr)
}
