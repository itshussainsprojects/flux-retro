// Package flux connects workloads to Flux: tracing a Deployment back to its
// Git source and building the image automation objects
// (docs/spec/02-flux-objects.md).
package flux

import (
	"context"
	"fmt"
	"strings"
	"time"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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

func refuse(s Source, reason, format string, args ...any) Source {
	s.Reason, s.Message = reason, fmt.Sprintf(format, args...)
	return s
}

// Discover traces a Deployment to its Kustomization and GitRepository. The
// returned error is for API failures only; "cannot be written back" is a
// Source with a Reason.
func Discover(ctx context.Context, c client.Reader, d *appsv1.Deployment) (Source, error) {
	var s Source
	if hr := d.Labels[HelmNameLabel]; hr != "" {
		return refuse(s, ReasonHelmManaged, "rendered by HelmRelease %q; image tags live in chart values", hr), nil
	}
	s.Kustomization = types.NamespacedName{
		Namespace: d.Labels[KustomizeNamespaceLabel],
		Name:      d.Labels[KustomizeNameLabel],
	}
	if s.Kustomization.Name == "" || s.Kustomization.Namespace == "" {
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
	switch r := gr.Spec.Reference; {
	case r == nil:
		s.Branch = "master" // Flux's default
	case r.Branch != "" && r.Tag == "" && r.SemVer == "" && r.Name == "" && r.Commit == "":
		s.Branch = r.Branch
	default:
		return refuse(s, ReasonUnsupportedRef, "GitRepository does not track a plain branch, so there is nothing to push to"), nil
	}

	if a := gr.Status.Artifact; a != nil {
		s.Revision = a.Revision
		s.SHA = RevisionSHA(a.Revision)
		s.InSync = a.Revision != "" && ks.Status.LastAppliedRevision == a.Revision
	}
	return s, nil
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
