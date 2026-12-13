package gitops

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/imageref"
	"github.com/kingdonb/flux-retro/internal/locate"
	"github.com/kingdonb/flux-retro/internal/yamledit"
)

// ReasonImageMismatch is reported when Git and the live workload disagree
// about a container's image (CTL-4).
const ReasonImageMismatch = "ImageMismatch"

// Target is a workload and the repository that declares it.
type Target struct {
	Repo      RepoRef
	Creds     Credentials
	Source    locate.Source
	Namespace string
	Name      string
}

// MarkerChange asks for a container's setter marker to be present or absent.
type MarkerChange struct {
	Container string
	Policy    string // ImagePolicy name
	Present   bool
}

// TagChange asks for a container's tag to be set.
type TagChange struct {
	Container string
	Tag       string
}

// Edit is one workload operation: everything in it lands in a single commit
// or not at all (GIT-12).
type Edit struct {
	Markers     []MarkerChange
	Annotations *annotations.Change
	// Untrack removes every annotation in the P/ vocabulary from the manifest.
	Untrack bool
	Tag     *TagChange
	// LiveImages, when set, makes adding a marker conditional on Git
	// producing exactly the live image for that container (CTL-4).
	LiveImages map[string]string
}

// Problem is a reason an Edit could not be carried out.
type Problem struct {
	Container string // "" when it concerns the whole workload
	Reason    string
	Message   string
}

func (p Problem) String() string {
	if p.Container != "" {
		return fmt.Sprintf("%s (container %s): %s", p.Reason, p.Container, p.Message)
	}
	return p.Reason + ": " + p.Message
}

// Outcome is the result of checking or applying an Edit.
type Outcome struct {
	Head     string
	Changed  bool // Apply: a commit was pushed. Check: a commit would be needed.
	Problems []Problem
}

// Writer performs workload operations against Git.
type Writer struct {
	Repos       *Repos
	Annotations annotations.Config
}

// Check reports what Apply would do, without committing. See Repos.Inspect
// for the meaning of wantSHA.
func (w *Writer) Check(ctx context.Context, t Target, e Edit, wantSHA string) (Outcome, error) {
	var out Outcome
	err := w.Repos.Inspect(ctx, t.Repo, t.Creds, wantSHA, func(head string, tree *Tree) error {
		out.Head = head
		out.Problems = w.plan(tree, t, e)
		out.Changed = len(out.Problems) == 0 && tree.Dirty()
		return nil
	})
	return out, err
}

// errProblems aborts a Change without committing.
var errProblems = errors.New("edit refused")

// Apply carries out an Edit as one commit.
func (w *Writer) Apply(ctx context.Context, t Target, e Edit, commit Commit) (Outcome, error) {
	var out Outcome
	res, err := w.Repos.Change(ctx, t.Repo, t.Creds, commit, func(tree *Tree) error {
		out.Problems = w.plan(tree, t, e)
		if len(out.Problems) > 0 {
			return errProblems
		}
		return nil
	})
	if errors.Is(err, errProblems) {
		return out, nil
	}
	if errors.Is(err, ErrBranchMoved) {
		return Outcome{Head: res.Head}, err
	}
	if err != nil {
		return Outcome{}, err
	}
	out.Head, out.Changed = res.Head, res.Changed
	return out, nil
}

// MarkerRef is the policy reference written in a marker (FLX-12).
func MarkerRef(namespace, policy string, tagOnly bool) string {
	ref := namespace + ":" + policy
	if tagOnly {
		ref += ":tag"
	}
	return ref
}

