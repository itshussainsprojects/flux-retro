// Package flux connects workloads to Flux: tracing a workload back to its
// Git source and building the image automation objects
// (docs/spec/02-flux-objects.md).
package flux

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	ReasonFluxBootstrap       = "FluxBootstrap"
)

// PartOfLabel is the label `flux bootstrap` puts, with the value "flux", on
// every controller in gotk-components.yaml (DSC-21).
const PartOfLabel = "app.kubernetes.io/part-of"

// Source is where a workload comes from.
type Source struct {
	// Reason is empty when flux-retro can write the workload back to Git.
	Reason  string
	Message string

	// HelmRelease is set when a chart renders the workload: the HelmRelease
	// is then what Git declares, and what the Kustomization applies (DSC-2).
	HelmRelease   types.NamespacedName
	Kustomization types.NamespacedName
	// GitRepository is what the Kustomization applies from. PushRepository
	// is set when another GitRepository is pushed with instead (DSC-15); URL
	// and SecretName are then that one's.
	GitRepository  types.NamespacedName
	PushRepository types.NamespacedName
	URL            string
	Branch         string
	SecretName     string
	Locate         locate.Source

	Revision string // GitRepository artifact revision
	SHA      string
	InSync   bool // DSC-8
	// AppliedSHA is the commit the Kustomization last applied.
	AppliedSHA string
	// ReleaseFailed is helm-controller's message when the HelmRelease has
	// failed: it is then not in sync, and not on its way there (DSC-16).
	ReleaseFailed string
	// Undoable is set on a FluxBootstrap source that could otherwise be
	// written back: flux-retro's annotations and markers may still be taken
	// out of it, and nothing else written (DSC-21).
	Undoable bool
	// Failed is the message of a chart's OCIRepository or a FluxInstance
	// that has failed: it is then not in sync, and not on its way there
	// (DSC-22).
	Failed string
}

// Applied reports whether the Kustomization has applied the revision the
// GitRepository holds, whatever came of it afterwards.
func (s Source) Applied() bool { return s.SHA != "" && s.AppliedSHA == s.SHA }

// Writable reports whether the workload can be written back to Git.
func (s Source) Writable() bool { return s.Reason == "" }

// Pusher is the GitRepository whose URL and credentials commits are pushed
// with: the one the workload is applied from, unless DSC-15 found another.
func (s Source) Pusher() types.NamespacedName {
	if s.PushRepository.Name != "" {
		return s.PushRepository
	}
	return s.GitRepository
}

// RepoRef is the branch flux-retro commits to.
func (s Source) RepoRef() gitops.RepoRef { return gitops.RepoRef{URL: s.URL, Branch: s.Branch} }

func refuse(s Source, reason, format string, args ...any) Source {
	s.Reason, s.Message = reason, fmt.Sprintf(format, args...)
	return s
}

