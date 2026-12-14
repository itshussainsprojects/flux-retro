package flux

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/imageref"
)

// Labels the Flux Operator puts on what it installs for a FluxInstance, and
// the label its own Deployment carries however it was installed.
const (
	InstanceNameLabel      = operatorGroup + "/name"
	InstanceNamespaceLabel = operatorGroup + "/namespace"

	appNameLabel = "app.kubernetes.io/name"
	operatorName = "flux-operator"
)

// OutdatedReason is the reason of the Event the Flux Operator records on a
// FluxInstance when the operator can install a newer Flux than the instance
// asks for (FLX-19).
const OutdatedReason = "OutdatedVersion"

var latestStable = regexp.MustCompile(`latest stable version is (v?\d+\.\d+\.\d+)\b`)

// PartOfInstance returns the FluxInstance whose operator installed the
// object, as its labels say, or a zero name (DSC-12).
func PartOfInstance(labels map[string]string) types.NamespacedName {
	if labels[InstanceNameLabel] == "" || labels[InstanceNamespaceLabel] == "" {
		return types.NamespacedName{}
	}
	return types.NamespacedName{Namespace: labels[InstanceNamespaceLabel], Name: labels[InstanceNameLabel]}
}

func version(s string) *semver.Version {
	if s == "" {
		return nil
	}
	v, err := semver.StrictNewVersion(strings.TrimPrefix(s, "v"))
	if err != nil {
		return nil
	}
	return v
}

// InstanceCap is the newest Flux version the operator of a FluxInstance is
// known to install: the newest of what it has installed, what the instance
// asks for, what the operator's events name as its latest, and known, the
// cap found earlier. It is "" when none of these is a version (FLX-19).
//
// An operator installs only the Flux versions it was built with, so a
// version beyond this one would be refused: the FluxInstance would stop
// reconciling until its operator is upgraded.
func InstanceCap(ctx context.Context, c client.Reader, u *unstructured.Unstructured, known string) string {
	spec, _, _ := unstructured.NestedString(u.Object, "spec", "distribution", "version")
	candidates := []string{known, InstanceRunning(u)}
	if version(spec) != nil {
		candidates = append(candidates, spec)
	}
	var events corev1.EventList
	// Events are an extra: without permission to list them the cap is what
	// is already running, which is always safe.
	if err := c.List(ctx, &events, client.InNamespace(u.GetNamespace())); err == nil {
		for i := range events.Items {
			e := &events.Items[i]
			if e.Reason != OutdatedReason || e.InvolvedObject.Kind != KindInstance || e.InvolvedObject.Name != u.GetName() {
				continue
			}
			if m := latestStable.FindStringSubmatch(e.Message); m != nil {
				candidates = append(candidates, m[1])
			}
		}
	}
	var newest *semver.Version
	for _, s := range candidates {
		if v := version(s); v != nil && (newest == nil || v.GreaterThan(newest)) {
			newest = v
		}
	}
	if newest == nil {
		return ""
	}
	return newest.String()
}

// Capped narrows a semver policy to versions no later than cap. Every
// alternative of the range is narrowed (FLX-19).
func Capped(p annotations.Policy, cap string) annotations.Policy {
	if cap == "" || p.SemVer == "" {
		return p
	}
	parts := strings.Split(p.SemVer, "||")
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "*" {
			parts[i] = "<=" + cap
		} else {
			parts[i] = part + " <=" + cap
		}
	}
	p.SemVer = strings.Join(parts, " || ")
	return p
}

// Operator is the Flux Operator as it runs in the cluster, and how it got
// there (DSC-14).
type Operator struct {
	// Deployment is the operator's Deployment; the name is empty when none
	// was found.
	Deployment types.NamespacedName
	// Version is the version of the operator that runs, such as "0.20.0".
	Version string
	// HelmRelease is the Flux HelmRelease that installs it, if one does.
	HelmRelease types.NamespacedName
	// InGit says that HelmRelease is applied by a Flux Kustomization.
	InGit bool
	// Chart is the OCIRepository the HelmRelease takes its chart from, if
	// it takes it from one: the row whose version is the operator's.
	Chart types.NamespacedName
	// ChartInGit says that OCIRepository is applied by a Flux Kustomization:
	// its version is then a line in Git, which is what can be automated.
	ChartInGit bool
}

// Found reports whether an operator Deployment was found.
func (o Operator) Found() bool { return o.Deployment.Name != "" }

// InGitByLabels reports whether a Flux Kustomization applied the object: it
// is then declared in a Git repository, or another source, already (DSC-1).
func InGitByLabels(labels map[string]string) bool {
	return labels[KustomizeNameLabel] != "" && labels[KustomizeNamespaceLabel] != ""
}

// FindOperator looks for the Flux Operator's Deployment and traces how it
// was installed (DSC-14).
func FindOperator(ctx context.Context, c client.Reader, apis APIs) (Operator, error) {
	var deps appsv1.DeploymentList
	if err := c.List(ctx, &deps, client.MatchingLabels{appNameLabel: operatorName}); err != nil {
		return Operator{}, err
	}
	if len(deps.Items) == 0 {
		return Operator{}, nil
	}
	d := &deps.Items[0]
	op := Operator{Deployment: client.ObjectKeyFromObject(d)}
	for _, ctr := range d.Spec.Template.Spec.Containers {
		if v := version(imageref.Parse(ctr.Image).Tag); v != nil {
			op.Version = v.String()
			break
		}
	}
	if !apis.Helm {
		return op, nil
	}
	hr, err := Release(ctx, c, d)
	if err != nil || hr == nil {
		return op, err
	}
	op.HelmRelease = client.ObjectKeyFromObject(hr)
	op.InGit = InGitByLabels(hr.Labels)
	if ref := hr.Spec.ChartRef; ref != nil && ref.Kind == sourcev1.OCIRepositoryKind && apis.Charts {
		key := types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}
		if key.Namespace == "" {
			key.Namespace = hr.Namespace
		}
		var repo sourcev1.OCIRepository
		switch err := c.Get(ctx, key, &repo); {
		case err == nil:
			op.Chart, op.ChartInGit = key, InGitByLabels(repo.Labels)
		case apierrors.IsNotFound(err) || apimeta.IsNoMatchError(err):
		default:
			return op, err
		}
	}
	return op, nil
}

// operatorChartURL is where the Flux Operator's chart is published.
const operatorChartURL = "oci://ghcr.io/controlplaneio-fluxcd/charts/flux-operator"

// OperatorManifests is what to add to Git so that Flux installs the Flux
// Operator from its chart, pinned at a version: an OCIRepository, whose tag
// flux-retro can then follow, and a HelmRelease (UI-20). Adding them to a
// cluster where the operator was installed another way is a migration that
// the operator's own documentation describes; flux-retro only shows the
// manifests.
func OperatorManifests(namespace, version string) string {
	if version == "" {
		version = "0.0.0 # the version of the operator that runs now"
	} else {
		version = fmt.Sprintf("%q", version)
	}
	return fmt.Sprintf(`apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: flux-operator
  namespace: %[1]s
spec:
  interval: 1h
  url: %[2]s
  layerSelector:
    mediaType: application/vnd.cncf.helm.chart.content.v1.tar+gzip
    operation: copy
  ref:
    tag: %[3]s
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: flux-operator
  namespace: %[1]s
spec:
  interval: 1h
  releaseName: flux-operator
  chartRef:
    kind: OCIRepository
    name: flux-operator
`, namespace, operatorChartURL, version)
}
