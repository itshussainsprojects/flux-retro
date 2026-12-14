package web

import (
	"context"
	"fmt"
	"net/http"

	"k8s.io/apimachinery/pkg/types"

	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
)

// Tracking many workloads at once (WEB-25). A cluster seen for the first
// time is a page of workloads nobody tracks, and tracking is all this does:
// it starts the scanning, and sets no marker and no tag.

type trackRequest struct {
	Workloads []struct {
		// Kind is the kind of workload; a Deployment when empty (WEB-17).
		Kind      string `json:"kind"`
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
	} `json:"workloads"`
}

const maxTrackWorkloads = 200

// track implements WEB-25: one commit per repository and branch.
func (s *Server) track(r *http.Request, u auth.User) (int, any, *apiError) {
	var req trackRequest
	if e := decode(r, &req); e != nil {
		return 0, nil, e
	}
	if len(req.Workloads) == 0 || len(req.Workloads) > maxTrackWorkloads {
		return 0, nil, fail(http.StatusBadRequest, "BadRequest", `"workloads" must list between 1 and %d workloads`, maxTrackWorkloads)
	}
	ctx := r.Context()
	var order []gitops.RepoRef
	byRepo := map[gitops.RepoRef]*change{}
	seen := map[types.NamespacedName]bool{}
	for _, wl := range req.Workloads {
		kind, e := kindOf(wl.Kind)
		if e != nil {
			return 0, nil, e
		}
		named := types.NamespacedName{Namespace: wl.Namespace, Name: wl.Name}
		key := types.NamespacedName{Namespace: wl.Namespace, Name: flux.WorkloadID(kind, wl.Name)}
		if seen[key] {
			return 0, nil, fail(http.StatusBadRequest, "BadRequest", "%s %s is listed twice", kind, named)
		}
		seen[key] = true
		sub, e := s.lookup(ctx, u, kind, named)
		if e != nil {
			return 0, nil, e
		}
		item, e := s.trackItem(sub)
		if e != nil {
			return 0, nil, e
		}
		repo := sub.src.RepoRef()
		ch, ok := byRepo[repo]
		if !ok {
			ch = &change{action: "track"}
			byRepo[repo] = ch
			order = append(order, repo)
		}
		ch.items = append(ch.items, item)
	}

	// What the Git layers cannot edit is left out, and said. The clone is
	// read here as a write reads it: to the end, whoever is still listening.
	gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gitTimeout)
	defer cancel()
	var changes []change
	var notes []string
	var problems []gitops.Problem
	for _, repo := range order {
		ch := *byRepo[repo]
		left, e := s.prune(gctx, &ch)
		if e != nil {
			return 0, nil, e
		}
		problems = append(problems, left...)
		notes = append(notes, ch.notes...)
		ch.notes = nil
		if len(ch.items) == 0 {
			continue
		}
		ch.subject = fmt.Sprintf("track %d workloads", len(ch.items))
		if len(ch.items) == 1 {
			ch.subject = "track " + ch.items[0].sub.w.Label()
		}
		changes = append(changes, ch)
	}
	if len(changes) == 0 {
		return 0, nil, refusal(problems)
	}
	// One list of what was left out, wherever it would have been committed.
	changes[0].notes = notes
	return s.run(r, u, changes...)
}

// trackItem is the edit that starts tracking a workload nobody tracks. It
// refuses what tracking many must not touch: a workload that is tracked,
// where writing "false" would end an automation; a lock; and annotations
// somebody got wrong by hand (WEB-25).
func (s *Server) trackItem(sub *subject) (changeItem, *apiError) {
	was, err := s.Annotations.Parse(sub.wanted)
	if err == nil {
		_, err = was.Select(sub.names.regular, sub.names.init)
	}
	switch {
	case err != nil:
		return changeItem{}, fail(http.StatusConflict, "InvalidAnnotations", "%s has invalid annotations: %v. Put them right in Git first.", sub.w, err)
	case was.Tracked:
		return changeItem{}, fail(http.StatusConflict, "AlreadyTracked", "%s is tracked already.", sub.w)
	case was.Locked:
		return changeItem{}, fail(http.StatusConflict, "Locked", "%s is locked. Unlock it first, or track it by itself.", sub.w)
	}
	ann := s.Annotations.Render(false, nil)
	_, selected, err := s.after(sub, ann)
	if err != nil {
		return changeItem{}, fail(http.StatusBadRequest, "InvalidAnnotations", "%v", err)
	}
	edit := gitops.Edit{Annotations: &ann, LiveImages: map[string]string{}}
	s.markers(&edit, sub, selected, false)
	return changeItem{sub: sub, edit: edit, done: func(w Workload) bool { return w.Tracked }}, nil
}

// prune takes out of a change the workloads whose manifests the Git layers
// cannot edit (GIT-12), so that one of them does not stop the others. Each
// is noted on the change with the reason, and its problems are returned. A
// problem that names no workload of the change refuses the whole request.
func (s *Server) prune(ctx context.Context, ch *change) ([]gitops.Problem, *apiError) {
	var left []gitops.Problem
	head := ""
	for len(ch.items) > 0 {
		out, err := s.Writer.CheckAll(ctx, ch.steps(), head)
		if err != nil {
			return nil, fail(http.StatusBadGateway, "GitError", "%v", err)
		}
		if len(out.Problems) == 0 {
			break
		}
		head = out.Head
		// As the writer labels a problem (GIT-14): with the kind, for a kind
		// that may share its name with a Deployment.
		name := func(it changeItem) string { return it.sub.target.Label() }
		bad := map[string][]gitops.Problem{}
		for _, p := range out.Problems {
			if p.Workload == "" && len(ch.items) == 1 {
				p.Workload = name(ch.items[0]) // one step: its problems are not labelled
			}
			bad[p.Workload] = append(bad[p.Workload], p)
		}
		var keep []changeItem
		for _, it := range ch.items {
			ps, out := bad[name(it)]
			if !out {
				keep = append(keep, it)
				continue
			}
			for _, p := range ps {
				ch.notes = append(ch.notes, fmt.Sprintf("%s is left out: %s", it.sub.w, p.Message))
			}
			left = append(left, ps...)
		}
		if len(keep) == len(ch.items) {
			return nil, refusal(out.Problems)
		}
		ch.items = keep
	}
	return left, nil
}
