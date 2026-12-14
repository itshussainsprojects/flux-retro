package gitops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	"github.com/go-git/go-git/v5/storage/memory"
)

// FileDiff is the change to one file, as the lines removed and added
// (GIT-13).
type FileDiff struct {
	Path  string     `json:"path"`
	Lines []DiffLine `json:"lines"`
}

// DiffLine is one removed ("-") or added ("+") line. Line is its 1-based
// number in the old file for a removal and in the new file for an addition.
type DiffLine struct {
	Op   string `json:"op"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// maxDiffSpan bounds the work of comparing the part of two files that
// differs. flux-retro's edits touch a handful of lines; anything larger is
// reported as a plain replacement.
const maxDiffSpan = 2000

// DiffLines compares two versions of a file line by line.
func DiffLines(old, new []byte) []DiffLine {
	a, b := splitLines(old), splitLines(new)
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	ma, mb := a[start:endA], b[start:endB]

	var out []DiffLine
	if len(ma) > maxDiffSpan || len(mb) > maxDiffSpan {
		for i, l := range ma {
			out = append(out, DiffLine{Op: "-", Line: start + i + 1, Text: l})
		}
		for j, l := range mb {
			out = append(out, DiffLine{Op: "+", Line: start + j + 1, Text: l})
		}
		return out
	}

	// Longest common subsequence of the differing span.
	lcs := make([][]int, len(ma)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(mb)+1)
	}
	for i := len(ma) - 1; i >= 0; i-- {
		for j := len(mb) - 1; j >= 0; j-- {
			if ma[i] == mb[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(ma) || j < len(mb) {
		switch {
		case i < len(ma) && j < len(mb) && ma[i] == mb[j]:
			i++
			j++
		case i < len(ma) && (j == len(mb) || lcs[i+1][j] >= lcs[i][j+1]):
			out = append(out, DiffLine{Op: "-", Line: start + i + 1, Text: ma[i]})
			i++
		default:
			out = append(out, DiffLine{Op: "+", Line: start + j + 1, Text: mb[j]})
			j++
		}
	}
	return out
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

// diff describes the buffered writes relative to the checked-out files.
func (t *Tree) diff() ([]FileDiff, error) {
	names := make([]string, 0, len(t.pending))
	for name := range t.pending {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []FileDiff
	for _, name := range names {
		old, err := t.root.ReadFile(filepath.FromSlash(name))
		if err != nil {
			return nil, err
		}
		if bytes.Equal(old, t.pending[name]) {
			continue
		}
		out = append(out, FileDiff{Path: name, Lines: DiffLines(old, t.pending[name])})
	}
	return out, nil
}

// LogEntry is one commit of a branch.
type LogEntry struct {
	SHA     string
	Subject string
	Body    string
	Author  Identity
	When    time.Time
}

// Log returns up to limit commits of a branch, newest first, following first
// parents. It fetches into memory and leaves the working clone alone
// (GIT-16).
func (r *Repos) Log(ctx context.Context, ref RepoRef, creds Credentials, limit int) ([]LogEntry, error) {
	if limit <= 0 {
		return nil, nil
	}
	auth, err := authFor(ref.URL, creds)
	if err != nil {
		return nil, err
	}
	repo, err := git.CloneContext(ctx, memory.NewStorage(), nil, &git.CloneOptions{
		URL:           ref.URL,
		Auth:          auth,
		CABundle:      creds.CAFile,
		ReferenceName: plumbing.NewBranchReferenceName(ref.Branch),
		SingleBranch:  true,
		Depth:         limit,
		NoCheckout:    true,
		Tags:          git.NoTags,
	})
	if err != nil {
		return nil, fmt.Errorf("cannot read the history of %s: %w", Redact(ref.URL), err)
	}
	head, err := repo.Head()
	if err != nil {
		return nil, err
	}
	c, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, err
	}
	var out []LogEntry
	for len(out) < limit {
		subject, body, _ := strings.Cut(strings.TrimRight(c.Message, "\n"), "\n")
		out = append(out, LogEntry{
			SHA:     c.Hash.String(),
			Subject: strings.TrimSpace(subject),
			Body:    strings.TrimSpace(body),
			Author:  Identity{Name: c.Author.Name, Email: c.Author.Email},
			When:    c.Author.When,
		})
		if c.NumParents() == 0 {
			break
		}
		// A shallow history ends where the parent was not fetched.
		parent, err := c.Parent(0)
		if err != nil {
			break
		}
		c = parent
	}
	return out, nil
}

// PushCheck is the answer to "may these credentials push?" (GIT-17).
type PushCheck struct {
	OK bool
	// Denied means the server was reached and said no; otherwise a failure is
	// something else (network, configuration) and Message says what.
	Denied  bool
	Message string
}

// CanPush asks the remote whether the credentials may push, without pushing:
// it opens the receiving side of the transport, which is where a read-only
// deploy key or token is turned away.
func CanPush(ctx context.Context, rawURL string, creds Credentials) PushCheck {
	fail := func(err error) PushCheck {
		msg := printable(strings.ReplaceAll(err.Error(), rawURL, Redact(rawURL)))
		return PushCheck{Denied: pushDenied(err), Message: msg}
	}
	auth, err := authFor(rawURL, creds)
	if err != nil {
		return fail(err)
	}
	ep, err := transport.NewEndpoint(rawURL)
	if err != nil {
		return fail(err)
	}
	ep.CaBundle = creds.CAFile
	cl, err := client.NewClient(ep)
	if err != nil {
		return fail(err)
	}
	sess, err := cl.NewReceivePackSession(ep, auth)
	if err != nil {
		return fail(err)
	}
	defer sess.Close()
	if _, err := sess.AdvertisedReferencesContext(ctx); err != nil && !errors.Is(err, transport.ErrEmptyRemoteRepository) {
		return fail(err)
	}
	return PushCheck{OK: true}
}

func pushDenied(err error) bool {
	if errors.Is(err, transport.ErrAuthorizationFailed) || errors.Is(err, transport.ErrAuthenticationRequired) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, hint := range []string{"read only", "read-only", "denied", "not permitted", "not allowed", "forbidden", "unauthorized"} {
		if strings.Contains(msg, hint) {
			return true
		}
	}
	return false
}
