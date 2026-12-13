// Package flux connects workloads to Flux: tracing a Deployment back to its
// Git source and building the image automation objects
// (docs/spec/02-flux-objects.md).
package flux

import (
	"context"
	"fmt"
	"strings"
	"time"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/locate"
)

// Labels Flux puts on the objects it applies.
const (
	KustomizeNameLabel      = "kustomize.toolkit.fluxcd.io/name"
	KustomizeNamespaceLabel = "kustomize.toolkit.fluxcd.io/namespace"
	HelmNameLabel           = "helm.toolkit.fluxcd.io/name"
	HelmNamespaceLabel      = "helm.toolkit.fluxcd.io/namespace"

	reconcileRequestAnnotation = "reconcile.fluxcd.io/requestedAt"
)

// Reasons a workload has no writable Git source.
const (
	ReasonUnmanaged           = "Unmanaged"
	ReasonHelmManaged         = "HelmManaged"
	ReasonUnsupportedSource   = "UnsupportedSource"
	ReasonUnsupportedRef      = "UnsupportedRef"
	ReasonUnsupportedProvider = "UnsupportedProvider"
)

// Source is where a workload comes from.
type Source struct {
	// Reason is empty when flux-retro can write the workload back to Git.
	Reason  string
	Message string

	// HelmRelease is set when a chart renders the workload: the HelmRelease
	// is then what Git declares, and what the Kustomization applies (DSC-2).
	HelmRelease   types.NamespacedName
	Kustomization types.NamespacedName
	GitRepository types.NamespacedName
	URL           string
	Branch        string
	SecretName    string
	Locate        locate.Source

	Revision string // GitRepository artifact revision
	SHA      string
	InSync   bool // DSC-8
	// AppliedSHA is the commit the Kustomization last applied.
	AppliedSHA string
}

// Writable reports whether the workload can be written back to Git.
func (s Source) Writable() bool { return s.Reason == "" }

// RepoRef is the branch flux-retro commits to.
func (s Source) RepoRef() gitops.RepoRef { return gitops.RepoRef{URL: s.URL, Branch: s.Branch} }

// Target is what the Git writer needs to find the Deployment's tags in this
// source: the Deployment itself, or the HelmRelease that renders it together
// with the images its containers run (LOC-12, LOC-13).
func (s Source) Target(creds gitops.Credentials, d *appsv1.Deployment) gitops.Target {
	t := gitops.Target{Repo: s.RepoRef(), Creds: creds, Source: s.Locate, Namespace: d.Namespace, Name: d.Name}
	if s.HelmRelease.Name != "" {
		rel := &gitops.Release{Namespace: s.HelmRelease.Namespace, Name: s.HelmRelease.Name, Images: map[string]string{}}
		for _, list := range [][]corev1.Container{d.Spec.Template.Spec.Containers, d.Spec.Template.Spec.InitContainers} {
			for _, c := range list {
				rel.Images[c.Name] = c.Image
			}
		}
		t.Release = rel
	}
	return t
}

func refuse(s Source, reason, format string, args ...any) Source {
	s.Reason, s.Message = reason, fmt.Sprintf(format, args...)
	return s
}

// Release returns the HelmRelease that renders a Deployment, or nil when the
// Deployment is not rendered by one that can be read: no Helm labels, a
// release Flux does not own, or a cluster without the HelmRelease API (DSC-2).
func Release(ctx context.Context, c client.Reader, d *appsv1.Deployment) (*helmv2.HelmRelease, error) {
	key := types.NamespacedName{Namespace: d.Labels[HelmNamespaceLabel], Name: d.Labels[HelmNameLabel]}
	if key.Name == "" || key.Namespace == "" {
		return nil, nil
	}
	var hr helmv2.HelmRelease
	if err := c.Get(ctx, key, &hr); err != nil {
		if apierrors.IsNotFound(err) || apimeta.IsNoMatchError(err) {
			return nil, nil
		}
		return nil, err
	}
	return &hr, nil
}

// Intent returns the annotations that say what is wanted for a Deployment:
// its own, or those of the HelmRelease that renders it. Annotations on a
// rendered Deployment are the chart's and are lost at the next upgrade, so
// they are not read.
func Intent(ctx context.Context, c client.Reader, d *appsv1.Deployment) (map[string]string, error) {
	if d.Labels[HelmNameLabel] == "" {
		return d.Annotations, nil
	}
	hr, err := Release(ctx, c, d)
	if err != nil || hr == nil {
		return nil, err
	}
	return hr.Annotations, nil
}

// released reports whether helm-controller has finished with the HelmRelease
// as it now stands (DSC-9).
func released(hr *helmv2.HelmRelease) bool {
	return hr.Status.ObservedGeneration == hr.Generation &&
		apimeta.IsStatusConditionTrue(hr.Status.Conditions, meta.ReadyCondition)
}

// Discover traces a Deployment to its Kustomization and GitRepository, by way
// of its HelmRelease when a chart renders it. The returned error is for API
// failures only; "cannot be written back" is a Source with a Reason.
func Discover(ctx context.Context, c client.Reader, d *appsv1.Deployment) (Source, error) {
	var s Source
	labels := d.Labels
	var hr *helmv2.HelmRelease
	if name := d.Labels[HelmNameLabel]; name != "" {
		var err error
		if hr, err = Release(ctx, c, d); err != nil {
			return s, err
		}
		if hr == nil {
			return refuse(s, ReasonHelmManaged, "rendered by Helm release %q, which is not a HelmRelease on this cluster", name), nil
		}
		s.HelmRelease = client.ObjectKeyFromObject(hr)
		labels = hr.Labels
	}
	return trace(ctx, c, s, labels, hr == nil || released(hr))
}

