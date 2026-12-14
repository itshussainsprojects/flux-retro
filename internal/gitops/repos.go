// Package gitops clones, edits, commits and pushes
// (docs/spec/03-git-writeback.md, GIT-*).
package gitops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/storage/memory"
)

const pushAttempts = 3

// RepoRef identifies a branch of a repository.
type RepoRef struct {
	URL    string
	Branch string
}

// Identity is a Git author or committer.
type Identity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// Commit describes the commit to make for a change.
type Commit struct {
	Subject string // without the "flux-retro: " prefix
	Body    []string
	Author  *Identity // nil means the bot
	// Parent, when set, is the only head this commit may be made on top of.
	// If the branch is anywhere else, Change returns ErrBranchMoved.
	Parent string
}

// ErrBranchMoved is returned by Change when Commit.Parent is not the branch
// head.
var ErrBranchMoved = errors.New("branch is not at the expected revision")

// Message renders the commit message (GIT-5).
func (c Commit) Message() string {
	var b strings.Builder
	b.WriteString("flux-retro: " + c.Subject + "\n")
	lines := append([]string{}, c.Body...)
	if c.Author != nil {
		lines = append(lines, fmt.Sprintf("Requested-by: %s <%s>", c.Author.Name, c.Author.Email))
	}
	if len(lines) > 0 {
		b.WriteString("\n" + strings.Join(lines, "\n") + "\n")
	}
	return b.String()
}

// Repos manages one local clone per (URL, branch) (GIT-1).
type Repos struct {
	// WorkDir holds the clones.
	WorkDir string
	// Bot is the committer of every commit and the author of controller commits.
	Bot Identity

	mu     sync.Mutex
	clones map[RepoRef]*clone
	// refused is the last refused push of each branch (GIT-21).
	refused map[RepoRef]Refusal
}

type clone struct {
	mu   sync.Mutex // serialises all work on this clone (GIT-6)
	dir  string
	repo *git.Repository
	head string
}

func (r *Repos) clone(ref RepoRef) *clone {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clones == nil {
		r.clones = map[RepoRef]*clone{}
	}
	c, ok := r.clones[ref]
	if !ok {
		sum := sha256.Sum256([]byte(ref.URL + "\n" + ref.Branch))
		c = &clone{dir: filepath.Join(r.WorkDir, hex.EncodeToString(sum[:8]))}
		r.clones[ref] = c
	}
	return c
}

// Inspect runs fn against the tree at the branch head without committing
// anything; writes made to the tree are discarded. If wantSHA is non-empty
// and the local clone is already at it, the remote is not contacted, which
// keeps steady-state reconciles off the network.
func (r *Repos) Inspect(ctx context.Context, ref RepoRef, creds Credentials, wantSHA string, fn func(head string, t *Tree) error) error {
	c := r.clone(ref)
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.repo == nil || wantSHA == "" || c.head != wantSHA {
		if err := c.refresh(ctx, ref, creds); err != nil {
			return err
		}
	}
	tree, err := openTree(c.dir)
	if err != nil {
		return err
	}
	defer tree.close()
	return fn(c.head, tree)
}

// ChangeResult is the outcome of Change.
type ChangeResult struct {
	Head    string
	Changed bool
	Took    Took
}

// Took is how long the parts of a change took, every attempt counted
// (GIT-20).
type Took struct {
	// Fetch is bringing the clone to the head of the branch.
	Fetch time.Duration
	// Edit is working out the change and writing its files.
	Edit time.Duration
	// Push is committing and pushing.
	Push time.Duration
}

