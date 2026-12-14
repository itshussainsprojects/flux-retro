package gitops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"golang.org/x/crypto/ssh"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/gittest"
	"github.com/kingdonb/flux-retro/internal/locate"
)

const manifest = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: podinfo
  namespace: default
spec:
  template:
    spec:
      containers:
        - name: app
          image: ghcr.io/stefanprodan/podinfo:6.5.0
        - name: sidecar
          image: envoy:v1.30.0 # {"$imagepolicy": "flux-system:handwritten"}
`

var bot = Identity{Name: "flux-retro", Email: "flux-retro@example.com"}

type remote = gittest.Remote

func newRemote(t *testing.T, files map[string]string) *remote { return gittest.New(t, files) }

func ref(r *remote) RepoRef { return RepoRef{URL: r.URL(), Branch: gittest.Branch} }

func newWriter(t *testing.T) *Writer {
	return &Writer{Repos: &Repos{WorkDir: t.TempDir(), Bot: bot}}
}

func target(r *remote) Target {
	return Target{Repo: ref(r), Source: locate.Source{Path: "./apps"}, Namespace: "default", Name: "podinfo"}
}

const appMarker = `podinfo:6.5.0 # {"$imagepolicy": "default:podinfo-app"}`

func TestEnsureMarkers(t *testing.T) {
	ctx := context.Background()
	r := newRemote(t, map[string]string{"apps/podinfo.yaml": manifest})
	w := newWriter(t)
	add := Edit{Markers: []MarkerChange{{Container: "app", Policy: "podinfo-app", Present: true}}}

	t.Run("GIT-9 Check reports a needed change without committing", func(t *testing.T) {
		before := r.Head().Hash.String()
		out, err := w.Check(ctx, target(r), add, "")
		if err != nil || !out.Changed || len(out.Problems) != 0 || out.Head != before {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if r.Head().Hash.String() != before {
			t.Fatal("Check pushed a commit")
		}
	})
	t.Run("GIT-1 GIT-2 GIT-9 Apply commits and pushes the marker", func(t *testing.T) {
		out, err := w.Apply(ctx, target(r), add, Commit{Subject: "automate default/podinfo"})
		if err != nil || !out.Changed {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if out.Head != r.Head().Hash.String() {
			t.Fatalf("head %s is not the remote head", out.Head)
		}
		got := r.File("apps/podinfo.yaml")
		if got != strings.Replace(manifest, "podinfo:6.5.0", appMarker, 1) {
			t.Fatalf("remote file:\n%s", got)
		}
	})
	t.Run("GIT-2 applying again makes no commit", func(t *testing.T) {
		n := r.Commits()
		out, err := w.Apply(ctx, target(r), add, Commit{Subject: "automate default/podinfo"})
		if err != nil || out.Changed || out.Head != r.Head().Hash.String() || r.Commits() != n {
			t.Fatalf("out = %+v, err = %v, commits %d -> %d", out, err, n, r.Commits())
		}
		chk, _ := w.Check(ctx, target(r), add, out.Head)
		if chk.Changed {
			t.Fatal("Check still wants a change")
		}
	})
	t.Run("GIT-9 removing restores the file", func(t *testing.T) {
		rm := Edit{Markers: []MarkerChange{{Container: "app", Policy: "podinfo-app", Present: false}}}
		out, err := w.Apply(ctx, target(r), rm, Commit{Subject: "stop automating default/podinfo"})
		if err != nil || !out.Changed {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if r.File("apps/podinfo.yaml") != manifest {
			t.Fatalf("remote file:\n%s", r.File("apps/podinfo.yaml"))
		}
	})
	t.Run("GIT-9 removing a marker for a container Git no longer has is not a problem", func(t *testing.T) {
		rm := Edit{Markers: []MarkerChange{{Container: "gone", Policy: "podinfo-gone", Present: false}}}
		out, err := w.Check(ctx, target(r), rm, "")
		if err != nil || out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	})
}

func TestAllOrNothing(t *testing.T) {
	ctx := context.Background()
	r := newRemote(t, map[string]string{"apps/podinfo.yaml": manifest})
	w := newWriter(t)
	before := r.Head().Hash.String()

	t.Run("GIT-12 one refused container means no commit at all", func(t *testing.T) {
		e := Edit{Markers: []MarkerChange{
			{Container: "app", Policy: "podinfo-app", Present: true},
			{Container: "sidecar", Policy: "podinfo-sidecar", Present: true}, // has a foreign marker
			{Container: "ghost", Policy: "podinfo-ghost", Present: true},
		}}
		out, err := w.Apply(ctx, target(r), e, Commit{Subject: "x"})
		if err != nil || out.Changed {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		reasons := map[string]string{}
		for _, p := range out.Problems {
			reasons[p.Container] = p.Reason
		}
		if reasons["sidecar"] != "ForeignMarker" || reasons["ghost"] != locate.ReasonContainerNotFound || len(reasons) != 2 {
			t.Fatalf("problems = %+v", out.Problems)
		}
		if r.Head().Hash.String() != before {
			t.Fatal("a commit was pushed")
		}
	})
	t.Run("GIT-12 a workload that cannot be located", func(t *testing.T) {
		tg := target(r)
		tg.Name = "nope"
		out, err := w.Apply(ctx, tg, Edit{Markers: []MarkerChange{{Container: "app", Policy: "p", Present: true}}}, Commit{Subject: "x"})
		if err != nil || len(out.Problems) != 1 || out.Problems[0].Reason != locate.ReasonManifestNotFound {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	})
	t.Run("CTL-4 a marker is refused when Git and the cluster disagree", func(t *testing.T) {
		e := Edit{
			Markers:    []MarkerChange{{Container: "app", Policy: "podinfo-app", Present: true}},
			LiveImages: map[string]string{"app": "mirror.local/podinfo:6.5.0"},
		}
		out, err := w.Apply(ctx, target(r), e, Commit{Subject: "x"})
		if err != nil || len(out.Problems) != 1 || out.Problems[0].Reason != ReasonImageMismatch {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		e.LiveImages["app"] = "ghcr.io/stefanprodan/podinfo:6.4.0" // tag differs
		if out, _ := w.Check(ctx, target(r), e, ""); len(out.Problems) != 1 {
			t.Fatalf("tag mismatch not caught: %+v", out)
		}
		e.LiveImages["app"] = "ghcr.io/stefanprodan/podinfo:6.5.0"
		if out, _ := w.Check(ctx, target(r), e, ""); len(out.Problems) != 0 || !out.Changed {
			t.Fatalf("matching image refused: %+v", out)
		}
		if r.Head().Hash.String() != before {
			t.Fatal("a commit was pushed")
		}
	})
}

func TestSetAutomation(t *testing.T) {
	ctx := context.Background()
	r := newRemote(t, map[string]string{"apps/podinfo.yaml": manifest})
	w := newWriter(t)
	cfg := annotations.Config{}
	policy := "semver:^6.0.0"
	user := &Identity{Name: "Jane Doe", Email: "jane@example.com"}

	t.Run("GIT-10 annotations and markers land in one commit", func(t *testing.T) {
		ch := cfg.Render(true, &policy)
		n := r.Commits()
		out, err := w.Apply(ctx, target(r), Edit{
			Annotations: &ch,
			Markers:     []MarkerChange{{Container: "app", Policy: "podinfo-app", Present: true}},
		}, Commit{Subject: "automate default/podinfo", Body: []string{"Workload: Deployment default/podinfo"}, Author: user})
		if err != nil || !out.Changed || r.Commits() != n+1 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		want := strings.Replace(manifest, "podinfo:6.5.0", appMarker, 1)
		want = strings.Replace(want, "  namespace: default\n", "  namespace: default\n  annotations:\n"+
			"    image-automation.fluxcd.io/automated: \"true\"\n"+
			"    image-automation.fluxcd.io/policy: \"semver:^6.0.0\"\n", 1)
		if got := r.File("apps/podinfo.yaml"); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
	})
	t.Run("GIT-4 GIT-5 author is the user, committer the bot, message has trailers", func(t *testing.T) {
		c := r.Head()
		if c.Author.Name != "Jane Doe" || c.Author.Email != "jane@example.com" {
			t.Errorf("author = %s <%s>", c.Author.Name, c.Author.Email)
		}
		if c.Committer.Name != bot.Name || c.Committer.Email != bot.Email {
			t.Errorf("committer = %s <%s>", c.Committer.Name, c.Committer.Email)
		}
		want := "flux-retro: automate default/podinfo\n\nWorkload: Deployment default/podinfo\nRequested-by: Jane Doe <jane@example.com>\n"
		if c.Message != want {
			t.Errorf("message = %q", c.Message)
		}
	})
	t.Run("GIT-10 untrack removes our annotations and the marker", func(t *testing.T) {
		out, err := w.Apply(ctx, target(r), Edit{
			Untrack: true,
			Markers: []MarkerChange{{Container: "app", Policy: "podinfo-app", Present: false}},
		}, Commit{Subject: "untrack default/podinfo"})
		if err != nil || !out.Changed {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if got := r.File("apps/podinfo.yaml"); got != manifest {
			t.Fatalf("remote file:\n%s", got)
		}
		if c := r.Head(); c.Author.Name != bot.Name {
			t.Errorf("controller commit author = %s", c.Author.Name)
		}
	})
}

func TestSetTag(t *testing.T) {
	ctx := context.Background()
	r := newRemote(t, map[string]string{
		"apps/podinfo.yaml": manifest,
		"overlay/kustomization.yaml": "resources:\n  - ../apps/podinfo.yaml\nnamePrefix: prod-\nimages:\n" +
			"  - name: ghcr.io/stefanprodan/podinfo\n    newTag: 6.5.1\n",
	})
	w := newWriter(t)

	t.Run("GIT-11 full image reference", func(t *testing.T) {
		out, err := w.Apply(ctx, target(r), Edit{Tag: &TagChange{Container: "app", Tag: "6.7.1"}}, Commit{Subject: "update"})
		if err != nil || !out.Changed {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if got := r.File("apps/podinfo.yaml"); got != strings.Replace(manifest, "podinfo:6.5.0", "podinfo:6.7.1", 1) {
			t.Fatalf("remote file:\n%s", got)
		}
	})
	t.Run("GIT-11 tag-only site", func(t *testing.T) {
		tg := target(r)
		tg.Source.Path, tg.Name = "./overlay", "prod-podinfo"
		out, err := w.Apply(ctx, tg, Edit{Tag: &TagChange{Container: "app", Tag: "6.8.0"}}, Commit{Subject: "update"})
		if err != nil || !out.Changed {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if got := r.File("overlay/kustomization.yaml"); !strings.HasSuffix(got, "    newTag: 6.8.0\n") {
			t.Fatalf("remote file:\n%s", got)
		}
	})
	t.Run("GIT-11 invalid tags are refused", func(t *testing.T) {
		n := r.Commits()
		for _, tag := range []string{"", "a b", "x # y", "../x", "v1\nimage: evil"} {
			out, err := w.Apply(ctx, target(r), Edit{Tag: &TagChange{Container: "app", Tag: tag}}, Commit{Subject: "update"})
			if err != nil || len(out.Problems) != 1 || out.Problems[0].Reason != "InvalidTag" {
				t.Errorf("tag %q: out = %+v, err = %v", tag, out, err)
			}
		}
		if r.Commits() != n {
			t.Fatal("a commit was pushed")
		}
	})
}

func TestReposChange(t *testing.T) {
	ctx := context.Background()

	t.Run("GIT-3 a moved branch is retried on the new head", func(t *testing.T) {
		r := newRemote(t, map[string]string{"a.txt": "one\n", "b.txt": "b\n"})
		repos := &Repos{WorkDir: t.TempDir(), Bot: bot}
		calls := 0
		res, err := repos.Change(ctx, ref(r), Credentials{}, Commit{Subject: "edit a"}, func(tree *Tree) error {
			calls++
			if calls == 1 {
				// Someone else pushes between our clone and our push.
				r.Push("concurrent", map[string]string{"b.txt": "changed elsewhere\n"})
			}
			data, err := tree.ReadFile("a.txt")
			if err != nil {
				return err
			}
			return tree.WriteFile("a.txt", append(data, "two\n"...))
		})
		if err != nil {
			t.Fatal(err)
		}
		if calls != 2 || !res.Changed {
			t.Fatalf("calls = %d, res = %+v", calls, res)
		}
		if r.File("a.txt") != "one\ntwo\n" || r.File("b.txt") != "changed elsewhere\n" {
			t.Fatalf("a = %q, b = %q", r.File("a.txt"), r.File("b.txt"))
		}
		if r.Commits() != 3 {
			t.Fatalf("commits = %d, want seed + concurrent + ours", r.Commits())
		}
	})

	t.Run("GIT-20 a change says how long its parts took", func(t *testing.T) {
		r := newRemote(t, map[string]string{"a.txt": "one\n"})
		repos := &Repos{WorkDir: t.TempDir(), Bot: bot}
		const thinking = 30 * time.Millisecond
		res, err := repos.Change(ctx, ref(r), Credentials{}, Commit{Subject: "edit a"}, func(tree *Tree) error {
			time.Sleep(thinking)
			return tree.WriteFile("a.txt", []byte("two\n"))
		})
		if err != nil || !res.Changed {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		if res.Took.Fetch <= 0 || res.Took.Push <= 0 || res.Took.Edit < thinking || res.Took.Edit > thinking+2*time.Second {
			t.Fatalf("took = %+v", res.Took)
		}
		// A change that writes nothing pushes nothing, and says so.
		res, err = repos.Change(ctx, ref(r), Credentials{}, Commit{Subject: "nothing"}, func(*Tree) error { return nil })
		if err != nil || res.Changed || res.Took.Fetch <= 0 || res.Took.Push != 0 {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
	})

	t.Run("GIT-2 an error from the change function commits nothing", func(t *testing.T) {
		r := newRemote(t, map[string]string{"a.txt": "one\n"})
		repos := &Repos{WorkDir: t.TempDir(), Bot: bot}
		_, err := repos.Change(ctx, ref(r), Credentials{}, Commit{Subject: "x"}, func(tree *Tree) error {
			_ = tree.WriteFile("a.txt", []byte("half-done\n"))
			return fmt.Errorf("boom")
		})
		if err == nil || r.File("a.txt") != "one\n" || r.Commits() != 1 {
			t.Fatalf("err = %v, a = %q", err, r.File("a.txt"))
		}
		// And the failed attempt left nothing behind in the clone.
		_ = repos.Inspect(ctx, ref(r), Credentials{}, "", func(_ string, tree *Tree) error {
			if data, _ := tree.ReadFile("a.txt"); string(data) != "one\n" {
				t.Fatalf("clone has %q", data)
			}
			return nil
		})
	})

	t.Run("GIT-6 changes to one clone are serialised", func(t *testing.T) {
		files := map[string]string{}
		for i := 0; i < 6; i++ {
			files[fmt.Sprintf("f%d.txt", i)] = "0\n"
		}
		r := newRemote(t, files)
		repos := &Repos{WorkDir: t.TempDir(), Bot: bot}
		var wg sync.WaitGroup
		errs := make([]error, 6)
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				name := fmt.Sprintf("f%d.txt", i)
				_, errs[i] = repos.Change(ctx, ref(r), Credentials{}, Commit{Subject: name}, func(tree *Tree) error {
					return tree.WriteFile(name, []byte("1\n"))
				})
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("change %d: %v", i, err)
			}
		}
		if r.Commits() != 7 {
			t.Fatalf("commits = %d, want 7", r.Commits())
		}
		for name := range files {
			if r.File(name) != "1\n" {
				t.Fatalf("%s = %q", name, r.File(name))
			}
		}
	})

	t.Run("GIT-1 a clone already at the wanted revision needs no network", func(t *testing.T) {
		r := newRemote(t, map[string]string{"a.txt": "one\n"})
		repos := &Repos{WorkDir: t.TempDir(), Bot: bot}
		var head string
		if err := repos.Inspect(ctx, ref(r), Credentials{}, "", func(h string, _ *Tree) error { head = h; return nil }); err != nil {
			t.Fatal(err)
		}
		if head != r.Head().Hash.String() {
			t.Fatalf("head = %s", head)
		}
		hidden := r.Dir + ".offline"
		if err := os.Rename(r.Dir, hidden); err != nil {
			t.Fatal(err)
		}
		if err := repos.Inspect(ctx, ref(r), Credentials{}, head, func(string, *Tree) error { return nil }); err != nil {
			t.Fatalf("offline inspect at the cached head failed: %v", err)
		}
		if err := repos.Inspect(ctx, ref(r), Credentials{}, "", func(string, *Tree) error { return nil }); err == nil {
			t.Fatal("inspect without a wanted revision should have contacted the remote")
		}
		// Back online with a new commit: the clone follows the branch.
		if err := os.Rename(hidden, r.Dir); err != nil {
			t.Fatal(err)
		}
		r.Push("more", map[string]string{"a.txt": "two\n"})
		_ = repos.Inspect(ctx, ref(r), Credentials{}, r.Head().Hash.String(), func(h string, tree *Tree) error {
			data, _ := tree.ReadFile("a.txt")
			if h != r.Head().Hash.String() || string(data) != "two\n" {
				t.Fatalf("clone did not follow the branch: head %s, a = %q", h, data)
			}
			return nil
		})
	})

	t.Run("GIT-19 a branch rule that refuses the push is told apart, once", func(t *testing.T) {
		r := newRemote(t, map[string]string{"a.txt": "one\n"})
		// The host's rule: nothing reaches this branch but through a review.
		r.Protect("GH013: Repository rule violations found for refs/heads/main.", "- Changes must be made through a pull request.")
		repos := &Repos{WorkDir: t.TempDir(), Bot: bot}
		before, calls := r.SHA(), 0
		_, err := repos.Change(ctx, ref(r), Credentials{}, Commit{Subject: "edit a"}, func(tree *Tree) error {
			calls++
			return tree.WriteFile("a.txt", []byte("two\n"))
		})
		var refused *RefusedError
		if !errors.As(err, &refused) {
			t.Fatalf("err = %v", err)
		}
		if calls != 1 || r.SHA() != before {
			t.Fatalf("calls = %d, head moved: %v", calls, r.SHA() != before)
		}
		for _, want := range []string{"declined", "branch main", "remove that rule", "requires pull requests"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("message lacks %q: %v", want, err)
			}
		}
		t.Logf("reason: %s", refused.Reason)

		// With the rule gone the same change goes in.
		r.Unprotect()
		res, err := repos.Change(ctx, ref(r), Credentials{}, Commit{Subject: "edit a"}, func(tree *Tree) error {
			return tree.WriteFile("a.txt", []byte("two\n"))
		})
		if err != nil || !res.Changed || r.File("a.txt") != "two\n" {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
	})

	t.Run("GIT-19 control characters are taken out of the host's words", func(t *testing.T) {
		main := RepoRef{URL: "https://example.com/acme/fleet", Branch: "main"}
		// What GitHub answers for a ruleset, as go-git hands it over: a NUL
		// in front of "error:".
		said := "\x00error: GH013: Repository rule violations found for refs/heads/main.\n" +
			"Review all repository rules at https://example.com/acme/fleet/rules?ref=refs%2Fheads%2Fmain\n" +
			"\n" +
			"- Changes must be made through a pull request.\n" +
			"\x00\n"
		got := refusal(main, errors.New("command error on refs/heads/main: push declined due to repository rule violations"), said)
		if got == nil {
			t.Fatal("not read as a refusal")
		}
		want := "push declined due to repository rule violations (" +
			"error: GH013: Repository rule violations found for refs/heads/main.; " +
			"Review all repository rules at https://example.com/acme/fleet/rules?ref=refs%2Fheads%2Fmain; " +
			"- Changes must be made through a pull request.)"
		if got.Reason != want {
			t.Errorf("reason = %q\n   want   %q", got.Reason, want)
		}
		for _, text := range []string{got.Reason, got.Error()} {
			if i := strings.IndexFunc(text, unicode.IsControl); i >= 0 {
				t.Errorf("control character %q left in %q", text[i], text)
			}
		}
		// Only control characters go: a tab parts words, so it becomes a space.
		for in, want := range map[string]string{
			"plain words: kept, as they are.": "plain words: kept, as they are.",
			"a\x00b\x1b[31mc\x7f\r":           "ab[31mc",
			"one\ttwo":                        "one two",
			"naïve — ünïcode":                 "naïve — ünïcode",
		} {
			if got := printable(in); got != want {
				t.Errorf("printable(%q) = %q, want %q", in, got, want)
			}
		}
	})

	t.Run("GIT-19 a branch that moved is not a refusal", func(t *testing.T) {
		main := RepoRef{URL: "https://example.com/acme/fleet", Branch: "main"}
		for _, msg := range []string{
			"command error on refs/heads/main: non-fast-forward",
			"command error on refs/heads/main: failed to update ref",
			"command error on refs/heads/other: protected branch hook declined",
			"authentication required",
		} {
			if got := refusal(main, errors.New(msg), ""); got != nil {
				t.Errorf("%q read as a refusal: %v", msg, got)
			}
		}
		for _, msg := range []string{
			"command error on refs/heads/main: protected branch hook declined",
			"command error on refs/heads/main: push declined due to repository rule violations",
			"command error on refs/heads/main: pre-receive hook declined",
		} {
			if got := refusal(main, errors.New(msg), "remote: error: GH006\n"); got == nil || !strings.Contains(got.Reason, "GH006") {
				t.Errorf("%q not read as a refusal: %v", msg, got)
			}
		}
	})

	t.Run("GIT-1 a missing branch is an error", func(t *testing.T) {
		r := newRemote(t, map[string]string{"a.txt": "one\n"})
		repos := &Repos{WorkDir: t.TempDir(), Bot: bot}
		missing := ref(r)
		missing.Branch = "nope"
		err := repos.Inspect(ctx, missing, Credentials{}, "", func(string, *Tree) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "nope") {
			t.Fatalf("err = %v", err)
		}
	})
}

// Spec: GIT-8.
func TestTreeConfinement(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRemote(t, map[string]string{
		"a.txt":         "one\n",
		"leak.yaml":     "symlink:" + outside,
		"linkdir/x.txt": "x\n",
	})
	repos := &Repos{WorkDir: t.TempDir(), Bot: bot}
	err := repos.Inspect(context.Background(), ref(r), Credentials{}, "", func(_ string, tree *Tree) error {
		for _, name := range []string{"../a.txt", "/etc/passwd", ".git/config", ".git", "a/../../x", "leak.yaml"} {
			if data, err := tree.ReadFile(name); err == nil {
				t.Errorf("ReadFile(%q) succeeded: %q", name, data)
			}
			if err := tree.WriteFile(name, []byte("x")); err == nil {
				t.Errorf("WriteFile(%q) succeeded", name)
			}
		}
		if _, err := tree.FS().Open("leak.yaml"); err == nil {
			t.Error("FS().Open followed a symlink out of the clone")
		}
		if data, err := tree.ReadFile("a.txt"); err != nil || string(data) != "one\n" {
			t.Errorf("ReadFile(a.txt) = %q, %v", data, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(outside); string(data) != "secret\n" {
		t.Fatalf("file outside the clone was modified: %q", data)
	}
}

// Spec: GIT-7, DSC-6.
func TestAuthFor(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	identity := pem.EncodeToMemory(block)
	signer, _ := ssh.NewSignerFromKey(priv)
	hostLine := "github.com " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + "\n"

	t.Run("https basic and bearer", func(t *testing.T) {
		a, err := authFor("https://github.com/o/r", Credentials{Username: "u", Password: "p"})
		if b, ok := a.(*githttp.BasicAuth); err != nil || !ok || b.Username != "u" || b.Password != "p" {
			t.Fatalf("auth = %#v, err = %v", a, err)
		}
		a, _ = authFor("https://github.com/o/r", Credentials{Password: "token"})
		if b, ok := a.(*githttp.BasicAuth); !ok || b.Username != "git" {
			t.Fatalf("token-only auth = %#v", a)
		}
		a, _ = authFor("https://github.com/o/r", Credentials{BearerToken: "t"})
		if b, ok := a.(*githttp.TokenAuth); !ok || b.Token != "t" {
			t.Fatalf("bearer auth = %#v", a)
		}
		if a, err := authFor("https://github.com/o/r", Credentials{}); a != nil || err != nil {
			t.Fatalf("anonymous: %v, %v", a, err)
		}
	})
	t.Run("ssh needs identity and known_hosts", func(t *testing.T) {
		if _, err := authFor("ssh://git@github.com/o/r", Credentials{}); err == nil {
			t.Error("no identity accepted")
		}
		if _, err := authFor("ssh://git@github.com/o/r", Credentials{Identity: identity}); err == nil || !strings.Contains(err.Error(), "known_hosts") {
			t.Errorf("missing known_hosts: err = %v", err)
		}
		a, err := authFor("ssh://git@github.com/o/r", Credentials{Identity: identity, KnownHosts: []byte(hostLine)})
		if err != nil || a == nil {
			t.Fatalf("ssh auth: %v", err)
		}
	})
	t.Run("unsupported scheme", func(t *testing.T) {
		if _, err := authFor("git://example.com/r", Credentials{}); err == nil {
			t.Error("git:// accepted")
		}
	})
	t.Run("known_hosts verification", func(t *testing.T) {
		cb, err := knownHostsCallback([]byte("# comment\n" + hostLine + "[git.example.com]:2222 " + strings.SplitN(hostLine, " ", 2)[1]))
		if err != nil {
			t.Fatal(err)
		}
		addr := &net.TCPAddr{}
		if err := cb("github.com:22", addr, signer.PublicKey()); err != nil {
			t.Errorf("known host rejected: %v", err)
		}
		if err := cb("git.example.com:2222", addr, signer.PublicKey()); err != nil {
			t.Errorf("known host on a port rejected: %v", err)
		}
		if err := cb("evil.example.com:22", addr, signer.PublicKey()); err == nil {
			t.Error("unknown host accepted")
		}
		_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
		other, _ := ssh.NewSignerFromKey(otherPriv)
		if err := cb("github.com:22", addr, other.PublicKey()); err == nil {
			t.Error("wrong key accepted")
		}
		if _, err := knownHostsCallback([]byte("not a known_hosts line\n")); err == nil {
			t.Error("garbage accepted")
		}
	})
	t.Run("credentials in a URL never reach an error message", func(t *testing.T) {
		if got := Redact("https://user:hunter2@example.com/o/r.git"); strings.Contains(got, "hunter2") || !strings.Contains(got, "example.com/o/r.git") {
			t.Errorf("Redact = %q", got)
		}
		if got := Redact("ssh://git@github.com/o/r"); strings.Contains(got, "git@") {
			t.Errorf("Redact = %q", got)
		}
		repos := &Repos{WorkDir: t.TempDir(), Bot: bot}
		err := repos.Inspect(context.Background(), RepoRef{URL: "https://user:hunter2@127.0.0.1:1/r.git", Branch: "main"},
			Credentials{}, "", func(string, *Tree) error { return nil })
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("secret keys", func(t *testing.T) {
		c := CredentialsFromSecret(map[string][]byte{
			"username": []byte("u"), "password": []byte("p"), "bearerToken": []byte("b"),
			"ca.crt": []byte("ca"), "identity": []byte("id"), "known_hosts": []byte("kh"),
		})
		if c.Username != "u" || c.Password != "p" || c.BearerToken != "b" || string(c.CAFile) != "ca" ||
			string(c.Identity) != "id" || string(c.KnownHosts) != "kh" {
			t.Fatalf("credentials = %+v", c)
		}
	})
}
