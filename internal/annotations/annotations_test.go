package annotations

import (
	"reflect"
	"strings"
	"testing"
)

const p = DefaultPrefix + "/"

func mustParse(t *testing.T, c Config, ann map[string]string) Intent {
	t.Helper()
	in, err := c.Parse(ann)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return in
}

func TestTracking(t *testing.T) {
	c := Config{}
	t.Run("ANN-1 true is tracked and automated", func(t *testing.T) {
		in := mustParse(t, c, map[string]string{p + "automated": "true"})
		if !in.Tracked || !in.Automated {
			t.Fatalf("got %+v", in)
		}
	})
	t.Run("ANN-1 false is tracked only", func(t *testing.T) {
		in := mustParse(t, c, map[string]string{p + "automated": "false"})
		if !in.Tracked || in.Automated {
			t.Fatalf("got %+v", in)
		}
	})
	t.Run("ANN-2 other values are errors, not untracked", func(t *testing.T) {
		for _, v := range []string{"", "yes", "True", "1"} {
			if _, err := c.Parse(map[string]string{p + "automated": v}); err == nil {
				t.Errorf("value %q: expected an error", v)
			}
		}
	})
	t.Run("ANN-3 policy alone does not track", func(t *testing.T) {
		in := mustParse(t, c, map[string]string{p + "policy": "semver:^1"})
		if in.Tracked || in.Automated {
			t.Fatalf("got %+v", in)
		}
	})
	t.Run("custom prefix", func(t *testing.T) {
		c := Config{Prefix: "retro.example.com"}
		in := mustParse(t, c, map[string]string{"retro.example.com/automated": "true", p + "automated": "false"})
		if !in.Automated {
			t.Fatalf("custom prefix not honoured: %+v", in)
		}
	})
}

