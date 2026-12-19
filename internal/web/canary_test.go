package web

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

// Spec: WEB-24 — a ready target at zero is not evidence of Flagger promotion.
func TestCanaryRollout(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	targetKey := types.NamespacedName{Namespace: "default", Name: "example"}
	manager := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "flagger.app/v1beta1", "kind": "Canary",
		"metadata": map[string]any{"name": "different-canary-name", "namespace": "default"},
		"spec":     map[string]any{"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": targetKey.Name}},
		"status":   map[string]any{"phase": "Progressing", "canaryWeight": int64(20), "iterations": int64(2)},
	}}
	makeDeployment := func(name, app, sidecar string, want, available int32) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: targetKey.Namespace, Name: name},
			Spec: appsv1.DeploymentSpec{Replicas: ptr.To(want), Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: app}, {Name: "sidecar", Image: sidecar}}},
			}},
			Status: appsv1.DeploymentStatus{Replicas: available, UpdatedReplicas: available, AvailableReplicas: available},
		}
	}
	fresh := func() (*Server, client.Client, *trail, *appsv1.Deployment, *appsv1.Deployment, *unstructured.Unstructured, *Workload) {
		t.Helper()
		target := makeDeployment("example", "registry.example/app:2.0", "registry.example/unused:2.1", 0, 0)
		primary := makeDeployment("example-primary", "registry.example/app:1.0", "registry.example/unused:1.0", 1, 1)
		canary := manager.DeepCopy()
		scheme := fluxtest.Scheme()
		scheme.AddKnownTypeWithName(canary.GroupVersionKind(), &unstructured.Unstructured{})
		scheme.AddKnownTypeWithName(canaryListGVK, &unstructured.UnstructuredList{})
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(target, primary, canary).Build()
		server := &Server{Reader: c, APIReader: c}
		tr := &trail{
			Trail:        Trail{Start: now, Steps: []TrailStep{{ID: StepRollout, Start: now}}},
			done:         func(row Workload) bool { return row.Containers[0].Tag == "2.0" },
			changedLines: []string{"app"},
		}
		row := &Workload{Namespace: targetKey.Namespace, Name: targetKey.Name, Kind: "Deployment", Containers: []Container{{Name: "app", Tag: "2.0"}}}
		return server, c, tr, target, primary, canary, row
	}

	t.Run("holds during analysis and checks real availability after skipAnalysis marks Succeeded", func(t *testing.T) {
		s, c, tr, _, primary, canary, row := fresh()
		s.advance(ctx, tr, row, now.Add(12*time.Minute))
		if tr.End != nil || !strings.Contains(tr.Steps[0].Detail, "canary weight 20") || len(tr.Steps[0].Steps) != 2 {
			t.Fatalf("wanted a waiting primary past the usual timeout: %#v", tr.Trail)
		}
		primary.Spec.Template.Spec.Containers[0].Image = "registry.example/app:2.0"
		if err := c.Update(ctx, primary); err != nil {
			t.Fatal(err)
		}
		primary.Status.AvailableReplicas = 0
		if err := c.Status().Update(ctx, primary); err != nil {
			t.Fatal(err)
		}
		if err := unstructured.SetNestedField(canary.Object, true, "spec", "skipAnalysis"); err != nil {
			t.Fatal(err)
		}
		if err := unstructured.SetNestedField(canary.Object, "Succeeded", "status", "phase"); err != nil {
			t.Fatal(err)
		}
		if err := c.Update(ctx, canary); err != nil {
			t.Fatal(err)
		}
		s.advance(ctx, tr, row, now.Add(12*time.Minute+time.Second))
		if tr.End != nil {
			t.Fatalf("said %q before the primary replica became available", tr.Outcome)
		}
		primary.Status.AvailableReplicas = 1
		if err := c.Status().Update(ctx, primary); err != nil {
			t.Fatal(err)
		}
		s.advance(ctx, tr, row, now.Add(12*time.Minute+2*time.Second))
		if tr.Outcome != TrailLive {
			t.Fatalf("expected the requested image on the available primary; got %q", tr.Outcome)
		}
	})

	t.Run("reports superseded when a newer target replaces the requested image", func(t *testing.T) {
		s, c, tr, target, _, _, row := fresh()
		s.advance(ctx, tr, row, now.Add(time.Second))
		target.Spec.Template.Spec.Containers[0].Image = "registry.example/app:3.0"
		if err := c.Update(ctx, target); err != nil {
			t.Fatal(err)
		}
		row.Containers[0].Tag = "3.0"
		s.advance(ctx, tr, row, now.Add(2*time.Second))
		if tr.Outcome != TrailSuperseded {
			t.Fatalf("wanted superseded, got %q", tr.Outcome)
		}
	})

	t.Run("ignores a stale Failed then reports a new failed promotion", func(t *testing.T) {
		s, c, tr, _, _, canary, row := fresh()
		state := func(phase string, weight int64) {
			t.Helper()
			st, _, _ := unstructured.NestedMap(canary.Object, "status")
			st["phase"], st["canaryWeight"] = phase, weight
			st["message"] = "new rollout did not meet its checks"
			if err := unstructured.SetNestedMap(canary.Object, st, "status"); err != nil {
				t.Fatal(err)
			}
			if err := c.Update(ctx, canary); err != nil {
				t.Fatal(err)
			}
		}
		state("Failed", 0)
		s.advance(ctx, tr, row, now.Add(time.Second))
		if err := unstructured.SetNestedField(canary.Object, now.Add(2*time.Second).Format(time.RFC3339), "status", "lastTransitionTime"); err != nil {
			t.Fatal(err)
		}
		if err := c.Update(ctx, canary); err != nil {
			t.Fatal(err)
		}
		s.advance(ctx, tr, row, now.Add(2*time.Second))
		if tr.End != nil {
			t.Fatalf("stale Failed ended the trail: %q", tr.Outcome)
		}
		state("WaitingPromotion", 30)
		s.advance(ctx, tr, row, now.Add(15*time.Minute))
		if tr.End != nil || !strings.Contains(tr.Steps[0].Detail, "held by a Flagger gate") {
			t.Fatalf("waiting promotion was not kept open: %#v", tr.Trail)
		}
		state("Failed", 100)
		s.advance(ctx, tr, row, now.Add(15*time.Minute+time.Second))
		if tr.Outcome != TrailFailed || !strings.Contains(tr.Steps[0].Detail, "traffic remains on the canary") {
			t.Fatalf("the actual failed promotion was not surfaced: %#v", tr.Trail)
		}
	})

	t.Run("manual rollback to already promoted revision ends without waiting for phase", func(t *testing.T) {
		s, c, tr, _, primary, _, row := fresh()
		primary.Spec.Template.Spec.Containers[0].Image = "registry.example/app:2.0"
		if err := c.Update(ctx, primary); err != nil {
			t.Fatal(err)
		}
		s.advance(ctx, tr, row, now.Add(time.Second))
		if tr.Outcome != TrailLive {
			t.Fatalf("wanted immediate completion for serving primary, saw %q", tr.Outcome)
		}
	})
}

