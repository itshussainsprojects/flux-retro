// Package fluxtest builds the cluster side of a Flux setup for tests: a
// scheme, and a GitRepository + Kustomization + Deployment wired together the
// way Flux would leave them.
package fluxtest

import (
	"context"
	"testing"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kingdonb/flux-retro/internal/flux"
)

// Names used by the fixtures.
var (
	GitRepositoryKey = types.NamespacedName{Namespace: "flux-system", Name: "fleet"}
	KustomizationKey = types.NamespacedName{Namespace: "flux-system", Name: "apps"}
)

// Scheme returns a scheme with core, apps and the Flux APIs flux-retro uses.
func Scheme() *runtime.Scheme {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		clientgoscheme.AddToScheme, sourcev1.AddToScheme, kustomizev1.AddToScheme,
		imagev1.AddToScheme, autov1.AddToScheme, helmv2.AddToScheme,
	} {
		if err := add(s); err != nil {
			panic(err)
		}
	}
	// The Flux Operator's FluxInstance is read without its Go types.
	s.AddKnownTypeWithName(flux.InstanceGVK, &unstructured.Unstructured{})
	s.AddKnownTypeWithName(flux.InstanceGVK.GroupVersion().WithKind(flux.KindInstance+"List"), &unstructured.UnstructuredList{})
	return s
}

// Revision renders a commit SHA the way source-controller reports it.
func Revision(sha string) string { return "main@sha1:" + sha }

// GitRepository returns a GitRepository tracking main at url, with an
// artifact at sha.
func GitRepository(url, sha string) *sourcev1.GitRepository {
	return &sourcev1.GitRepository{
		ObjectMeta: metav1.ObjectMeta{Namespace: GitRepositoryKey.Namespace, Name: GitRepositoryKey.Name},
		Spec: sourcev1.GitRepositorySpec{
			URL:       url,
			Reference: &sourcev1.GitRepositoryRef{Branch: "main"},
		},
		Status: sourcev1.GitRepositoryStatus{Artifact: &meta.Artifact{Revision: Revision(sha)}},
	}
}

// Kustomization returns a Kustomization applying path from the fixture
// GitRepository, having applied sha.
func Kustomization(path, sha string) *kustomizev1.Kustomization {
	return &kustomizev1.Kustomization{
		ObjectMeta: metav1.ObjectMeta{Namespace: KustomizationKey.Namespace, Name: KustomizationKey.Name},
		Spec: kustomizev1.KustomizationSpec{
			Path:      path,
			SourceRef: kustomizev1.CrossNamespaceSourceReference{Kind: "GitRepository", Name: GitRepositoryKey.Name},
		},
		Status: kustomizev1.KustomizationStatus{LastAppliedRevision: Revision(sha)},
	}
}

// Deployment decodes a manifest and labels it as applied by the fixture
// Kustomization.
func Deployment(t testing.TB, manifest string) *appsv1.Deployment {
	t.Helper()
	var d appsv1.Deployment
	if err := yaml.Unmarshal([]byte(manifest), &d); err != nil {
		t.Fatalf("bad manifest: %v", err)
	}
	if d.Namespace == "" {
		d.Namespace = "default"
	}
	if d.Labels == nil {
		d.Labels = map[string]string{}
	}
	d.Labels[flux.KustomizeNameLabel] = KustomizationKey.Name
	d.Labels[flux.KustomizeNamespaceLabel] = KustomizationKey.Namespace
	d.UID = types.UID("uid-" + d.Name)
	return &d
}

