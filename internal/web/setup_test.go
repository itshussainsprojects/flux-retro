package web

import (
	"strings"
	"testing"

	"github.com/kingdonb/flux-retro/internal/auth"
)

// Spec: UI-33 — the identity is named as Kubernetes gets it, groups and all,
// and the command quotes what a shell would split.
func TestAskedAbout(t *testing.T) {
	f := askedAbout(auth.User{Username: "oidc:kim", Groups: []string{"oidc:flux_retro_admins", "ops team", "it's"}})
	if !strings.Contains(f.Intro, "oidc:kim, in the groups oidc:flux_retro_admins, ops team, it's,") {
		t.Errorf("intro = %s", f.Intro)
	}
	want := `kubectl auth can-i list deployments.apps --namespace=<namespace> --as=oidc:kim --as-group=oidc:flux_retro_admins --as-group='ops team' --as-group='it'\''s'`
	if f.Text != want {
		t.Errorf("text = %s\nwant   %s", f.Text, want)
	}
	if got := shellWord(""); got != "''" {
		t.Errorf("empty word = %s", got)
	}
}