// trace follows the labels of an object Flux applied to its Kustomization
// and GitRepository. settled says whether whatever acts on the object after
// the Kustomization has applied it (helm-controller, source-controller, the
// Flux Operator) has finished (DSC-9, DSC-13).
func trace(ctx context.Context, c client.Reader, s Source, labels map[string]string, settled bool) (Source, error) {
	s.Kustomization = types.NamespacedName{
		Namespace: labels[KustomizeNamespaceLabel],
		Name:      labels[KustomizeNameLabel],
	}
	if s.Kustomization.Name == "" || s.Kustomization.Namespace == "" {
		if s.HelmRelease.Name != "" {
			return refuse(s, ReasonUnmanaged, "HelmRelease %s is not applied by a Flux Kustomization", s.HelmRelease), nil
		}
		return refuse(s, ReasonUnmanaged, "not applied by a Flux Kustomization"), nil
	}
	var ks kustomizev1.Kustomization
	if err := c.Get(ctx, s.Kustomization, &ks); err != nil {
		if apierrors.IsNotFound(err) {
			return refuse(s, ReasonUnmanaged, "Kustomization %s no longer exists", s.Kustomization), nil
		}
		return s, err
	}

	s.AppliedSHA = RevisionSHA(ks.Status.LastAppliedRevision)
	s.Locate = locate.Source{
		Path:            ks.Spec.Path,
		TargetNamespace: ks.Spec.TargetNamespace,
		NamePrefix:      ks.Spec.NamePrefix,
		NameSuffix:      ks.Spec.NameSuffix,
	}
	for _, img := range ks.Spec.Images {
		s.Locate.OverriddenImages = append(s.Locate.OverriddenImages, img.Name)
	}

	ref := ks.Spec.SourceRef
	if ref.Kind != sourcev1.GitRepositoryKind {
		return refuse(s, ReasonUnsupportedSource, "source is a %s; only GitRepository can be written back", ref.Kind), nil
	}
	s.GitRepository = types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}
	if s.GitRepository.Namespace == "" {
		s.GitRepository.Namespace = ks.Namespace
	}
	var gr sourcev1.GitRepository
	if err := c.Get(ctx, s.GitRepository, &gr); err != nil {
		if apierrors.IsNotFound(err) {
			return refuse(s, ReasonUnsupportedSource, "GitRepository %s does not exist", s.GitRepository), nil
		}
		return s, err
	}
	s.URL = gr.Spec.URL
	if gr.Spec.SecretRef != nil {
		s.SecretName = gr.Spec.SecretRef.Name
	}
	if p := gr.Spec.Provider; p != "" && p != "generic" {
		return refuse(s, ReasonUnsupportedProvider, "GitRepository uses provider %q; only generic credentials are supported", p), nil
	}
	branch, what := TrackedBranch(gr.Spec.Reference)
	if branch == "" {
		return refuse(s, ReasonUnsupportedRef, "GitRepository tracks %s, not a branch, so there is nothing to push to", what), nil
	}
	s.Branch = branch

	if a := gr.Status.Artifact; a != nil {
		s.Revision = a.Revision
		s.SHA = RevisionSHA(a.Revision)
		s.InSync = a.Revision != "" && ks.Status.LastAppliedRevision == a.Revision && settled
	}
	return s, nil
}

// TrackedBranch is the branch a GitRepository's reference follows (DSC-4),
// read the way Flux resolves it: of the fields that are set, the last of
// branch, tag, semver, name and commit decides. A branch is one however it
// is written, as `branch: main` or as `name: refs/heads/main`. When the
// reference follows something else, branch is "" and what says which.
func TrackedBranch(r *sourcev1.GitRepositoryRef) (branch, what string) {
	const heads = "refs/heads/"
	switch {
	case r == nil:
		return "master", "" // Flux's default
	case r.Commit != "":
		return "", "the commit " + r.Commit
	case r.Name != "":
		if b, ok := strings.CutPrefix(r.Name, heads); ok && b != "" {
			return b, ""
		}
		return "", "the reference " + r.Name
	case r.SemVer != "":
		return "", "tags in the range " + r.SemVer
	case r.Tag != "":
		return "", "the tag " + r.Tag
	case r.Branch != "":
		return r.Branch, ""
	}
	return "master", ""
}

// RevisionSHA extracts the commit SHA from a Flux revision such as
// "main@sha1:4f5c…" (DSC-8).
func RevisionSHA(revision string) string {
	if i := strings.LastIndexAny(revision, ":/"); i >= 0 {
		return revision[i+1:]
	}
	return revision
}

// LoadCredentials reads the GitRepository's secret. Pass an uncached reader:
// credentials are fetched at the moment of use and never kept (DSC-6).
func LoadCredentials(ctx context.Context, c client.Reader, s Source) (gitops.Credentials, error) {
	if s.SecretName == "" {
		return gitops.Credentials{}, nil
	}
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: s.GitRepository.Namespace, Name: s.SecretName}
	if err := c.Get(ctx, key, &secret); err != nil {
		return gitops.Credentials{}, fmt.Errorf("cannot read Git credentials %s: %w", key, err)
	}
	return gitops.CredentialsFromSecret(secret.Data), nil
}

// RequestReconcile asks source-controller to fetch the repository now
// (CTL-11).
func RequestReconcile(ctx context.Context, c client.Client, repo types.NamespacedName) error {
	var gr sourcev1.GitRepository
	if err := c.Get(ctx, repo, &gr); err != nil {
		return err
	}
	patch := client.MergeFrom(gr.DeepCopy())
	if gr.Annotations == nil {
		gr.Annotations = map[string]string{}
	}
	gr.Annotations[reconcileRequestAnnotation] = time.Now().Format(time.RFC3339Nano)
	return c.Patch(ctx, &gr, patch)
}
