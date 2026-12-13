package auth

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
)

// LAN is the --lan-mode authenticator (AUTH-10): there is no sign-in, and
// everyone who can reach the listener is one shared user. Unlike NoAuth it
// may listen on the pod's address, so it guards what little it can: it
// answers only for the host names it was given, and never for a request that
// arrived over HTTPS.
type LAN struct {
	*NoAuth
	hosts map[string]bool
}

// NewLAN returns the LAN-mode authenticator. hosts are the names the UI is
// reached by; at least one is required.
func NewLAN(username string, hosts []string) (*LAN, error) {
	if strings.TrimSpace(username) == "" {
		return nil, errors.New("LAN mode needs a user name")
	}
	l := &LAN{NoAuth: NewNoAuth(username), hosts: map[string]bool{}}
	for _, h := range hosts {
		name := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
		if name == "" {
			continue
		}
		if strings.ContainsAny(name, "/:*@ \t") {
			return nil, fmt.Errorf("LAN mode host %q must be a bare host name: no scheme, port, path or wildcard", h)
		}
		l.hosts[name] = true
	}
	if len(l.hosts) == 0 {
		return nil, errors.New("LAN mode needs at least one host name to answer for (--lan-hosts)")
	}
	return l, nil
}

// Mode names the kind of authentication for the UI.
func (l *LAN) Mode() string { return "lan" }

// Hosts lists the names LAN mode answers for, sorted.
func (l *LAN) Hosts() []string {
	out := make([]string, 0, len(l.hosts))
	for h := range l.hosts {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// Guard refuses the requests LAN mode must not serve (AUTH-10).
//
// The host name check is what stops DNS rebinding: a page on another site
// can point its own name at this address, but the browser then sends that
// name as Host. The HTTPS check keeps LAN mode on the network it is for: an
// https address is one people reach from farther away, and that needs
// sign-in.
func (l *LAN) Guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil || forwardedProto(r) == "https" {
			http.Error(w, "flux-retro is in LAN mode, which has no sign-in and is served over plain HTTP only. Configure sign-in to serve it over HTTPS.", http.StatusForbidden)
			return
		}
		if host := hostName(r.Host); !l.hosts[host] && !isLoopbackHost(host) {
			http.Error(w, fmt.Sprintf("flux-retro is in LAN mode and does not answer for the host name %q.", host), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// forwardedProto is the scheme the first proxy saw, if it said.
func forwardedProto(r *http.Request) string {
	first, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.ToLower(strings.TrimSpace(first))
}

// hostName is a Host header without its port, in lower case.
func hostName(hostport string) string {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// isLoopbackHost is true for the names a port-forward is reached by.
func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
