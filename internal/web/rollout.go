package web

import (
	"context"

	"github.com/Masterminds/semver/v3"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/imageref"
)

// How a planned change sets a version running (WEB-16).
const (
	// ByCommit: the commit itself writes the tag.
	ByCommit = "commit"
	// ByAutomation: the commit leaves a marker, and Flux writes the tag its
	// policy selects, with no further confirmation.
	ByAutomation = "automation"
	// ByChart: the commit takes the tag out of a HelmRelease's values, and
	// the chart's own then applies. Which one that is, the chart decides:
	// flux-retro does not read charts (WEB-22).
	ByChart = "chart"
)

// Rollout is what one container will run as a result of a planned change
// (WEB-16). The commit's own lines do not say it for an automated workload:
// the marker they add is what lets Flux write the version.
type Rollout struct {
	Workload  string `json:"workload"`
	Container string `json:"container"`
	Image     string `json:"image"`
	// From is the tag running now.
	From string `json:"from,omitempty"`
	// To is the tag that will run. It is empty when no policy has reported
	// it yet: flux-retro asks no registry.
	To string `json:"to,omitempty"`
	By string `json:"by"`
	// Policy is the policy expression Flux will select with (ByAutomation).
	Policy string `json:"policy,omitempty"`
	// Older says To is an earlier version than From.
	Older bool `json:"older,omitempty"`
	// NextRun says the workload is a CronJob: nothing of it runs now, and
	// its next run is the first to use the version (WEB-28).
	NextRun bool `json:"nextRun,omitempty"`
}

// rollout works out what a change will set running: the tags it writes, and
// for every container it leaves marked, the version Flux will then write.
func (s *Server) rollout(ctx context.Context, ch change) []Rollout {
	out := []Rollout{}
	for _, it := range ch.items {
		sub := it.sub
		name := sub.w.Label()
		entry := func(container, by string) Rollout {
			ref := imageref.Parse(sub.images[container])
			return Rollout{Workload: name, Container: container, Image: ref.Name, From: ref.Tag, By: by,
				NextRun: sub.w.Kind == flux.KindCronJob}
		}
		if t := it.edit.Tag; t != nil {
			r := entry(t.Container, ByCommit)
			r.To = t.Tag
			r.Older = older(r.To, r.From)
			out = append(out, r)
		}

		for _, c := range it.edit.Unpin {
			out = append(out, entry(c, ByChart))
		}

		var intent *annotations.Intent
		for _, m := range it.edit.Markers {
			if !m.Present {
				continue
			}
			if intent == nil {
				var ann annotations.Change
				if it.edit.Annotations != nil {
					ann = *it.edit.Annotations
				}
				in, _, err := s.after(sub, ann)
				if err != nil {
					break // the request was validated before it was planned
				}
				intent = &in
			}
			r := entry(m.Container, ByAutomation)
			// A line that shares its place in the values is written by its
			// holder's policy (FLX-21).
			line := m.Container
			if holder, ok := sub.shares[line]; ok {
				line = holder.Container
			}
			r.Policy, _ = intent.PolicyExpr(line)
			if p, err := intent.PolicyFor(line); err == nil {
				r.To = s.selects(ctx, sub, m.Container, p)
			}
			r.Older = older(r.To, r.From)
			out = append(out, r)
		}
	}
	return out
}

// selects returns the version an existing ImagePolicy of the container
// already selects with policy p, or "". The container's own policy answers
// when p is what it has now; the one that looks past it (FLX-17) answers for
// the same filter with every version allowed. A policy Flux has not
// evaluated since it last changed says nothing.
func (s *Server) selects(ctx context.Context, sub *subject, container string, p annotations.Policy) string {
	builder := flux.Builder{Annotations: s.Annotations}
	names := []string{sub.w.PolicyName(container), sub.w.NewestPolicyName(container)}
	if holder, ok := sub.shares[container]; ok {
		names = []string{holder.PolicyName(), holder.NewestPolicyName()}
	}
	for _, name := range names {
		var have imagev1.ImagePolicy
		if err := s.Reader.Get(ctx, types.NamespacedName{Namespace: sub.w.Namespace(), Name: name}, &have); err != nil {
			continue
		}
		// A capped policy is compared as capped: the cap is how far Flux's
		// automation will go, whatever the range allows (FLX-19).
		as := *sub.w
		as.Cap = have.Annotations[builder.CapKey()]
		want := builder.Policy(&as, container, have.Spec.ImageRepositoryRef.Name, p)
		if !equality.Semantic.DeepEqual(have.Spec.Policy, want.Spec.Policy) ||
			!equality.Semantic.DeepEqual(have.Spec.FilterTags, want.Spec.FilterTags) {
			continue
		}
		if have.Status.LatestRef == nil || have.Status.ObservedGeneration != have.Generation {
			continue
		}
		return have.Status.LatestRef.Tag
	}
	return ""
}

// older reports whether version to is earlier than version from. Tags that
// are not both versions are not compared.
func older(to, from string) bool {
	if to == "" || from == "" || to == from {
		return false
	}
	a, errA := semver.NewVersion(to)
	b, errB := semver.NewVersion(from)
	return errA == nil && errB == nil && a.LessThan(b)
}
