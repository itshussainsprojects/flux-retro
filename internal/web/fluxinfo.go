package web

import (
	"sort"

	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"github.com/kingdonb/flux-retro/internal/flux"
)

// How a FluxInstance and the Flux Operator that serves it are installed
// (WEB-18). Flux is upgraded by two versions, the operator's and the
// FluxInstance's, and only what is declared in Git can be automated there.
const (
	// InstallPaired: the FluxInstance is declared in Git and so is the
	// OCIRepository the operator's chart comes from, so the two versions
	// can be automated together.
	InstallPaired = "paired"
	// InstallChartNotFollowed: both are in Git, but the operator's
	// HelmRelease takes its chart from something flux-retro does not follow.
	InstallChartNotFollowed = "chart-not-followed"
	// InstallOperatorNotInGit: the FluxInstance is in Git; the operator was
	// installed by hand.
	InstallOperatorNotInGit = "operator-not-in-git"
	// InstallInstanceNotInGit: the operator is in Git; the FluxInstance was
	// applied by hand.
	InstallInstanceNotInGit = "instance-not-in-git"
	// InstallNeitherInGit: both were set up by hand.
	InstallNeitherInGit = "neither-in-git"
	// InstallOperatorNotFound: no Flux Operator Deployment was found, so
	// nothing is said about it.
	InstallOperatorNotFound = "operator-not-found"
)

// FluxInfo is what the Flux row says beyond its version (WEB-18).
type FluxInfo struct {
	// Running is the Flux version the operator last installed.
	Running string `json:"running,omitempty"`
	// Cap is the newest Flux the operator is known to install (FLX-19).
	Cap string `json:"cap,omitempty"`
	// Components names the Deployments the operator installed, which are
	// not rows of their own (DSC-12).
	Components []string `json:"components,omitempty"`
	// InGit says a Flux Kustomization applies the FluxInstance.
	InGit    bool          `json:"inGit"`
	Operator *OperatorInfo `json:"operator,omitempty"`
	Install  string        `json:"install"`
	// Path is the directory of the Kustomization that applies the
	// FluxInstance: where the suggested manifests would go.
	Path string `json:"path,omitempty"`
	// Suggest is the manifests that would bring into Git what is not there.
	// flux-retro shows them; it does not add files to a repository.
	Suggest string `json:"suggest,omitempty"`
}

// OperatorInfo is the Flux Operator as found in the cluster.
type OperatorInfo struct {
	Deployment  string `json:"deployment"`
	Version     string `json:"version,omitempty"`
	HelmRelease string `json:"helmRelease,omitempty"`
	InGit       bool   `json:"inGit"`
	// Chart is the namespace and name of the OCIRepository row whose
	// version is the operator's.
	Chart *WorkloadRef `json:"chart,omitempty"`
}

// instanceManifest is a FluxInstance as one would commit it: what was asked
// for, without what the cluster added.
func instanceManifest(u *unstructured.Unstructured) string {
	out, err := yaml.Marshal(map[string]any{
		"apiVersion": u.GetAPIVersion(),
		"kind":       u.GetKind(),
		"metadata":   map[string]any{"name": u.GetName(), "namespace": u.GetNamespace()},
		"spec":       u.Object["spec"],
	})
	if err != nil {
		return ""
	}
	return string(out)
}

func (inv *Inventory) fluxInfo(wl *flux.Workload, op flux.Operator, src flux.Source, components []string,
	policies map[types.NamespacedName]*imagev1.ImagePolicy) *FluxInfo {

	u, _ := wl.Object.(*unstructured.Unstructured)
	if u == nil {
		return nil
	}
	info := &FluxInfo{
		Running:    flux.InstanceRunning(u),
		Components: append([]string{}, components...),
		InGit:      flux.InGitByLabels(u.GetLabels()),
		Path:       src.Locate.Path,
	}
	sort.Strings(info.Components)
	if pol := policies[types.NamespacedName{Namespace: wl.Namespace(), Name: wl.PolicyName(flux.LineFlux)}]; pol != nil {
		info.Cap = pol.Annotations[flux.Builder{Annotations: inv.Annotations}.CapKey()]
	}
	if !op.Found() {
		info.Install = InstallOperatorNotFound
		return info
	}
	info.Operator = &OperatorInfo{Deployment: op.Deployment.String(), Version: op.Version, InGit: op.InGit}
	if op.HelmRelease.Name != "" {
		info.Operator.HelmRelease = op.HelmRelease.String()
	}
	if op.Chart.Name != "" {
		info.Operator.Chart = &WorkloadRef{Kind: flux.KindChart, Namespace: op.Chart.Namespace, Name: op.Chart.Name}
	}
	operator := flux.OperatorManifests(op.Deployment.Namespace, op.Version)
	switch {
	case info.InGit && op.ChartInGit:
		info.Install = InstallPaired
	case info.InGit && op.InGit:
		info.Install = InstallChartNotFollowed
	case info.InGit:
		info.Install, info.Suggest = InstallOperatorNotInGit, operator
	case op.InGit:
		info.Install, info.Suggest = InstallInstanceNotInGit, instanceManifest(u)
	default:
		info.Install, info.Suggest = InstallNeitherInGit, operator+"---\n"+instanceManifest(u)
	}
	return info
}
