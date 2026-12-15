package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/imageref"
	"github.com/kingdonb/flux-retro/internal/locate"
)

// A HelmRelease is upgraded one way: by its chart's version, or by an image
// tag in its values. This file is what the API knows about that choice
// (WEB-19 to WEB-21).

// ChartLine is the chart of the HelmRelease that renders a pod workload, and
// how that chart is upgraded (WEB-19).
type ChartLine struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Automated says Flux's image automation moves the chart's version.
	Automated bool `json:"automated,omitempty"`
	// Follows is the range the chart follows by itself (DSC-11).
	Follows string `json:"follows,omitempty"`
}

// leads reports whether the chart already upgrades the release, so that an
// image tag of it is not to be automated as well (WEB-20).
func (c *ChartLine) leads() bool {
	return c != nil && (c.Automated || c.Follows != "")
}

// releaseChart reads a HelmRelease and the chart it installs. The chart is
// nil when the release takes it from something that is not an OCIRepository,
// and both are nil when the release is gone.
func releaseChart(ctx context.Context, c client.Reader, cfg annotations.Config, apis APIs, release types.NamespacedName) (*helmv2.HelmRelease, *ChartLine, error) {
	if !apis.Helm || release.Name == "" {
		return nil, nil, nil
	}
	var hr helmv2.HelmRelease
	if err := c.Get(ctx, release, &hr); err != nil {
		return nil, nil, client.IgnoreNotFound(err)
	}
	key, ok := flux.ChartOf(&hr)
	if !ok || !apis.Charts {
		return &hr, nil, nil
	}
	var o sourcev1.OCIRepository
	if err := c.Get(ctx, key, &o); err != nil {
		return &hr, nil, client.IgnoreNotFound(err)
	}
	wl := flux.ForChart(&o)
	line := &ChartLine{Namespace: key.Namespace, Name: key.Name, Follows: wl.Follows}
	if intent, err := cfg.Parse(o.Annotations); err == nil {
		line.Automated = intent.Tracked && intent.Automated && wl.Pinned()
	}
	return &hr, line, nil
}

// describeRelease fills in what a pod workload's HelmRelease says about it:
// the chart that could upgrade it, and for each container whether the
// values name its image at all (WEB-19).
func (inv *Inventory) describeRelease(ctx context.Context, w *Workload, images map[string]string) error {
	hr, chart, err := releaseChart(ctx, inv.Reader, inv.Annotations, inv.APIs, w.Source.src.HelmRelease)
	if err != nil || hr == nil {
		return err
	}
	w.Chart = chart
	var values []byte
	if hr.Spec.Values != nil {
		values = hr.Spec.Values.Raw
	}
	for i := range w.Containers {
		c := &w.Containers[i]
		c.Pin = locate.ValuesPin(values, images[c.Name])
		c.ValuesHint = valuesHint(values, images[c.Name])
		c.ChartDefault = c.Pin == "" && c.ValuesHint == ""
	}
	return nil
}

// chartLed refuses to turn image tag automation on for a pod workload whose
// HelmRelease is already upgraded through its chart (WEB-20).
func (s *Server) chartLed(ctx context.Context, sub *subject) *apiError {
	if !flux.IsPodKind(sub.w.Kind) || sub.src.HelmRelease.Name == "" || wasAutomated(s.Annotations, sub.wanted) {
		return nil
	}
	_, chart, err := releaseChart(ctx, s.Reader, s.Annotations, s.apis(ctx), sub.src.HelmRelease)
	if err != nil {
		return fail(http.StatusInternalServerError, "Internal", "cannot read HelmRelease %s: %v", sub.src.HelmRelease, err)
	}
	if !chart.leads() {
		return nil
	}
	how := "is automated"
	if chart.Follows != "" {
		how = "follows the range " + chart.Follows
	}
	return fail(http.StatusConflict, "ChartAutomated",
		"HelmRelease %s is upgraded through its chart: %s/%s %s. An image tag of the same release is not automated as well; the image comes with the chart",
		sub.src.HelmRelease, chart.Namespace, chart.Name, how)
}