// Object decodes the manifest of a pod workload of any kind (a Deployment,
// StatefulSet, DaemonSet or CronJob, by the manifest's `kind`; none is a
// Deployment) and labels it as applied by the fixture Kustomization. A
// Deployment is what Deployment returns; the others have the UID
// "uid-<kind word>-<name>", so that a pair of one name is told apart.
func Object(t testing.TB, manifest string) client.Object {
	t.Helper()
	var meta metav1.TypeMeta
	if err := yaml.Unmarshal([]byte(manifest), &meta); err != nil {
		t.Fatalf("bad manifest: %v", err)
	}
	if meta.Kind == "" || meta.Kind == flux.KindDeployment {
		return Deployment(t, manifest)
	}
	k, ok := flux.PodKindOf(meta.Kind)
	if !ok {
		t.Fatalf("%s is not a kind of pod workload", meta.Kind)
	}
	obj := k.New()
	if err := yaml.Unmarshal([]byte(manifest), obj); err != nil {
		t.Fatalf("bad manifest: %v", err)
	}
	// As the API server returns it: a typed object carries no kind.
	obj.GetObjectKind().SetGroupVersionKind(schema.GroupVersionKind{})
	if obj.GetNamespace() == "" {
		obj.SetNamespace("default")
	}
	labels := obj.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[flux.KustomizeNameLabel] = KustomizationKey.Name
	labels[flux.KustomizeNamespaceLabel] = KustomizationKey.Namespace
	obj.SetLabels(labels)
	obj.SetUID(types.UID("uid-" + k.Word + "-" + obj.GetName()))
	return obj
}

// HelmRelease decodes a manifest, labels it as applied by the fixture
// Kustomization and reports it as upgraded: helm-controller has seen its one
// generation and it is Ready.
func HelmRelease(t testing.TB, manifest string) *helmv2.HelmRelease {
	t.Helper()
	var hr helmv2.HelmRelease
	if err := yaml.Unmarshal([]byte(manifest), &hr); err != nil {
		t.Fatalf("bad manifest: %v", err)
	}
	if hr.Namespace == "" {
		hr.Namespace = "default"
	}
	if hr.Labels == nil {
		hr.Labels = map[string]string{}
	}
	hr.Labels[flux.KustomizeNameLabel] = KustomizationKey.Name
	hr.Labels[flux.KustomizeNamespaceLabel] = KustomizationKey.Namespace
	hr.UID = types.UID("uid-hr-" + hr.Name)
	hr.Generation = 1
	hr.Status.ObservedGeneration = 1
	hr.Status.Conditions = []metav1.Condition{{
		Type: meta.ReadyCondition, Status: metav1.ConditionTrue, Reason: "UpgradeSucceeded", ObservedGeneration: 1,
	}}
	return &hr
}

// Chart decodes an OCIRepository manifest, labels it as applied by the
// fixture Kustomization and reports it as fetched: source-controller has
// seen its one generation, it is Ready and holds the tag it asks for.
func Chart(t testing.TB, manifest string) *sourcev1.OCIRepository {
	t.Helper()
	var o sourcev1.OCIRepository
	if err := yaml.Unmarshal([]byte(manifest), &o); err != nil {
		t.Fatalf("bad manifest: %v", err)
	}
	if o.Namespace == "" {
		o.Namespace = "default"
	}
	if o.Labels == nil {
		o.Labels = map[string]string{}
	}
	o.Labels[flux.KustomizeNameLabel] = KustomizationKey.Name
	o.Labels[flux.KustomizeNamespaceLabel] = KustomizationKey.Namespace
	o.UID = types.UID("uid-oci-" + o.Name)
	o.Generation = 1
	o.Status.ObservedGeneration = 1
	o.Status.Conditions = []metav1.Condition{{
		Type: meta.ReadyCondition, Status: metav1.ConditionTrue, Reason: "Succeeded", ObservedGeneration: 1,
	}}
	if ref := o.Spec.Reference; ref != nil && ref.Tag != "" {
		o.Status.Artifact = &meta.Artifact{Revision: ref.Tag + "@sha256:0000"}
	}
	return &o
}

// Instance decodes a FluxInstance manifest, labels it as applied by the
// fixture Kustomization and reports it as installed: the operator has seen
// its one generation, it is Ready and running is the Flux version applied
// (such as "v2.6.1").
func Instance(t testing.TB, manifest, running string) *unstructured.Unstructured {
	t.Helper()
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal([]byte(manifest), &u.Object); err != nil {
		t.Fatalf("bad manifest: %v", err)
	}
	if u.GetNamespace() == "" {
		u.SetNamespace("default")
	}
	labels := u.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[flux.KustomizeNameLabel] = KustomizationKey.Name
	labels[flux.KustomizeNamespaceLabel] = KustomizationKey.Namespace
	u.SetLabels(labels)
	u.SetUID(types.UID("uid-flux-" + u.GetName()))
	u.SetGeneration(1)
	status := map[string]any{
		"conditions": []any{map[string]any{
			"type": meta.ReadyCondition, "status": "True", "reason": "ReconciliationSucceeded", "observedGeneration": int64(1),
		}},
	}
	if running != "" {
		status["lastAppliedRevision"] = running + "@sha256:0000"
	}
	u.Object["status"] = status
	return u
}

