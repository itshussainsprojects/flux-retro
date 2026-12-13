package gitops

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/kingdonb/flux-retro/internal/annotations"
)

const second = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: cart
  namespace: default
spec:
  template:
    spec:
      containers:
        - name: cart
          image: ghcr.io/example/cart:1.0.0
`

func TestDiffLines(t *testing.T) {
	cases := []struct {
		name     string
		old, new string
		want     []DiffLine
	}{
		{"GIT-13 a changed line", "a\nb\nc\n", "a\nB\nc\n", []DiffLine{{"-", 2, "b"}, {"+", 2, "B"}}},
		{"GIT-13 an added line", "a\nc\n", "a\nb\nc\n", []DiffLine{{"+", 2, "b"}}},
		{"GIT-13 a removed line", "a\nb\nc\n", "a\nc\n", []DiffLine{{"-", 2, "b"}}},
		{"GIT-13 two separate changes", "a\nb\nc\nd\ne\n", "a\nB\nc\nd\nE\n", []DiffLine{{"-", 2, "b"}, {"+", 2, "B"}, {"-", 5, "e"}, {"+", 5, "E"}}},
		{"GIT-13 identical", "a\nb\n", "a\nb\n", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DiffLines([]byte(tc.old), []byte(tc.new)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestDryRun(t *testing.T) {
	ctx := context.Background()
	r := newRemote(t, map[string]string{"apps/podinfo.yaml": manifest})
	w := newWriter(t)

	t.Run("GIT-13 the plan lists the changed lines and commits nothing", func(t *testing.T) {
		n := r.Commits()
		out, err := w.Check(ctx, target(r), Edit{Tag: &TagChange{Container: "app", Tag: "6.7.1"}}, "")
		if err != nil || !out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		want := []FileDiff{{Path: "apps/podinfo.yaml", Lines: []DiffLine{
			{"-", 11, "          image: ghcr.io/stefanprodan/podinfo:6.5.0"},
			{"+", 11, "          image: ghcr.io/stefanprodan/podinfo:6.7.1"},
		}}}
		if !reflect.DeepEqual(out.Files, want) {
			t.Fatalf("files = %+v", out.Files)
		}
		if r.Commits() != n || !strings.Contains(r.File("apps/podinfo.yaml"), "podinfo:6.5.0") {
			t.Fatal("the dry run changed the remote")
		}
	})
	t.Run("GIT-13 the plan reports the problems of the real operation", func(t *testing.T) {
		out, err := w.Check(ctx, target(r), Edit{Tag: &TagChange{Container: "nope", Tag: "1"}}, "")
		if err != nil || len(out.Problems) != 1 || out.Changed || len(out.Files) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	})
	t.Run("GIT-13 nothing to change", func(t *testing.T) {
		out, err := w.Check(ctx, target(r), Edit{Tag: &TagChange{Container: "app", Tag: "6.5.0"}}, "")
		if err != nil || out.Changed || len(out.Files) != 0 || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	})
}

func TestReleaseMany(t *testing.T) {
	ctx := context.Background()
	// Two workloads in one file and one in another.
	r := newRemote(t, map[string]string{
		"apps/all.yaml":   manifest + "---\n" + second,
		"apps/third.yaml": strings.ReplaceAll(second, "cart", "third"),
	})
	w := newWriter(t)
	step := func(name, container, tag string) Step {
		tg := target(r)
		tg.Name = name
		return Step{Target: tg, Edit: Edit{Tag: &TagChange{Container: container, Tag: tag}}}
	}

	t.Run("GIT-14 any refusal means no commit", func(t *testing.T) {
		n := r.Commits()
		out, err := w.ApplyAll(ctx, []Step{step("podinfo", "app", "6.7.1"), step("cart", "missing", "2.0.0")}, Commit{Subject: "update 2 images"})
		if err != nil || out.Changed || len(out.Problems) != 1 || out.Problems[0].Workload != "default/cart" {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if r.Commits() != n {
			t.Fatal("a commit was pushed")
		}
	})
	t.Run("GIT-14 several workloads land in one commit", func(t *testing.T) {
		n := r.Commits()
		steps := []Step{step("podinfo", "app", "6.7.1"), step("cart", "cart", "2.0.0"), step("third", "third", "3.0.0")}
		plan, err := w.CheckAll(ctx, steps, "")
		if err != nil || !plan.Changed || len(plan.Files) != 2 {
			t.Fatalf("plan = %+v, err = %v", plan, err)
		}
		out, err := w.ApplyAll(ctx, steps, Commit{Subject: "update 3 images", Body: []string{"Workload: Deployment default/podinfo", "Workload: Deployment default/cart"}})
		if err != nil || !out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if r.Commits() != n+1 {
			t.Fatalf("commits: %d -> %d", n, r.Commits())
		}
		all := r.File("apps/all.yaml")
		if !strings.Contains(all, "podinfo:6.7.1") || !strings.Contains(all, "cart:2.0.0") || !strings.Contains(r.File("apps/third.yaml"), "third:3.0.0") {
			t.Fatalf("remote files:\n%s", all)
		}
		if msg := r.Head().Message; !strings.Contains(msg, "default/podinfo") || !strings.Contains(msg, "default/cart") {
			t.Fatalf("message:\n%s", msg)
		}
	})
}

// Spec: GIT-15.
func TestSetLock(t *testing.T) {
	ctx := context.Background()
	marked := strings.Replace(manifest, "podinfo:6.5.0", appMarker, 1)
	marked = strings.Replace(marked, "  name: podinfo\n", "  name: podinfo\n  annotations:\n    "+annotations.DefaultPrefix+"/automated: \"true\"\n", 1)
	r := newRemote(t, map[string]string{"apps/podinfo.yaml": marked})
	w := newWriter(t)
	cfg := annotations.Config{}

	lock := cfg.RenderLock(true, "jane@example.com", "release freeze")
	out, err := w.Apply(ctx, target(r), Edit{
		Annotations: &lock,
		Markers:     []MarkerChange{{Container: "app", Policy: "podinfo-app", Present: false}},
	}, Commit{Subject: "lock default/podinfo"})
	if err != nil || !out.Changed {
		t.Fatalf("lock: out = %+v, err = %v", out, err)
	}
	got := r.File("apps/podinfo.yaml")
	for _, want := range []string{`/locked: "true"`, `/locked_user: "jane@example.com"`, `/locked_msg: "release freeze"`, `/automated: "true"`} {
		if !strings.Contains(got, want) {
			t.Errorf("after locking, missing %s in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "$imagepolicy\": \"default:podinfo-app") {
		t.Fatalf("locking left the marker:\n%s", got)
	}
	if r.Commits() != 2 {
		t.Fatalf("lock took %d commits", r.Commits()-1)
	}

	unlock := cfg.RenderLock(false, "", "")
	out, err = w.Apply(ctx, target(r), Edit{
		Annotations: &unlock,
		Markers:     []MarkerChange{{Container: "app", Policy: "podinfo-app", Present: true}},
		LiveImages:  map[string]string{"app": "ghcr.io/stefanprodan/podinfo:6.5.0"},
	}, Commit{Subject: "unlock default/podinfo"})
	if err != nil || !out.Changed {
		t.Fatalf("unlock: out = %+v, err = %v", out, err)
	}
	if got := r.File("apps/podinfo.yaml"); got != marked {
		t.Fatalf("lock then unlock is not the identity:\n%s", got)
	}
}

func TestLog(t *testing.T) {
	ctx := context.Background()
	r := newRemote(t, map[string]string{"apps/podinfo.yaml": manifest})
	w := newWriter(t)
	jane := Identity{Name: "Jane", Email: "jane@example.com"}
	for _, tag := range []string{"6.6.0", "6.7.0", "6.8.0"} {
		if _, err := w.Apply(ctx, target(r), Edit{Tag: &TagChange{Container: "app", Tag: tag}},
			Commit{Subject: "update default/podinfo app to " + tag, Body: []string{"Workload: Deployment default/podinfo"}, Author: &jane}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("GIT-16 newest first with subject, body, author and time", func(t *testing.T) {
		log, err := w.Repos.Log(ctx, ref(r), Credentials{}, 10)
		if err != nil || len(log) != 4 {
			t.Fatalf("log = %+v, err = %v", log, err)
		}
		top := log[0]
		if top.SHA != r.SHA() || top.Subject != "flux-retro: update default/podinfo app to 6.8.0" || top.Author != jane || top.When.IsZero() {
			t.Fatalf("top = %+v", top)
		}
		if !strings.Contains(top.Body, "Workload: Deployment default/podinfo") || !strings.Contains(top.Body, "Requested-by: Jane <jane@example.com>") {
			t.Fatalf("body = %q", top.Body)
		}
	})
	t.Run("GIT-16 the limit is honoured", func(t *testing.T) {
		log, err := w.Repos.Log(ctx, ref(r), Credentials{}, 2)
		if err != nil || len(log) != 2 || !strings.HasSuffix(log[1].Subject, "6.7.0") {
			t.Fatalf("log = %+v, err = %v", log, err)
		}
	})
	t.Run("GIT-16 the working clone is left alone", func(t *testing.T) {
		out, err := w.Check(ctx, target(r), Edit{Tag: &TagChange{Container: "app", Tag: "6.9.0"}}, r.SHA())
		if err != nil || !out.Changed || out.Head != r.SHA() {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	})
}

func TestCanPush(t *testing.T) {
	ctx := context.Background()
	t.Run("GIT-17 a writable remote", func(t *testing.T) {
		r := newRemote(t, map[string]string{"apps/podinfo.yaml": manifest})
		n := r.Commits()
		if got := CanPush(ctx, r.URL(), Credentials{}); !got.OK {
			t.Fatalf("got %+v", got)
		}
		if r.Commits() != n {
			t.Fatal("the check pushed something")
		}
	})
	t.Run("GIT-17 a read-only token is turned away", func(t *testing.T) {
		var asked string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked = r.URL.Query().Get("service")
			http.Error(w, "write access to repository not granted", http.StatusForbidden)
		}))
		defer srv.Close()
		got := CanPush(ctx, srv.URL+"/org/fleet.git", Credentials{Username: "git", Password: "s3cret"})
		if got.OK || !got.Denied || got.Message == "" {
			t.Fatalf("got %+v", got)
		}
		if asked != "git-receive-pack" {
			t.Fatalf("asked for service %q", asked)
		}
		if strings.Contains(got.Message, "s3cret") {
			t.Fatalf("message leaks the password: %s", got.Message)
		}
	})
	t.Run("GIT-17 an unreachable remote is a failure, not a refusal", func(t *testing.T) {
		got := CanPush(ctx, "http://127.0.0.1:1/org/fleet.git", Credentials{})
		if got.OK || got.Denied || got.Message == "" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("GIT-17 ssh without known_hosts is a configuration failure", func(t *testing.T) {
		got := CanPush(ctx, "ssh://git@example.com/org/fleet", Credentials{Identity: []byte("x")})
		if got.OK || got.Message == "" {
			t.Fatalf("got %+v", got)
		}
	})
}