// plan computes every file edit for e and buffers the results in tree. It
// buffers nothing unless the whole edit is possible.
func (w *Writer) plan(tree *Tree, t Target, e Edit) []Problem {
	wl := locate.Workload{Namespace: t.Namespace, Name: t.Name}
	seen := map[string]bool{}
	want := func(c string) {
		if !seen[c] {
			seen[c] = true
			wl.Containers = append(wl.Containers, c)
		}
	}
	for _, m := range e.Markers {
		want(m.Container)
	}
	if e.Tag != nil {
		want(e.Tag.Container)
	}

	res, lerr := locate.Find(tree.FS(), t.Source, wl)
	if lerr != nil {
		return []Problem{{Reason: lerr.Reason, Message: lerr.Message}}
	}

	var problems []Problem
	files := map[string][]byte{}
	// edit applies fn to a file's (possibly already edited) content.
	edit := func(container, file string, fn func([]byte) ([]byte, error)) {
		data, ok := files[file]
		if !ok {
			b, err := tree.ReadFile(file)
			if err != nil {
				problems = append(problems, Problem{Container: container, Reason: yamledit.ReasonInternal, Message: err.Error()})
				return
			}
			data = b
		}
		out, err := fn(data)
		if err != nil {
			p := Problem{Container: container, Reason: yamledit.ReasonInternal, Message: err.Error()}
			var ye *yamledit.Error
			if errors.As(err, &ye) {
				p.Reason, p.Message = ye.Reason, fmt.Sprintf("%s: %s", file, ye.Message)
			}
			problems = append(problems, p)
			return
		}
		files[file] = out
	}

	for _, m := range e.Markers {
		site, ok := res.Sites[m.Container]
		if !ok {
			// A marker we cannot locate cannot be removed either; only
			// wanting one that cannot exist is a problem.
			if m.Present {
				le := res.Errors[m.Container]
				problems = append(problems, Problem{Container: m.Container, Reason: le.Reason, Message: le.Message})
			}
			continue
		}
		ref := MarkerRef(t.Namespace, m.Policy, site.TagOnly)
		if !m.Present {
			edit(m.Container, site.File, func(b []byte) ([]byte, error) {
				return yamledit.RemoveMarker(b, site.Doc, site.Path, ref)
			})
			continue
		}
		if cur, err := yamledit.ReadScalar(current(files, tree, site.File), site.Doc, site.Path); err == nil && cur.Marker == ref {
			continue // already marked; nothing to set, so nothing to guard
		}
		if live, ok := e.LiveImages[m.Container]; ok {
			lr := imageref.Parse(live)
			if lr.Name != site.Image || lr.Tag != site.Tag {
				problems = append(problems, Problem{
					Container: m.Container, Reason: ReasonImageMismatch,
					Message: fmt.Sprintf("the cluster runs %s but %s produces %s; something flux-retro does not model sets this image",
						live, site.File, imageref.Ref{Name: site.Image, Tag: site.Tag}),
				})
				continue
			}
		}
		edit(m.Container, site.File, func(b []byte) ([]byte, error) {
			return yamledit.SetMarker(b, site.Doc, site.Path, ref)
		})
	}

	if e.Tag != nil {
		site, ok := res.Sites[e.Tag.Container]
		switch {
		case !ok:
			le := res.Errors[e.Tag.Container]
			problems = append(problems, Problem{Container: e.Tag.Container, Reason: le.Reason, Message: le.Message})
		case !imageref.ValidTag(e.Tag.Tag):
			problems = append(problems, Problem{Container: e.Tag.Container, Reason: "InvalidTag", Message: fmt.Sprintf("%q is not a valid tag", e.Tag.Tag)})
		default:
			value := e.Tag.Tag
			if !site.TagOnly {
				value = imageref.Ref{Name: imageref.Parse(siteValue(files, tree, site)).Name, Tag: e.Tag.Tag}.String()
			}
			edit(e.Tag.Container, site.File, func(b []byte) ([]byte, error) {
				return yamledit.SetScalar(b, site.Doc, site.Path, value)
			})
		}
	}

	annPath := yamledit.Keys("metadata", "annotations")
	var ch annotations.Change
	if e.Annotations != nil {
		ch = *e.Annotations
	}
	if e.Untrack {
		ch.Remove = append(ch.Remove, w.Annotations.RenderUntrack(res.Annotations).Remove...)
	}
	for _, key := range ch.Remove {
		edit("", res.File, func(b []byte) ([]byte, error) {
			return yamledit.RemoveMapEntry(b, res.Doc, annPath, key)
		})
	}
	keys := make([]string, 0, len(ch.Set))
	for key := range ch.Set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		edit("", res.File, func(b []byte) ([]byte, error) {
			return yamledit.SetMapEntry(b, res.Doc, annPath, key, ch.Set[key])
		})
	}

	if len(problems) > 0 {
		return problems
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := tree.WriteFile(name, files[name]); err != nil {
			return []Problem{{Reason: yamledit.ReasonInternal, Message: err.Error()}}
		}
	}
	return nil
}

// siteValue reads the current text at a full-reference site, so that a tag
// change keeps the image name exactly as the file spells it.
func siteValue(files map[string][]byte, tree *Tree, site locate.Site) string {
	s, err := yamledit.ReadScalar(current(files, tree, site.File), site.Doc, site.Path)
	if err != nil {
		return site.Image
	}
	return s.Value
}

// current returns a file's content as edited so far in this plan.
func current(files map[string][]byte, tree *Tree, file string) []byte {
	if data, ok := files[file]; ok {
		return data
	}
	data, _ := tree.ReadFile(file)
	return data
}
