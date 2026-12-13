package web

import (
	"context"
	"fmt"
	"net/http"
	"sort"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/locate"
)

// A HelmRelease is upgraded one way: by its chart's version, or by an image
// tag in its values. This file is what the API knows about that choice
// (WEB-19 to WEB-21).

// ChartLine is the chart of the HelmRelease that renders a Deployment, and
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

// describeRelease fills in what a Deployment's HelmRelease says about it:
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
		c.ChartDefault = !locate.ValuesName(values, images[c.Name])
	}
	return nil
}

// chartLed refuses to turn image tag automation on for a Deployment whose
// HelmRelease is already upgraded through its chart (WEB-20).
func (s *Server) chartLed(ctx context.Context, sub *subject) *apiError {
	if sub.w.Kind != flux.KindDeployment || sub.src.HelmRelease.Name == "" || wasAutomated(s.Annotations, sub.wanted) {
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

// leadReleases adds, to a change that automates a chart, the end of image
// tag automation in the HelmReleases that install it (WEB-21): a release is
// upgraded one way. Where a release cannot join the commit, the plan says
// that its image tag is still automated.
func (s *Server) leadReleases(ctx context.Context, u auth.User, sub *subject, ch *change) {
	apis := s.apis(ctx)
	if !apis.Helm {
		return
	}
	var releases helmv2.HelmReleaseList
	if err := s.Reader.List(ctx, &releases); err != nil {
		return
	}
	chart := client.ObjectKeyFromObject(sub.w.Object)
	var stopped []string
	for _, release := range flux.ChartUsers(releases.Items)[chart] {
		var hr *helmv2.HelmRelease
		for i := range releases.Items {
			if client.ObjectKeyFromObject(&releases.Items[i]) == release {
				hr = &releases.Items[i]
			}
		}
		if hr == nil || !wasAutomated(s.Annotations, hr.Annotations) {
			continue
		}
		still := func(format string, args ...any) {
			ch.notes = append(ch.notes, fmt.Sprintf("The image tag of HelmRelease %s stays automated: ", release)+
				fmt.Sprintf(format, args...)+" A release should be upgraded one way; stop the image tag automation there.")
		}
		// The annotations are the HelmRelease's, so one Deployment it
		// renders is enough to carry the change; the controller takes any
		// other marker of the release away once the annotation is off.
		var rendered appsv1.DeploymentList
		if err := s.Reader.List(ctx, &rendered, client.MatchingLabels{
			flux.HelmNameLabel: release.Name, flux.HelmNamespaceLabel: release.Namespace,
		}); err != nil || len(rendered.Items) == 0 {
			still("flux-retro finds no Deployment that it renders.")
			continue
		}
		sort.Slice(rendered.Items, func(i, j int) bool { return rendered.Items[i].Name < rendered.Items[j].Name })
		dep, e := s.lookup(ctx, u, flux.KindDeployment, client.ObjectKeyFromObject(&rendered.Items[0]))
		if e != nil {
			still("%s.", e.Message)
			continue
		}
		if dep.src.RepoRef() != sub.src.RepoRef() {
			still("it is declared in another repository or branch, so it is not part of this commit.")
			continue
		}
		ann := s.Annotations.Render(false, nil)
		_, selected, err := s.after(dep, ann)
		if err != nil {
			still("%v.", err)
			continue
		}
		edit := gitops.Edit{Annotations: &ann, LiveImages: map[string]string{}}
		s.markers(&edit, dep, selected, false)
		ch.items = append(ch.items, changeItem{sub: dep, edit: edit,
			done: func(w Workload) bool { return w.Tracked && !w.Automated }})
		stopped = append(stopped, release.String())
	}
	if len(stopped) == 1 {
		ch.subject += ", not the image tag of " + stopped[0]
	} else if len(stopped) > 1 {
		ch.subject += fmt.Sprintf(", not the image tags of %d releases", len(stopped))
	}
}