// SyncChart plays Flux's part after a commit that changes an OCIRepository:
// the live object takes the manifest's annotations and spec, and
// source-controller fetches what it now asks for.
func SyncChart(t testing.TB, c client.Client, sha, manifest string) {
	t.Helper()
	ctx := context.Background()
	want := Chart(t, manifest)
	var live sourcev1.OCIRepository
	if err := c.Get(ctx, client.ObjectKeyFromObject(want), &live); err != nil {
		t.Fatal(err)
	}
	live.Annotations = want.Annotations
	live.Spec = want.Spec
	live.Status = want.Status
	if err := c.Update(ctx, &live); err != nil {
		t.Fatal(err)
	}
	Sync(t, c, sha)
}

// SyncInstance plays Flux's and the operator's part after a commit that
// changes a FluxInstance: the live object takes the manifest's annotations
// and spec, and the operator installs running.
func SyncInstance(t testing.TB, c client.Client, sha, manifest, running string) {
	t.Helper()
	ctx := context.Background()
	want := Instance(t, manifest, running)
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(flux.InstanceGVK)
	if err := c.Get(ctx, client.ObjectKeyFromObject(want), live); err != nil {
		t.Fatal(err)
	}
	live.SetAnnotations(want.GetAnnotations())
	live.Object["spec"] = want.Object["spec"]
	live.Object["status"] = want.Object["status"]
	if err := c.Update(ctx, live); err != nil {
		t.Fatal(err)
	}
	Sync(t, c, sha)
}

// Rendered decodes a Deployment manifest and labels it the way
// helm-controller labels what a HelmRelease's chart renders.
func Rendered(t testing.TB, hr *helmv2.HelmRelease, manifest string) *appsv1.Deployment {
	t.Helper()
	return RenderedObject(t, hr, manifest).(*appsv1.Deployment)
}

// RenderedObject is Rendered for a pod workload of any kind (see Object).
func RenderedObject(t testing.TB, hr *helmv2.HelmRelease, manifest string) client.Object {
	t.Helper()
	obj := Object(t, manifest)
	labels := obj.GetLabels()
	delete(labels, flux.KustomizeNameLabel)
	delete(labels, flux.KustomizeNamespaceLabel)
	labels[flux.HelmNameLabel] = hr.Name
	labels[flux.HelmNamespaceLabel] = hr.Namespace
	obj.SetLabels(labels)
	return obj
}

// Sync plays Flux's part after a commit: source-controller fetches sha,
// kustomize-controller applies it, and the live pod workload of the
// manifest's kind takes the annotations and pod spec of the manifest.
func Sync(t testing.TB, c client.Client, sha string, manifests ...string) {
	t.Helper()
	ctx := context.Background()

	var gr sourcev1.GitRepository
	if err := c.Get(ctx, GitRepositoryKey, &gr); err != nil {
		t.Fatal(err)
	}
	gr.Status.Artifact = &meta.Artifact{Revision: Revision(sha)}
	if err := c.Update(ctx, &gr); err != nil {
		t.Fatal(err)
	}
	for _, m := range manifests {
		want := Object(t, m)
		live := want.DeepCopyObject().(client.Object)
		if err := c.Get(ctx, client.ObjectKeyFromObject(want), live); err != nil {
			t.Fatal(err)
		}
		live.SetAnnotations(want.GetAnnotations())
		*flux.PodSpecOf(live) = *flux.PodSpecOf(want)
		if err := c.Update(ctx, live); err != nil {
			t.Fatal(err)
		}
	}
	var ks kustomizev1.Kustomization
	if err := c.Get(ctx, KustomizationKey, &ks); err != nil {
		t.Fatal(err)
	}
	ks.Status.LastAppliedRevision = Revision(sha)
	if err := c.Update(ctx, &ks); err != nil {
		t.Fatal(err)
	}
}

