package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

// Spec: WEB-24 — the same HTTP workload row must stay open until the serving
// Flagger primary takes the requested image, even when Flux applied the commit.
func TestCanaryTrailEndpoint(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.now = e.now.Add(time.Minute).Truncate(time.Second)
	base := e.now
	var target appsv1.Deployment
	if err := e.c.Get(ctx, types.NamespacedName{Namespace: "default", Name: "behind"}, &target); err != nil {
		t.Fatal(err)
	}
	target.Spec.Replicas = ptr.To(int32(0))
	if err := e.c.Update(ctx, &target); err != nil {
		t.Fatal(err)
	}
	primary := fluxtest.Deployment(t, manifest("behind-primary", "default", "ghcr.io/stefanprodan/podinfo:6.5.0"))
	if err := e.c.Create(ctx, primary); err != nil {
		t.Fatal(err)
	}
	e.rolled("behind-primary", base.Add(-time.Minute))
	gv := schema.GroupVersion{Group: "flagger.app", Version: "v1beta1"}
	e.c.Scheme().AddKnownTypeWithName(gv.WithKind("Canary"), &unstructured.Unstructured{})
	e.c.Scheme().AddKnownTypeWithName(gv.WithKind("CanaryList"), &unstructured.UnstructuredList{})
	canary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": gv.String(), "kind": "Canary",
		"metadata": map[string]any{"namespace": "default", "name": "behind-canary"},
		"spec":     map[string]any{"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "behind"}},
		"status":   map[string]any{"phase": "WaitingPromotion", "canaryWeight": int64(50)},
	}}
	if err := e.c.Create(ctx, canary); err != nil {
		t.Fatal(err)
	}
	if r := e.do("POST", image("behind"), "jane", map[string]any{"container": "app", "tag": "6.7.1"}); r.status != http.StatusAccepted {
		t.Fatalf("status = %d: %s", r.status, r.body)
	}
	sha := e.remote.SHA()
	e.fetched(sha, sec(base, 1))
	e.live("apps/behind.yaml")
	e.applied("apps", sha, sec(base, 2))
	tr := e.trailOf("behind", sec(base, 3))
	if tr == nil || tr.End != nil || !strings.Contains(shape(tr), "rollout") {
		t.Fatalf("target reached the requested tag, but old primary still serves it: got %s", shape(tr))
	}
	tr = e.trailOf("behind", base.Add(12*time.Minute))
	if tr == nil || tr.End != nil {
		t.Fatal("waiting promotion should still be open after the ordinary timeout")
	}

	if err := e.c.Get(ctx, types.NamespacedName{Namespace: "default", Name: "behind-primary"}, primary); err != nil {
		t.Fatal(err)
	}
	primary.Spec.Template.Spec.Containers[0].Image = "ghcr.io/stefanprodan/podinfo:6.7.1"
	if err := e.c.Update(ctx, primary); err != nil {
		t.Fatal(err)
	}
	e.rolled("behind-primary", base.Add(12*time.Minute+time.Second))
	tr = e.trailOf("behind", base.Add(12*time.Minute+2*time.Second))
	if tr.Outcome != "live" || tr.End == nil {
		t.Fatalf("serving primary had the requested tag but outcome = %q; %s", tr.Outcome, shape(tr))
	}
}
