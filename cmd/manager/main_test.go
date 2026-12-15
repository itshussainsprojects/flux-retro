package main

import (
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/web"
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

// Spec: CTL-23 — a read-only instance never runs the controller, whatever
// the cluster serves, and is let in by the same rules as any other.
func TestReadOnly(t *testing.T) {
	all := flux.APIs{Flux: true, Images: true, Helm: true, Charts: true, Instances: true}
	if !all.Complete() {
		t.Fatal("the test's cluster should serve everything the controller needs")
	}
	if !(options{}).reconciles(all) {
		t.Error("an instance that is not read-only runs no controller on a complete cluster")
	}
	if (options{}).reconciles(flux.APIs{Flux: true}) {
		t.Error("the controller runs without the image APIs")
	}
	for _, apis := range []flux.APIs{all, {Flux: true}, {}} {
		if (options{readOnly: true}).reconciles(apis) {
			t.Errorf("a read-only instance runs the controller with %+v", apis)
		}
	}

	// What a server changes things with is given in one place, and a
	// read-only instance is given none of it.
	c, secrets := fake.NewClientBuilder().Build(), fake.NewClientBuilder().Build()
	s := &web.Server{}
	w := (options{workDir: "/work"}).wire(s, c, secrets, annotations.Config{}, gitops.Identity{})
	if w == nil || s.Writer != w || s.Client == nil || s.APIReader == nil || s.ReadOnly {
		t.Errorf("an instance that is not read-only was wired with writer %v, client %v, reader of Secrets %v, read-only %v", w, s.Client, s.APIReader, s.ReadOnly)
	}
	s = &web.Server{}
	if w := (options{readOnly: true, workDir: "/work"}).wire(s, c, secrets, annotations.Config{}, gitops.Identity{}); w != nil {
		t.Error("a read-only instance was given a Git writer")
	}
	if s.Writer != nil || s.Client != nil || s.APIReader != nil {
		t.Errorf("a read-only server holds something to write with: writer %v, client %v, reader of Secrets %v", s.Writer, s.Client, s.APIReader)
	}
	if !s.ReadOnly {
		t.Error("a read-only instance's server is not marked read-only")
	}

	// Read-only does not loosen how people get in.
	if _, err := checkAuth(options{readOnly: true, webAddr: ":9080"}); err == nil {
		t.Error("a read-only instance started with no sign-in configured")
	}
	if _, err := checkAuth(options{readOnly: true, insecureNoAuth: true, webAddr: ":9080"}); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Errorf("a read-only instance with no login on the pod's address: %v", err)
	}
	if _, err := checkAuth(options{readOnly: true, insecureNoAuth: true, webAddr: "127.0.0.1:9080"}); err != nil {
		t.Errorf("a read-only instance with no login on loopback: %v", err)
	}
	if got := (options{readOnly: true}).access(); !strings.Contains(got, "change nothing") {
		t.Errorf("a read-only instance logs %q for what everyone may do", got)
	}
}