// SyncRelease plays Flux's part after a commit that changes a HelmRelease:
// source-controller fetches sha, kustomize-controller applies the manifest
// and helm-controller upgrades the release. The live HelmRelease takes the
// manifest's annotations and spec; rendering the chart is the caller's part
// (see Run).
func SyncRelease(t testing.TB, c client.Client, sha, manifest string) {
	t.Helper()
	ctx := context.Background()
	want := HelmRelease(t, manifest)
	var live helmv2.HelmRelease
	if err := c.Get(ctx, client.ObjectKeyFromObject(want), &live); err != nil {
		t.Fatal(err)
	}
	live.Annotations = want.Annotations
	live.Spec = want.Spec
	if err := c.Update(ctx, &live); err != nil {
		t.Fatal(err)
	}
	Sync(t, c, sha)
}

// Run makes a Deployment's container run an image, as a chart upgrade does.
func Run(t testing.TB, c client.Client, key types.NamespacedName, container, image string) {
	t.Helper()
	RunKind(t, c, flux.KindDeployment, key, container, image)
}

// RunKind is Run for a pod workload of the given kind.
func RunKind(t testing.TB, c client.Client, kind string, key types.NamespacedName, container, image string) {
	t.Helper()
	ctx := context.Background()
	obj := live(t, c, kind, key)
	spec := flux.PodSpecOf(obj)
	for i := range spec.Containers {
		if spec.Containers[i].Name == container {
			spec.Containers[i].Image = image
		}
	}
	if err := c.Update(ctx, obj); err != nil {
		t.Fatal(err)
	}
}

// live reads the pod workload of the given kind from the cluster.
func live(t testing.TB, c client.Client, kind string, key types.NamespacedName) client.Object {
	t.Helper()
	k, ok := flux.PodKindOf(kind)
	if !ok {
		t.Fatalf("%s is not a kind of pod workload", kind)
	}
	obj := k.New()
	if err := c.Get(context.Background(), key, obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

// RolledOut writes the status Kubernetes leaves on a pod workload once every
// pod it asks for runs its current template: what `kubectl rollout status`
// waits for. A CronJob has no such status and is left as it is.
func RolledOut(t testing.TB, c client.Client, kind string, key types.NamespacedName) {
	t.Helper()
	switch o := live(t, c, kind, key).(type) {
	case *appsv1.Deployment:
		n := int32(1)
		if o.Spec.Replicas != nil {
			n = *o.Spec.Replicas
		}
		o.Status = appsv1.DeploymentStatus{
			ObservedGeneration: o.Generation, Replicas: n, UpdatedReplicas: n, ReadyReplicas: n, AvailableReplicas: n,
			Conditions: []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable", LastUpdateTime: metav1.Now(),
			}},
		}
		writeStatus(t, c, o)
	case *appsv1.StatefulSet:
		n := int32(1)
		if o.Spec.Replicas != nil {
			n = *o.Spec.Replicas
		}
		o.Status = appsv1.StatefulSetStatus{
			ObservedGeneration: o.Generation, Replicas: n, ReadyReplicas: n, AvailableReplicas: n,
			CurrentReplicas: n, UpdatedReplicas: n,
			CurrentRevision: o.Name + "-1", UpdateRevision: o.Name + "-1",
		}
		writeStatus(t, c, o)
	case *appsv1.DaemonSet:
		o.Status = appsv1.DaemonSetStatus{
			ObservedGeneration: o.Generation, DesiredNumberScheduled: 1, CurrentNumberScheduled: 1,
			UpdatedNumberScheduled: 1, NumberReady: 1, NumberAvailable: 1,
		}
		writeStatus(t, c, o)
	}
}

func writeStatus(t testing.TB, c client.Client, obj client.Object) {
	t.Helper()
	if err := c.Status().Update(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
}

// Secret returns a secret in the GitRepository's namespace.
func Secret(name string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: GitRepositoryKey.Namespace, Name: name},
		Data:       map[string][]byte{},
	}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}