// Release returns the HelmRelease that renders a pod workload, or nil when
// the object is not rendered by one that can be read: no Helm labels, a
// release Flux does not own, or a cluster without the HelmRelease API (DSC-2).
func Release(ctx context.Context, c client.Reader, obj client.Object) (*helmv2.HelmRelease, error) {
	labels := obj.GetLabels()
	key := types.NamespacedName{Namespace: labels[HelmNamespaceLabel], Name: labels[HelmNameLabel]}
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

// Intent returns the annotations that say what is wanted for a pod workload:
// its own, or those of the HelmRelease that renders it. Annotations on a
// rendered object are the chart's and are lost at the next upgrade, so they
// are not read (ANN-18). What a controller made is not rendered by a
// release, whatever labels it was given, and has only its own (DSC-20).
func Intent(ctx context.Context, c client.Reader, obj client.Object) (map[string]string, error) {
	if owner := metav1.GetControllerOf(obj); owner != nil {
		if copiesAnnotations(owner) {
			return nil, nil
		}
		return obj.GetAnnotations(), nil
	}
	if obj.GetLabels()[HelmNameLabel] == "" {
		return obj.GetAnnotations(), nil
	}
	hr, err := Release(ctx, c, obj)
	if err != nil || hr == nil {
		return nil, err
	}
	return hr.Annotations, nil
}

// copiesAnnotations reports whether the owner is a controller that copies
// the annotations of a workload declared elsewhere onto the one it makes, so
// that they say nothing about what is wanted for it: Flagger's Canary makes
// the primary from its target (DSC-20).
func copiesAnnotations(owner *metav1.OwnerReference) bool {
	return owner.Kind == "Canary" && strings.HasPrefix(owner.APIVersion, "flagger.app/")
}

// released reports whether helm-controller has finished with the HelmRelease
// as it now stands (DSC-9).
func released(hr *helmv2.HelmRelease) bool {
	return hr.Status.ObservedGeneration == hr.Generation &&
		apimeta.IsStatusConditionTrue(hr.Status.Conditions, meta.ReadyCondition)
}

// ReleaseFailure returns helm-controller's message when a HelmRelease has
// failed, and "" when it is in sync or still being upgraded (DSC-16). Only
// what helm-controller said about the HelmRelease as it now stands counts:
// a condition of an earlier generation is from before it looked.
func ReleaseFailure(hr *helmv2.HelmRelease) string {
	now := func(kind string) *metav1.Condition {
		c := apimeta.FindStatusCondition(hr.Status.Conditions, kind)
		if c == nil || c.ObservedGeneration != hr.Generation {
			return nil
		}
		return c
	}
	ready := now(meta.ReadyCondition)
	if !failedReady(ready) {
		return ""
	}
	msg := ready.Message
	if rel := now(helmv2.ReleasedCondition); rel != nil && rel.Status == metav1.ConditionFalse && rel.Message != "" {
		// Why the upgrade failed, then what became of it (a rollback).
		msg = rel.Message
		if ready.Message != "" && ready.Message != rel.Message {
			msg = strings.TrimRight(msg, ". ") + ". " + ready.Message
		}
	}
	if msg == "" {
		msg = ready.Reason
	}
	return msg
}

// failedReady reports whether a Ready condition that is not True says the
// object has failed: it is False, and not for an attempt under way or a
// wait for a dependency or a source (DSC-16, DSC-22).
func failedReady(ready *metav1.Condition) bool {
	return ready != nil && ready.Status == metav1.ConditionFalse &&
		!strings.Contains(ready.Reason, "Progress") && !strings.HasSuffix(ready.Reason, "NotReady")
}

// Discover traces a pod workload to its Kustomization and GitRepository, by
// way of its HelmRelease when a chart renders it. The returned error is for
// API failures only; "cannot be written back" is a Source with a Reason.
func Discover(ctx context.Context, c client.Reader, obj client.Object) (Source, error) {
	var s Source
	// DSC-20: what a controller made is not declared in Git, whatever labels
	// that controller copied onto it.
	if owner := metav1.GetControllerOf(obj); owner != nil {
		return refuse(s, ReasonUnmanaged, "made by %s %s, not declared in Git", owner.Kind, owner.Name), nil
	}
	labels := obj.GetLabels()
	// DSC-21: Flux's own controllers, as `flux bootstrap` applies them, are
	// upgraded together by bootstrapping again, not one image at a time.
	// What a release before 0.3.1 put there can still be taken out, so the
	// source is traced all the same.
	if labels[PartOfLabel] == "flux" && labels[KustomizeNameLabel] != "" {
		t, err := trace(ctx, c, s, labels, true)
		if err != nil {
			return t, err
		}
		undoable := t.Writable()
		t = refuse(t, ReasonFluxBootstrap,
			"part of Flux, installed by flux bootstrap: run flux bootstrap again to upgrade it, with the other controllers and the CRDs")
		t.Undoable = undoable
		return t, nil
	}
	var hr *helmv2.HelmRelease
	if name := labels[HelmNameLabel]; name != "" {
		var err error
		if hr, err = Release(ctx, c, obj); err != nil {
			return s, err
		}
		if hr == nil {
			return refuse(s, ReasonHelmManaged, "rendered by Helm release %q, which is not a HelmRelease on this cluster", name), nil
		}
		s.HelmRelease = client.ObjectKeyFromObject(hr)
		labels = hr.Labels
	}
	s, err := trace(ctx, c, s, labels, hr == nil || released(hr))
	if err == nil && hr != nil && !s.InSync {
		s.ReleaseFailed = ReleaseFailure(hr)
	}
	return s, err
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
	if s.SecretName == "" {
		push, err := pushSibling(ctx, c, &gr, branch)
		if err != nil {
			return s, err
		}
		if push != nil {
			s.PushRepository = client.ObjectKeyFromObject(push)
			s.URL, s.SecretName = push.Spec.URL, push.Spec.SecretRef.Name
		}
	}

	if a := gr.Status.Artifact; a != nil {
		s.Revision = a.Revision
		s.SHA = RevisionSHA(a.Revision)
		s.InSync = a.Revision != "" && ks.Status.LastAppliedRevision == a.Revision && settled
	}
	return s, nil
}

// pushSibling finds the GitRepository to push with when the one a workload is
// applied from has no credentials (DSC-15): one beside it, in the same
// namespace, that follows the same repository and branch and does have
// some. Flux reads with the one and image automation pushes with the other,
// which is how a cluster keeps its reading side without a key. The first by
// name is taken; nil means there is none.
func pushSibling(ctx context.Context, c client.Reader, reader *sourcev1.GitRepository, branch string) (*sourcev1.GitRepository, error) {
	var list sourcev1.GitRepositoryList
	if err := c.List(ctx, &list, client.InNamespace(reader.Namespace)); err != nil {
		return nil, err
	}
	var found *sourcev1.GitRepository
	for i := range list.Items {
		gr := &list.Items[i]
		if gr.Name == reader.Name || gr.Spec.SecretRef == nil || gr.Spec.SecretRef.Name == "" {
			continue
		}
		if p := gr.Spec.Provider; p != "" && p != "generic" {
			continue
		}
		if b, _ := TrackedBranch(gr.Spec.Reference); b != branch {
			continue
		}
		if !SameRepository(gr.Spec.URL, reader.Spec.URL) {
			continue
		}
		if found == nil || gr.Name < found.Name {
			found = gr
		}
	}
	return found, nil
}

// SameRepository reports whether two URLs name one repository on one host,
// whatever the transport: `https://github.com/acme/fleet` and
// `ssh://git@github.com/acme/fleet.git` do. The user, the port and a
// trailing `.git` are not part of the name.
func SameRepository(a, b string) bool {
	name := func(raw string) (string, bool) {
		u, err := url.Parse(raw)
		if err != nil {
			return "", false
		}
		path := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
		if path == "" {
			return "", false
		}
		return strings.ToLower(u.Hostname()) + "/" + path, true
	}
	na, ok := name(a)
	if !ok {
		return false
	}
	nb, ok := name(b)
	return ok && na == nb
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

// LoadCredentials reads the secret of the GitRepository that is pushed with. Pass an uncached reader:
// credentials are fetched at the moment of use and never kept (DSC-6).
func LoadCredentials(ctx context.Context, c client.Reader, s Source) (gitops.Credentials, error) {
	if s.SecretName == "" {
		return gitops.Credentials{}, nil
	}
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: s.Pusher().Namespace, Name: s.SecretName}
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