// leadReleases makes a chart the one way the HelmReleases installing it are
// upgraded, as part of a change to that chart. It ends their image tag
// automation (WEB-21), and with unpin it takes the image tags out of their
// values, so that the chart's own image applies, and stops tracking a
// release that has no tag left to follow (WEB-22). Where a release cannot
// join the commit, the plan says what stays as it is.
func (s *Server) leadReleases(ctx context.Context, u auth.User, sub *subject, ch *change, unpin bool) {
	apis := s.apis(ctx)
	if !apis.Helm {
		return
	}
	var releases helmv2.HelmReleaseList
	if err := s.Reader.List(ctx, &releases); err != nil {
		return
	}
	already := wasAutomated(s.Annotations, sub.wanted)
	chart := client.ObjectKeyFromObject(sub.w.Object)
	var stopped, handed []string
	for _, release := range flux.ChartUsers(releases.Items)[chart] {
		var hr *helmv2.HelmRelease
		for i := range releases.Items {
			if client.ObjectKeyFromObject(&releases.Items[i]) == release {
				hr = &releases.Items[i]
			}
		}
		if hr == nil {
			continue
		}
		automated := wasAutomated(s.Annotations, hr.Annotations)
		if !automated && !unpin {
			continue
		}
		still := func(format string, args ...any) {
			ch.notes = append(ch.notes, fmt.Sprintf("The image tag of HelmRelease %s stays automated: ", release)+
				fmt.Sprintf(format, args...)+" A release should be upgraded one way; stop the image tag automation there.")
		}
		kept := func(image, format string, args ...any) {
			ch.notes = append(ch.notes, fmt.Sprintf("The values of HelmRelease %s keep deciding the tag of %s: ", release, image)+
				fmt.Sprintf(format, args...)+" New versions of the chart will not change this image until that tag is taken out.")
		}
		// By name, and those of one name by kind (DSC-19).
		labelled, err := flux.ListPods(ctx, s.Reader, "", client.MatchingLabels{
			flux.HelmNameLabel: release.Name, flux.HelmNamespaceLabel: release.Namespace,
		})
		// What an operator made carries the labels it copied, but the
		// release did not render it (DSC-20).
		var rendered []*flux.Workload
		for _, wl := range labelled {
			if wl.Release() == release {
				rendered = append(rendered, wl)
			}
		}
		if err != nil || len(rendered) == 0 {
			if automated {
				still("flux-retro finds no workload that it renders.")
			}
			continue
		}
		var values []byte
		if hr.Spec.Values != nil {
			values = hr.Spec.Values.Raw
		}
		// Which workloads the user may change in this commit, and why not
		// the others. A workload of a kind the user may not see is never
		// named, nor its images (AUTHZ-7).
		type part struct {
			dep          *subject // nil when it cannot join the commit
			why          string   // why not, for one the user may see
			hidden       bool
			pins, pinned []string
		}
		parts := make([]part, len(rendered))
		for i, d := range rendered {
			key := client.ObjectKeyFromObject(d.Object)
			if !s.Authz.CanViewKind(ctx, u, d.Kind, key.Namespace) {
				parts[i].hidden = true
				continue
			}
			dep, e := s.lookup(ctx, u, d.Kind, key)
			switch {
			case e != nil:
				parts[i].why = e.Message + "."
			case dep.src.RepoRef() != sub.src.RepoRef():
				parts[i].why = "it is declared in another repository or branch, so it is not part of this commit."
			default:
				parts[i].dep = dep
			}
		}
		// What each workload of the release has to hand over, and whether
		// anything in the values keeps deciding a tag afterwards.
		locked := isLocked(s.Annotations, hr.Annotations)
		anyPins, keptAny, keptHidden := false, false, false
		if unpin {
			seen := map[string]bool{}
			for _, hidden := range []bool{false, true} {
				for i, d := range rendered {
					if parts[i].hidden != hidden {
						continue
					}
					for _, c := range append(append([]string{}, d.Regular...), d.Init...) {
						image := imageref.Parse(d.Images[c]).Name
						pin := locate.ValuesPin(values, d.Images[c])
						if hidden {
							// A line a workload the user sees also runs is said
							// of that one already.
							if pin != "" && !seen[d.Images[c]] {
								keptAny, keptHidden = true, true
							}
							continue
						}
						seen[d.Images[c]] = true
						switch {
						case pin == locate.PinTag && locked:
							kept(image, "the release is locked, and a lock holds its image where it is.")
							keptAny = true
						case pin == locate.PinTag && parts[i].dep == nil:
							kept(image, "%s", parts[i].why)
							keptAny = true
						case pin == locate.PinTag:
							parts[i].pins, parts[i].pinned = append(parts[i].pins, c), append(parts[i].pinned, image)
							anyPins = true
						case pin == locate.PinImage:
							kept(image, "it is written as one string with the image's name, and flux-retro removes a tag only where it has a line of its own.")
							keptAny = true
						case pin == locate.PinOther:
							kept(image, "a digest or a variable sets it, which flux-retro does not edit.")
							keptAny = true
						}
					}
				}
			}
		}
		if keptHidden {
			ch.notes = append(ch.notes, fmt.Sprintf("The values of HelmRelease %s keep deciding the tags of workloads it renders that you may not see.", release)+
				" New versions of the chart will not change those images until those tags are taken out.")
		}
		// With every tag handed over, no line is left for a policy of the
		// release to follow: it is untracked in the same commit (WEB-22).
		letGo := anyPins && !keptAny && len(s.Annotations.RenderUntrack(hr.Annotations).Remove) > 0
		// The annotations are the HelmRelease's, so one workload it renders
		// is enough to carry their change: the first that can join the
		// commit, whatever its kind. The controller takes any other marker
		// of the release away once the annotation is off.
		carrier := slices.IndexFunc(parts, func(p part) bool { return p.dep != nil })
		if carrier < 0 && automated {
			why := "no workload it renders is one you may see."
			if i := slices.IndexFunc(parts, func(p part) bool { return !p.hidden }); i >= 0 {
				why = parts[i].why
			}
			still("%s", why)
		}

		for i, p := range parts {
			dep, pins := p.dep, p.pins
			untrack := letGo && i == carrier
			stop := automated && i == carrier && !untrack
			if dep == nil || (!stop && !untrack && len(pins) == 0) {
				continue
			}
			edit := gitops.Edit{LiveImages: map[string]string{}}
			switch {
			case untrack:
				edit.Untrack = true
				s.markers(&edit, dep, append(append([]string{}, dep.names.regular...), dep.names.init...), false)
			case stop:
				ann := s.Annotations.Render(false, nil)
				if _, selected, err := s.after(dep, ann); err != nil {
					still("%v.", err)
					stop = false
				} else {
					edit.Annotations = &ann
					s.markers(&edit, dep, selected, false)
					stopped = append(stopped, release.String())
				}
			}
			if len(pins) > 0 {
				edit.Unpin = pins
				if len(handed) == 0 || handed[len(handed)-1] != release.String() {
					handed = append(handed, release.String())
				}
			}
			if !stop && !untrack && len(pins) == 0 {
				continue
			}
			ch.items = append(ch.items, changeItem{sub: dep, edit: edit, done: func(w Workload) bool {
				if (untrack && w.Tracked) || (stop && (!w.Tracked || w.Automated)) {
					return false
				}
				for _, c := range w.Containers {
					if c.Pin != "" && slices.Contains(pins, c.Name) {
						return false
					}
				}
				return true
			}})
		}
	}
	of := func(list []string, one, many string) string {
		if len(list) == 1 {
			return one + " " + list[0]
		}
		return fmt.Sprintf("%s %d releases", many, len(list))
	}
	switch {
	case len(handed) > 0 && already:
		// The chart was automated before: the commit is about the image alone.
		ch.subject = "let " + sub.w.Label() + " decide " + of(handed, "the image of", "the images of")
		ch.action = "unpin"
	case len(handed) > 0:
		ch.subject += " and let it decide " + of(handed, "the image of", "the images of")
	case len(stopped) > 0:
		ch.subject += ", not " + of(stopped, "the image tag of", "the image tags of")
	}
}

// valuesHint says, for an image that a HelmRelease's values name in a shape
// flux-retro does not read, where that is and the way out (WEB-27). "" when
// the values are read or say nothing about the image.
func valuesHint(values []byte, running string) string {
	where, hint := locate.ValuesUnread(values, running)
	if where == "" {
		return ""
	}
	return fmt.Sprintf("The values of the HelmRelease name this image at %s, in a shape flux-retro does not read, so it cannot change the tag there. To automate or update it here, %s.", where, hint)
}