func TestCanaryFailureText(t *testing.T) {
	for _, tc := range []struct {
		name   string
		weight *int64
		text   string
	}{
		{"unknown is not asserted", nil, "Flagger failed;"},
		{"rolled back", ptr.To(int64(0)), "Flagger rolled back;"},
		{"partial is not all traffic", ptr.To(int64(30)), "reported canary weight 30"},
		{"full traffic stays on unhealthy primary's replacement", ptr.To(int64(100)), "traffic remains on the canary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			actual := (canaryStatus{weight: tc.weight, message: "condition details"}).failure()
			if !strings.Contains(actual, tc.text) || !strings.HasSuffix(actual, ": condition details") ||
				tc.weight != nil && *tc.weight != 100 && strings.Contains(actual, "traffic remains on the canary") {
				t.Fatalf("unexpected failure detail: %q", actual)
			}
		})
	}
}

// Spec: WEB-24 — a DaemonSet target uses the same primary readiness gate.
func TestCanaryDaemonSet(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	targetKey := types.NamespacedName{Namespace: "default", Name: "node-agent"}
	daemonSet := func(name, tag string, desired, available int32) *appsv1.DaemonSet {
		return &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: targetKey.Namespace},
			Spec:       appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "registry.example/agent:" + tag}}}}},
			Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: desired, UpdatedNumberScheduled: desired, NumberAvailable: available},
		}
	}
	target := daemonSet(targetKey.Name, "2.0", 0, 0)
	primary := daemonSet(targetKey.Name+"-primary", "2.0", 3, 2)
	canary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "flagger.app/v1beta1", "kind": "Canary",
		"metadata": map[string]any{"name": "different-source", "namespace": targetKey.Namespace},
		"spec":     map[string]any{"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet", "name": targetKey.Name}},
		"status":   map[string]any{"phase": "Succeeded"},
	}}
	scheme := fluxtest.Scheme()
	scheme.AddKnownTypeWithName(canary.GroupVersionKind(), &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(canaryListGVK, &unstructured.UnstructuredList{})
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(target, primary, canary).Build()
	s := &Server{Reader: c, APIReader: c}
	tr := &trail{Trail: Trail{Start: now, Steps: []TrailStep{{ID: StepRollout, Start: now}}},
		done: func(row Workload) bool { return row.Containers[0].Tag == "2.0" }, changedLines: []string{"agent"}}
	row := &Workload{Namespace: targetKey.Namespace, Name: targetKey.Name, Kind: "DaemonSet", Containers: []Container{{Name: "agent", Tag: "2.0"}}}
	s.advance(ctx, tr, row, now.Add(time.Second))
	if tr.End != nil {
		t.Fatalf("only two of three primary pods were available, got %q", tr.Outcome)
	}
	primary.Status.NumberAvailable = 3
	if err := c.Status().Update(ctx, primary); err != nil {
		t.Fatal(err)
	}
	s.advance(ctx, tr, row, now.Add(2*time.Second))
	if tr.Outcome != TrailLive {
		t.Fatalf("all requested primary pods available, got %q", tr.Outcome)
	}
}