// Change applies fn to the branch head, then commits and pushes what it
// wrote. fn may run more than once if the branch moves underneath it, so it
// must be idempotent (GIT-2, GIT-3). If fn returns an error, or writes
// nothing, no commit is made.
func (r *Repos) Change(ctx context.Context, ref RepoRef, creds Credentials, commit Commit, fn func(t *Tree) error) (ChangeResult, error) {
	c := r.clone(ref)
	c.mu.Lock()
	defer c.mu.Unlock()

	auth, err := authFor(ref.URL, creds)
	if err != nil {
		return ChangeResult{}, err
	}

	var lastErr error
	var took Took
	for attempt := 1; attempt <= pushAttempts; attempt++ {
		at := time.Now()
		err := c.refresh(ctx, ref, creds)
		took.Fetch += time.Since(at)
		if err != nil {
			return ChangeResult{}, err
		}
		if commit.Parent != "" && c.head != commit.Parent {
			return ChangeResult{Head: c.head}, ErrBranchMoved
		}
		at = time.Now()
		tree, err := openTree(c.dir)
		if err != nil {
			return ChangeResult{}, err
		}
		err = fn(tree)
		if err == nil {
			err = tree.flush()
		}
		written := tree.written()
		tree.close()
		took.Edit += time.Since(at)
		if err != nil {
			c.drop()
			return ChangeResult{}, err
		}
		if len(written) == 0 {
			return ChangeResult{Head: c.head, Took: took}, nil
		}

		at = time.Now()
		head, err := c.commitAndPush(ctx, ref, auth, creds, written, commit, r.Bot)
		took.Push += time.Since(at)
		if err == nil {
			c.head = head
			r.noteRefusal(ref, nil)
			return ChangeResult{Head: head, Changed: true, Took: took}, nil
		}
		// The clone now holds a commit the remote does not have; start over.
		c.drop()
		lastErr = err
		var refused *RefusedError
		if errors.As(err, &refused) {
			// Trying again would be refused again (GIT-19).
			r.noteRefusal(ref, refused)
			return ChangeResult{}, err
		}
		if ctx.Err() != nil || errors.Is(err, transport.ErrAuthenticationRequired) || errors.Is(err, transport.ErrAuthorizationFailed) {
			break
		}
	}
	return ChangeResult{}, fmt.Errorf("push to %s (%s) failed: %w", Redact(ref.URL), ref.Branch, lastErr)
}

// RefusedError is a push the Git host turned down after accepting the
// credentials: a rule on the branch, such as one that only lets changes in
// through pull requests (GIT-19).
type RefusedError struct {
	Repo RepoRef
	// Reason is what the host said, in its own words.
	Reason string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("the Git host took the credentials and then refused the commit on branch %s of %s: %s. "+
		"A rule on that branch stands in the way, such as one that requires pull requests. "+
		"Image automation commits straight to the branch Flux deploys from, so remove that rule for this branch, or exempt the key that pushes from it",
		e.Repo.Branch, Redact(e.Repo.URL), e.Reason)
}

// refusal reads a push error as the host's refusal of the branch update, if
// that is what it is. said is what the host printed while refusing. A branch
// that moved underneath the push is not a refusal: that is tried again.
func refusal(ref RepoRef, err error, said string) *RefusedError {
	_, status, ok := strings.Cut(err.Error(), "command error on "+plumbing.NewBranchReferenceName(ref.Branch).String()+": ")
	if !ok {
		return nil
	}
	low := strings.ToLower(status)
	hit := false
	for _, hint := range []string{"declined", "protected", "rule", "denied", "not allowed"} {
		hit = hit || strings.Contains(low, hint)
	}
	if !hit {
		return nil
	}
	reason := printable(status)
	var lines []string
	for _, line := range strings.Split(said, "\n") {
		line = printable(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "error:")))
		if line != "" && len(lines) < 6 {
			lines = append(lines, line)
		}
	}
	if len(lines) > 0 {
		reason += " (" + strings.Join(lines, "; ") + ")"
	}
	return &RefusedError{Repo: ref, Reason: reason}
}

