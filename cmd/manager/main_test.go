package main

import (
	"strings"
	"testing"
)

// Spec: AUTH-9 AUTH-10 — exactly one way in: sign-in, no login on loopback,
// or LAN mode. An unauthenticated UI is never what you get by leaving
// something out.
func TestCheckAuth(t *testing.T) {
	base := options{webAddr: ":9080", lanUser: "lan@localhost", devUser: "dev@localhost"}
	with := func(edit func(*options)) options {
		o := base
		edit(&o)
		return o
	}
	for name, c := range map[string]struct {
		o       options
		lan     bool
		wantErr string
	}{
		"nothing configured": {o: base, wantErr: "--oidc-issuer-url is required"},
		"sign-in":            {o: with(func(o *options) { o.oidc.IssuerURL = "https://idp.example.com" })},
		"no login on loopback": {o: with(func(o *options) {
			o.insecureNoAuth, o.webAddr = true, "127.0.0.1:9080"
		})},
		"no login on the pod's address": {o: with(func(o *options) { o.insecureNoAuth = true }), wantErr: "loopback"},
		"LAN mode": {o: with(func(o *options) {
			o.lanMode, o.lanHosts = true, "flux-retro.home.arpa"
		}), lan: true},
		"LAN mode without a host name": {o: with(func(o *options) { o.lanMode = true }), wantErr: "at least one host name"},
		"LAN mode and sign-in": {o: with(func(o *options) {
			o.lanMode, o.lanHosts, o.oidc.IssuerURL = true, "flux-retro.home.arpa", "https://idp.example.com"
		}), wantErr: "cannot be combined"},
		"LAN mode and no login": {o: with(func(o *options) {
			o.lanMode, o.lanHosts, o.insecureNoAuth, o.webAddr = true, "flux-retro.home.arpa", true, "127.0.0.1:9080"
		}), wantErr: "cannot be combined"},
		"LAN hosts alone do nothing": {o: with(func(o *options) { o.lanHosts = "flux-retro.home.arpa" }), wantErr: "--oidc-issuer-url is required"},
	} {
		lan, err := checkAuth(c.o)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: err = %v, want one about %q", name, err, c.wantErr)
		case (lan != nil) != c.lan:
			t.Errorf("%s: LAN authenticator = %v", name, lan)
		}
	}
}
