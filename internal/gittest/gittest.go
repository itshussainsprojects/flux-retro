// Package gittest provides a throwaway Git remote for tests: a bare
// repository on disk, reached over file://.
package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// Branch is the branch every Remote uses.
const Branch = "main"

// Remote is a bare repository.
type Remote struct {
	t   testing.TB
	Dir string
}

// New creates a remote whose main branch holds files. A value starting with
// "symlink:" creates a symbolic link to the rest of the value.
func New(t testing.TB, files map[string]string) *Remote {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required for file:// transport")
	}
	r := &Remote{t: t, Dir: filepath.Join(t.TempDir(), "remote.git")}
	if _, err := git.PlainInit(r.Dir, true); err != nil {
		t.Fatal(err)
	}
	r.Push("seed", files)
	return r
}

// URL is the remote's file:// URL.
func (r *Remote) URL() string { return "file://" + r.Dir }

// Protect puts a rule on the remote the way a Git host does: every push is
// declined, with the lines given as the host's explanation. Unprotect lifts
// it.
func (r *Remote) Protect(lines ...string) { r.ProtectFrom("", lines...) }

// ProtectFrom is Protect for the commits of one committer, by e-mail
// address; everyone else's go in. An empty address is everyone's.
func (r *Remote) ProtectFrom(committer string, lines ...string) {
	r.t.Helper()
	hook := "#!/bin/sh\n"
	if committer != "" {
		hook += "[ \"$(git log -1 --format=%ce \"$3\")\" = '" + strings.ReplaceAll(committer, "'", "") + "' ] || exit 0\n"
	}
	for _, l := range lines {
		hook += "echo '" + strings.ReplaceAll(l, "'", "") + "' >&2\n"
	}
	hook += "exit 1\n"
	dir := filepath.Join(r.Dir, "hooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "update"), []byte(hook), 0o755); err != nil {
		r.t.Fatal(err)
	}
}

// Unprotect removes the rule of Protect.
func (r *Remote) Unprotect() {
	r.t.Helper()
	if err := os.Remove(filepath.Join(r.Dir, "hooks", "update")); err != nil {
		r.t.Fatal(err)
	}
}

// Push commits files on top of main from a throwaway clone and returns the
// new head.
func (r *Remote) Push(message string, files map[string]string) string {
	r.t.Helper()
	dir := r.t.TempDir()
	repo, err := git.PlainClone(dir, false, &git.CloneOptions{URL: r.Dir, ReferenceName: plumbing.NewBranchReferenceName(Branch)})
	if err != nil { // empty remote
		if repo, err = git.PlainInit(dir, false); err != nil {
			r.t.Fatal(err)
		}
		if _, err := repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{r.Dir}}); err != nil {
			r.t.Fatal(err)
		}
	}
	wt, _ := repo.Worktree()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(content, "symlink:"); ok {
			if err := os.Symlink(target, p); err != nil {
				r.t.Fatal(err)
			}
		} else if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			r.t.Fatal(err)
		}
		if _, err := wt.Add(name); err != nil {
			r.t.Fatal(err)
		}
	}
	sig := &object.Signature{Name: "dev", Email: "dev@example.com", When: time.Now()}
	hash, err := wt.Commit(message, &git.CommitOptions{Author: sig})
	if err != nil {
		r.t.Fatal(err)
	}
	head, _ := repo.Head()
	spec := config.RefSpec(head.Name() + ":" + plumbing.NewBranchReferenceName(Branch))
	if err := repo.Push(&git.PushOptions{RefSpecs: []config.RefSpec{spec}}); err != nil {
		r.t.Fatal(err)
	}
	return hash.String()
}

// Head returns the commit main points at.
func (r *Remote) Head() *object.Commit {
	r.t.Helper()
	repo, err := git.PlainOpen(r.Dir)
	if err != nil {
		r.t.Fatal(err)
	}
	ref, err := repo.Reference(plumbing.NewBranchReferenceName(Branch), true)
	if err != nil {
		r.t.Fatal(err)
	}
	c, err := repo.CommitObject(ref.Hash())
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

// SHA returns the head commit's hash.
func (r *Remote) SHA() string { return r.Head().Hash.String() }

// File returns a file's content at head.
func (r *Remote) File(name string) string {
	r.t.Helper()
	f, err := r.Head().File(name)
	if err != nil {
		r.t.Fatal(err)
	}
	s, _ := f.Contents()
	return s
}

// Commits counts the commits on main.
func (r *Remote) Commits() int {
	n := 1
	for c := r.Head(); c.NumParents() > 0; n++ {
		c, _ = c.Parent(0)
	}
	return n
}