// printable takes the control characters out of what a Git host said, such
// as the NUL that GitHub puts in front of "error:" (GIT-19). A tab becomes a
// space, so that the words it parted stay apart. Nothing else is changed.
func printable(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// heard keeps the first part of what a Git host prints during a push.
type heard struct{ b bytes.Buffer }

func (h *heard) Write(p []byte) (int, error) {
	if room := 2048 - h.b.Len(); room > 0 {
		h.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (c *clone) drop() {
	c.repo, c.head = nil, ""
	_ = os.RemoveAll(c.dir)
}

// refresh makes the clone match the remote branch head, re-cloning when the
// branch has moved. A shallow re-clone is simpler and more robust than
// fetching into a shallow history.
func (c *clone) refresh(ctx context.Context, ref RepoRef, creds Credentials) error {
	auth, err := authFor(ref.URL, creds)
	if err != nil {
		return err
	}
	branch := plumbing.NewBranchReferenceName(ref.Branch)

	remote := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{ref.URL}})
	refs, err := remote.ListContext(ctx, &git.ListOptions{Auth: auth, CABundle: creds.CAFile})
	if err != nil {
		return fmt.Errorf("cannot reach %s: %w", Redact(ref.URL), err)
	}
	remoteHead := ""
	for _, rf := range refs {
		if rf.Name() == branch {
			remoteHead = rf.Hash().String()
		}
	}
	if remoteHead == "" {
		return fmt.Errorf("branch %q does not exist in %s", ref.Branch, Redact(ref.URL))
	}
	if c.repo != nil && c.head == remoteHead {
		return nil
	}

	c.drop()
	if err := os.MkdirAll(filepath.Dir(c.dir), 0o700); err != nil {
		return err
	}
	repo, err := git.PlainCloneContext(ctx, c.dir, false, &git.CloneOptions{
		URL:           ref.URL,
		Auth:          auth,
		CABundle:      creds.CAFile,
		ReferenceName: branch,
		SingleBranch:  true,
		Depth:         1,
		Tags:          git.NoTags,
	})
	if err != nil {
		c.drop()
		return fmt.Errorf("cannot clone %s: %w", Redact(ref.URL), err)
	}
	head, err := repo.Head()
	if err != nil {
		c.drop()
		return err
	}
	c.repo, c.head = repo, head.Hash().String()
	return nil
}

func (c *clone) commitAndPush(ctx context.Context, ref RepoRef, auth transport.AuthMethod, creds Credentials, files []string, commit Commit, bot Identity) (string, error) {
	wt, err := c.repo.Worktree()
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if _, err := wt.Add(f); err != nil {
			return "", fmt.Errorf("git add %s: %w", f, err)
		}
	}
	now := time.Now()
	author := bot
	if commit.Author != nil {
		author = *commit.Author
	}
	hash, err := wt.Commit(commit.Message(), &git.CommitOptions{
		Author:    &object.Signature{Name: author.Name, Email: author.Email, When: now},
		Committer: &object.Signature{Name: bot.Name, Email: bot.Email, When: now},
	})
	if err != nil {
		return "", fmt.Errorf("git commit: %w", err)
	}
	branch := plumbing.NewBranchReferenceName(ref.Branch)
	var said heard
	err = c.repo.PushContext(ctx, &git.PushOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{config.RefSpec(branch + ":" + branch)},
		Auth:       auth,
		CABundle:   creds.CAFile,
		Progress:   &said,
	})
	if err != nil {
		if refused := refusal(ref, err, said.b.String()); refused != nil {
			return "", refused
		}
		return "", err
	}
	return hash.String(), nil
}

// Tree is a view of a clone's working tree. Reads see the checked-out files;
// writes are buffered and only reach disk if the whole change succeeds, so a
// change that fails half-way leaves nothing behind (GIT-12).
type Tree struct {
	root    *os.Root
	pending map[string][]byte
	flushed []string
}

func openTree(dir string) (*Tree, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Tree{root: root, pending: map[string][]byte{}}, nil
}

func (t *Tree) close() { _ = t.root.Close() }

// FS returns the checked-out files. Access is confined to the clone: paths
// and symbolic links that lead outside it fail (GIT-8).
func (t *Tree) FS() fs.FS { return t.root.FS() }

// ReadFile returns a file's content, including buffered writes.
func (t *Tree) ReadFile(name string) ([]byte, error) {
	if data, ok := t.pending[name]; ok {
		return data, nil
	}
	if err := checkPath(name); err != nil {
		return nil, err
	}
	return t.root.ReadFile(filepath.FromSlash(name))
}

// WriteFile buffers new content for an existing file. Writing the content a
// file already has is not a change.
func (t *Tree) WriteFile(name string, data []byte) error {
	if err := checkPath(name); err != nil {
		return err
	}
	current, err := t.root.ReadFile(filepath.FromSlash(name))
	if err != nil {
		return err
	}
	if bytes.Equal(current, data) {
		delete(t.pending, name)
		return nil
	}
	t.pending[name] = data
	return nil
}

// Dirty reports whether any change is buffered.
func (t *Tree) Dirty() bool { return len(t.pending) > 0 }

func (t *Tree) flush() error {
	names := make([]string, 0, len(t.pending))
	for name := range t.pending {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		// Existing files keep their mode; WriteFile only truncates.
		if err := t.root.WriteFile(filepath.FromSlash(name), t.pending[name], 0o644); err != nil {
			return err
		}
		t.flushed = append(t.flushed, name)
	}
	t.pending = map[string][]byte{}
	return nil
}

func (t *Tree) written() []string { return t.flushed }

func checkPath(name string) error {
	if !fs.ValidPath(name) || name == "." || name == ".git" || strings.HasPrefix(name, ".git/") {
		return fmt.Errorf("refusing path %q", name)
	}
	return nil
}

// Redact removes any credentials embedded in a repository URL, for use in
// messages and logs (GIT-7).
func Redact(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "(unparseable URL)"
	}
	if u.User != nil {
		u.User = url.User("redacted")
	}
	return u.String()
}