func TestSelect(t *testing.T) {
	c := Config{}
	regular, init := []string{"app", "sidecar"}, []string{"migrate"}

	t.Run("ANN-4 default is all regular containers", func(t *testing.T) {
		got, err := mustParse(t, c, map[string]string{p + "automated": "true"}).Select(regular, init)
		if err != nil || !reflect.DeepEqual(got, regular) {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("ANN-5 explicit list may name init containers", func(t *testing.T) {
		in := mustParse(t, c, map[string]string{p + "containers": " app , migrate "})
		got, err := in.Select(regular, init)
		if err != nil || !reflect.DeepEqual(got, []string{"app", "migrate"}) {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("ANN-6 unknown container is an error", func(t *testing.T) {
		in := mustParse(t, c, map[string]string{p + "containers": "app,nope"})
		if _, err := in.Select(regular, init); err == nil || !strings.Contains(err.Error(), "nope") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestParsePolicy(t *testing.T) {
	cases := []struct {
		name                  string
		expr, filter, extract string
		want                  Policy
	}{
		{"ANN-7 semver", "semver:^1.0.0", "", "", Policy{SemVer: "^1.0.0"}},
		{"ANN-7 semver range with spaces", "semver: >=1.0.0 <2.0.0", "", "", Policy{SemVer: ">=1.0.0 <2.0.0"}},
		{"ANN-8 numerical", "numerical:desc", "", "", Policy{Numerical: "desc"}},
		{"ANN-8 numerical default order", "numerical", "", "", Policy{Numerical: "asc"}},
		{"ANN-8 alphabetical", "alphabetical:asc", "", "", Policy{Alphabetical: "asc"}},
		{"ANN-9 glob", "glob:main-*", "", "", Policy{Alphabetical: "asc", Filter: `^main-.*$`}},
		{"ANN-9 glob escapes literals", "glob:v1.*", "", "", Policy{Alphabetical: "asc", Filter: `^v1\..*$`}},
		{"ANN-9 regexp", "regexp:^v[0-9]+$", "", "", Policy{Alphabetical: "asc", Filter: `^v[0-9]+$`}},
		{"ANN-10 filter and extract", "numerical:asc", `^main-[a-f0-9]+-(?P<ts>[0-9]+)$`, "$ts",
			Policy{Numerical: "asc", Filter: `^main-[a-f0-9]+-(?P<ts>[0-9]+)$`, Extract: "$ts"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParsePolicy(c.expr, c.filter, c.extract)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}

	bad := []struct{ name, expr, filter, extract string }{
		{"ANN-7 semver without range", "semver:", "", ""},
		{"ANN-10 extract without filter", "numerical:asc", "", "$ts"},
		{"ANN-10 filter with glob", "glob:v*", "^v", ""},
		{"ANN-13 unknown kind", "newest", "", ""},
		{"ANN-13 unknown order", "numerical:up", "", ""},
		{"ANN-13 empty glob", "glob:", "", ""},
		{"ANN-13 invalid filter", "numerical:asc", "([", ""},
		{"ANN-13 invalid regexp policy", "regexp:([", "", ""},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			if _, err := ParsePolicy(c.expr, c.filter, c.extract); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestPolicyResolution(t *testing.T) {
	c := Config{}
	t.Run("ANN-11 per-container wins", func(t *testing.T) {
		in := mustParse(t, c, map[string]string{
			p + "policy":         "semver:^1",
			p + "policy.sidecar": "numerical:desc",
			p + "filter":         "^v",
			p + "filter.sidecar": "^[0-9]+$",
		})
		app, _ := in.PolicyFor("app")
		side, _ := in.PolicyFor("sidecar")
		if app != (Policy{SemVer: "^1", Filter: "^v"}) {
			t.Errorf("app = %+v", app)
		}
		if side != (Policy{Numerical: "desc", Filter: "^[0-9]+$"}) {
			t.Errorf("sidecar = %+v", side)
		}
	})
	t.Run("ANN-12 default is semver:*", func(t *testing.T) {
		in := mustParse(t, c, map[string]string{p + "automated": "true"})
		got, err := in.PolicyFor("app")
		if err != nil || got != (Policy{SemVer: "*"}) {
			t.Fatalf("got %+v, %v", got, err)
		}
		if expr, defaulted := in.PolicyExpr("app"); expr != DefaultPolicy || !defaulted {
			t.Fatalf("PolicyExpr = %q, %v", expr, defaulted)
		}
	})
	t.Run("ANN-13 a bad per-container policy fails Parse", func(t *testing.T) {
		_, err := c.Parse(map[string]string{p + "automated": "true", p + "policy.app": "bogus:1"})
		if err == nil || !strings.Contains(err.Error(), `"app"`) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestLegacy(t *testing.T) {
	ann := map[string]string{
		"fluxcd.io/automated": "true",
		"fluxcd.io/tag.app":   "glob:master-*",
	}
	t.Run("ANN-14 ignored unless enabled", func(t *testing.T) {
		in := mustParse(t, Config{}, ann)
		if in.Tracked {
			t.Fatal("legacy annotations read without --legacy-annotations")
		}
	})
	t.Run("ANN-14 read when enabled", func(t *testing.T) {
		in := mustParse(t, Config{Legacy: true}, ann)
		if !in.Automated {
			t.Fatal("not automated")
		}
		got, _ := in.PolicyFor("app")
		if got != (Policy{Alphabetical: "asc", Filter: "^master-.*$"}) {
			t.Fatalf("policy = %+v", got)
		}
	})
	t.Run("ANN-14 modern wins", func(t *testing.T) {
		both := map[string]string{
			"fluxcd.io/automated": "true", p + "automated": "false",
			"fluxcd.io/tag.app": "glob:master-*", p + "policy.app": "semver:^2",
		}
		in := mustParse(t, Config{Legacy: true}, both)
		if in.Automated {
			t.Fatal("legacy automated won")
		}
		if got, _ := in.PolicyFor("app"); got != (Policy{SemVer: "^2"}) {
			t.Fatalf("policy = %+v", got)
		}
	})
}

func TestRender(t *testing.T) {
	c := Config{}
	str := func(s string) *string { return &s }

	t.Run("ANN-15 automated only", func(t *testing.T) {
		got := c.Render(true, nil)
		want := Change{Set: map[string]string{p + "automated": "true"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("ANN-15 explicit policy", func(t *testing.T) {
		got := c.Render(false, str("semver:^6"))
		want := Change{Set: map[string]string{p + "automated": "false", p + "policy": "semver:^6"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("ANN-15 default policy is removed, not written", func(t *testing.T) {
		got := c.Render(true, str(DefaultPolicy))
		want := Change{Set: map[string]string{p + "automated": "true"}, Remove: []string{p + "policy"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("ANN-15 untrack removes only our annotations", func(t *testing.T) {
		got := c.RenderUntrack(map[string]string{
			p + "automated": "true", p + "policy.app": "semver:^1", "app.kubernetes.io/name": "x",
		})
		want := Change{Remove: []string{p + "automated", p + "policy.app"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestLock(t *testing.T) {
	c := Config{}
	t.Run("ANN-16 locked true locks without tracking", func(t *testing.T) {
		in := mustParse(t, c, map[string]string{p + "locked": "true", p + "locked_user": "jane", p + "locked_msg": "freeze"})
		if !in.Locked || in.Tracked || in.Automated {
			t.Fatalf("got %+v", in)
		}
		if in.LockedUser != "jane" || in.LockedMessage != "freeze" {
			t.Fatalf("got user %q message %q", in.LockedUser, in.LockedMessage)
		}
	})
	t.Run("ANN-16 false and absent are unlocked", func(t *testing.T) {
		for _, ann := range []map[string]string{{p + "locked": "false"}, {p + "automated": "true"}} {
			if in := mustParse(t, c, ann); in.Locked {
				t.Fatalf("%v: locked", ann)
			}
		}
	})
	t.Run("ANN-16 other values are invalid", func(t *testing.T) {
		if _, err := c.Parse(map[string]string{p + "locked": "yes"}); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("ANN-17 locking records who and why", func(t *testing.T) {
		got := c.RenderLock(true, " jane@example.com ", "release freeze")
		want := Change{Set: map[string]string{
			p + "locked": "true", p + "locked_user": "jane@example.com", p + "locked_msg": "release freeze",
		}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("ANN-17 locking without a reason drops an old one", func(t *testing.T) {
		got := c.RenderLock(true, "jane", "")
		if _, ok := got.Set[p+"locked_msg"]; ok || !reflect.DeepEqual(got.Remove, []string{p + "locked_msg"}) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("ANN-17 unlocking removes all three", func(t *testing.T) {
		got := c.RenderLock(false, "jane", "ignored")
		if len(got.Set) != 0 || !reflect.DeepEqual(got.Remove, []string{p + "locked", p + "locked_msg", p + "locked_user"}) {
			t.Fatalf("got %+v", got)
		}
	})
}
