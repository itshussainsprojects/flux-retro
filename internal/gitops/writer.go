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
	// Release is set when a chart renders the workload: Git declares the
	// HelmRelease, not the pod workload (LOC-12). Markers still name policies
	// in the workload's namespace.
	Release *Release
	// Kind is the kind of document Git declares the workload with when it is
	// not a Deployment: a StatefulSet, DaemonSet or CronJob (DSC-19), or a
	// chart's OCIRepository or a FluxInstance, which have one version line
	// each (LOC-17, LOC-18).
	Kind string
}

// Release is the HelmRelease that renders a workload.
type Release struct {
	Namespace string
	Name      string
	// Images is what each container of the workload is running. A tag in
	// chart values is found by it (LOC-13).
	Images map[string]string
}

// workload is what the locator is asked to find for the target.
func (t Target) workload() locate.Workload {
	if t.Release == nil {
		return locate.Workload{Kind: t.Kind, Namespace: t.Namespace, Name: t.Name}
	}
	return locate.Workload{
		Kind: locate.KindHelmRelease, Namespace: t.Release.Namespace, Name: t.Release.Name, Images: t.Release.Images,
	}
}

// Label names the target among the workloads of one change, in a Problem.
// A Deployment is "<namespace>/<name>", as are a chart and a FluxInstance; a
// StatefulSet, DaemonSet or CronJob has its kind in the middle
// ("default/StatefulSet/web"), so that it is told from a Deployment of the
// same name in the same commit (GIT-14).
func (t Target) Label() string {
	switch t.Kind {
	case locate.KindStatefulSet, locate.KindDaemonSet, locate.KindCronJob:
		return t.Namespace + "/" + t.Kind + "/" + t.Name
	}
	return t.Namespace + "/" + t.Name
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
	// Unpin names containers of a pod workload a HelmRelease renders whose tag
	// is to be taken out of the values, so that the chart decides it
	// (GIT-18).
	Unpin []string
	// LiveImages, when set, makes adding a marker conditional on Git
	// producing exactly the live image for that container (CTL-4).
	LiveImages map[string]string
}

// Problem is a reason an Edit could not be carried out.
type Problem struct {
	Workload  string `json:"workload,omitempty"`  // Target.Label, set when several workloads are edited together
	Container string `json:"container,omitempty"` // "" when it concerns the whole workload
	Reason    string `json:"reason"`
	Message   string `json:"message"`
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
	// Files is what Check found would change (GIT-13). Apply leaves it empty.
	Files []FileDiff
	// Took is how long Apply's parts took (GIT-20). Check leaves it zero.
	Took Took
}

// Step is one workload's part of a change that spans several workloads.
type Step struct {
	Target Target
	Edit   Edit
}

// Writer performs workload operations against Git.
type Writer struct {
	Repos       *Repos
	Annotations annotations.Config
}

// Check reports what Apply would do, without committing. See Repos.Inspect
// for the meaning of wantSHA.
func (w *Writer) Check(ctx context.Context, t Target, e Edit, wantSHA string) (Outcome, error) {
	return w.CheckAll(ctx, []Step{{Target: t, Edit: e}}, wantSHA)
}

// CheckAll is Check for several workloads of one repository and branch.
func (w *Writer) CheckAll(ctx context.Context, steps []Step, wantSHA string) (Outcome, error) {
	var out Outcome
	if len(steps) == 0 {
		return out, errors.New("nothing to check")
	}
	first := steps[0].Target
	err := w.Repos.Inspect(ctx, first.Repo, first.Creds, wantSHA, func(head string, tree *Tree) error {
		out.Head = head
		out.Problems = w.planAll(tree, steps)
		if len(out.Problems) > 0 {
			return nil
		}
		out.Changed = tree.Dirty()
		files, err := tree.diff()
		out.Files = files
		return err
	})
	return out, err
}

// planAll plans every step against the same tree, so that edits to a shared
// file build on each other. With a single step, problems are not labelled.
func (w *Writer) planAll(tree *Tree, steps []Step) []Problem {
	var problems []Problem
	for _, st := range steps {
		if st.Target.Repo != steps[0].Target.Repo {
			return []Problem{{Reason: yamledit.ReasonInternal, Message: "workloads of different repositories cannot share a commit"}}
		}
		for _, p := range w.plan(tree, st.Target, st.Edit) {
			if len(steps) > 1 {
				p.Workload = st.Target.Label()
			}
			problems = append(problems, p)
		}
	}
	return problems
}

// errProblems aborts a Change without committing.
var errProblems = errors.New("edit refused")

// Apply carries out an Edit as one commit.
func (w *Writer) Apply(ctx context.Context, t Target, e Edit, commit Commit) (Outcome, error) {
	return w.ApplyAll(ctx, []Step{{Target: t, Edit: e}}, commit)
}

// ApplyAll carries out the edits of several workloads of one repository and
// branch as a single commit, or none of them (GIT-14).
func (w *Writer) ApplyAll(ctx context.Context, steps []Step, commit Commit) (Outcome, error) {
	var out Outcome
	if len(steps) == 0 {
		return out, errors.New("nothing to apply")
	}
	first := steps[0].Target
	res, err := w.Repos.Change(ctx, first.Repo, first.Creds, commit, func(tree *Tree) error {
		out.Problems = w.planAll(tree, steps)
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
	out.Head, out.Changed, out.Took = res.Head, res.Changed, res.Took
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
	wl := t.workload()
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
	for _, c := range e.Unpin {
		want(c)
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

	// GIT-18: the tag's line goes, and with it whatever marker it carries.
	for _, c := range e.Unpin {
		site, ok := res.Sites[c]
		if !ok {
			le := res.Errors[c]
			if le != nil && le.Reason != locate.ReasonValuesImageNotFound && le.Reason != locate.ReasonValuesTagUnset {
				problems = append(problems, Problem{Container: c, Reason: le.Reason, Message: le.Message})
			}
			continue // the values set no tag: the chart decides it already
		}
		if t.Release == nil || !site.TagOnly || len(site.Path) == 0 {
			problems = append(problems, Problem{
				Container: c, Reason: locate.ReasonValuesTagNotSeparate,
				Message: fmt.Sprintf("%s holds the tag of %s as part of one string, so there is no line of its own to take out; remove it by hand", site.File, site.Image),
			})
			continue
		}
		if site.Over != "" {
			// DSC-18: the line stands over another one, which would then decide.
			problems = append(problems, Problem{
				Container: c, Reason: locate.ReasonUnsupportedPatch,
				Message: fmt.Sprintf("%s sets the tag of %s over the one in %s; taking its line out would leave that one in force, not the chart's. Take both out by hand",
					site.File, site.Image, site.Over),
			})
			continue
		}
		mapping := site.Path[:len(site.Path)-1]
		edit(c, site.File, func(b []byte) ([]byte, error) {
			return yamledit.RemoveMapEntry(b, site.Doc, mapping, "tag")
		})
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
