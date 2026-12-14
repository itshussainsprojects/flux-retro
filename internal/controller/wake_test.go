package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kingdonb/flux-retro/internal/flux"
)

// Spec: CTL-18 — the automation that is already there is asked for a run
// when a workload it serves gets its marker.
func TestAutomationIsWoken(t *testing.T) {
	const first, second = "apps/first.yaml", "apps/second.yaml"
	const requested = "reconcile.fluxcd.io/requestedAt"
	// One workload is automated and one is tracked: the automation and both
	// policies exist, as on a cluster that has run for a while.
	settled := func(t *testing.T) *env {
		t.Helper()
		e := newEnv(t, map[string]string{
			first:  manifest("first", podinfoImage, automated),
			second: manifest("second", podinfoImage, tracked),
		})
		e.sync(first, second)
		e.reconcile() // commits the first workload's marker
		e.sync(first, second)
		e.reconcile()
		autos := e.automations()
		if len(autos) != 1 {
			t.Fatalf("automations = %+v", autos)
		}
		if at := autos[0].Annotations[requested]; at != "" {
			t.Fatalf("an automation that was only just created was asked for a run at %s", at)
		}
		if _, ok := e.policies()["second-app"]; !ok {
			t.Fatalf("policies = %v", e.policies())
		}
		return e
	}
	asked := func(e *env) string {
		e.t.Helper()
		autos := e.automations()
		if len(autos) != 1 {
			e.t.Fatalf("automations = %+v", autos)
		}
		return autos[0].Annotations[requested]
	}

	t.Run("CTL-18 a new automation is not asked: it runs when it is created", func(t *testing.T) {
		settled(t)
	})

	t.Run("CTL-18 asked once when a tracked workload is automated from the dashboard", func(t *testing.T) {
		e := settled(t)
		// The dashboard's commit: the annotation and the marker together.
		marker := ` # {"$imagepolicy": "default:second-app"}`
		e.push(map[string]string{second: manifest("second", podinfoImage+marker, automated)})
		e.sync(first, second)
		commits := e.remote.Commits()
		e.reconcile()
		if e.remote.Commits() != commits {
			t.Fatal("the controller committed a marker that was there")
		}
		at := asked(e)
		if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
			t.Fatalf("requestedAt = %q: the automation was not asked for a run", at)
		}

		// Not on every reconcile.
		e.reconcile()
		if e.writes != 0 || asked(e) != at {
			t.Fatalf("asked again: %d writes, requestedAt %s -> %s", e.writes, at, asked(e))
		}
	})

	t.Run("CTL-18 asked when the annotation was pushed by hand and the controller wrote the marker", func(t *testing.T) {
		e := settled(t)
		e.push(map[string]string{second: manifest("second", podinfoImage, automated)})
		e.sync(first, second)
		e.reconcile()
		if !strings.Contains(e.remote.File(second), "$imagepolicy") {
			t.Fatalf("no marker:\n%s", e.remote.File(second))
		}
		at := asked(e)
		if at == "" {
			t.Fatal("the automation was not asked for a run")
		}
		e.sync(first, second)
		e.reconcile()
		if asked(e) != at {
			t.Fatal("asked again when the commit was applied")
		}
	})

	t.Run("CTL-18 failing to ask does not fail the reconcile", func(t *testing.T) {
		e := settled(t)
		e.push(map[string]string{second: manifest("second", podinfoImage, automated)})
		e.sync(first, second)
		inner := e.c
		e.r.Client = interceptor.NewClient(inner.(client.WithWatch), interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, ok := obj.(*autov1.ImageUpdateAutomation); ok {
					return context.DeadlineExceeded
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		e.reconcile() // fails the test if Reconcile returns an error
		if asked(e) != "" || e.policies()["second-app"].Annotations[P+"marked"] != "true" {
			t.Fatalf("requestedAt = %q, policy = %v", asked(e), e.policies()["second-app"].Annotations)
		}
	})
}

// Spec: CTL-18.
func TestRequestRunKeepsTheSpec(t *testing.T) {
	e := newEnv(t, map[string]string{"apps/first.yaml": manifest("first", podinfoImage, automated)})
	e.sync("apps/first.yaml")
	e.reconcile()
	auto := e.automations()[0]
	if err := flux.RequestRun(context.Background(), e.c, client.ObjectKeyFromObject(&auto)); err != nil {
		t.Fatal(err)
	}
	got := e.automations()[0]
	if got.Annotations["reconcile.fluxcd.io/requestedAt"] == "" || got.Spec.GitSpec == nil || got.Spec.GitSpec.Push.Branch != "main" {
		t.Fatalf("automation = %+v", got)
	}
	if err := flux.RequestRun(context.Background(), e.c, client.ObjectKey{Namespace: "default", Name: "none"}); err == nil {
		t.Fatal("an automation that does not exist was asked")
	}
}
