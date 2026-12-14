package web

import (
	"net/http"
	"reflect"
	"testing"

	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Spec: WEB-16 — the plan says what the change will set running.
func TestDryRunRollout(t *testing.T) {
	// selecting replaces a policy of default/behind with one that selects
	// with the given range and reports latest.
	selecting := func(t *testing.T, e *env, name, semver, latest string) {
		t.Helper()
		p := policy(name, "podinfo", latest, ready(metav1.ConditionTrue, "Succeeded", ""))
		p.Spec.Policy.SemVer = &imagev1.SemVerPolicy{Range: semver}
		if err := e.c.Delete(t.Context(), policy(name, "podinfo", "", nil)); err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		if err := e.c.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	plan := func(t *testing.T, e *env, method, path string, body any) []Rollout {
		t.Helper()
		r := e.do(method, path+"?dryRun=true", "jane", body)
		if r.status != http.StatusOK {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		var got struct{ Plans []Plan }
		decodeInto(t, r, &got)
		if len(got.Plans) != 1 || got.Plans[0].Rollout == nil {
			t.Fatalf("plans = %+v", got.Plans)
		}
		return got.Plans[0].Rollout
	}
	const podinfo = "ghcr.io/stefanprodan/podinfo"
	automated := func(policy, to string) []Rollout {
		return []Rollout{{Workload: "default/behind", Container: "app", Image: podinfo, From: "6.5.0", To: to, By: ByAutomation, Policy: policy}}
	}

	t.Run("WEB-16 a tag change rolls out the tag, by the commit", func(t *testing.T) {
		e := newEnv(t)
		got := plan(t, e, "POST", image("behind"), map[string]string{"container": "app", "tag": "6.7.1"})
		want := []Rollout{{Workload: "default/behind", Container: "app", Image: podinfo, From: "6.5.0", To: "6.7.1", By: ByCommit}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("rollout = %+v", got)
		}
		got = plan(t, e, "POST", image("behind"), map[string]string{"container": "app", "tag": "6.4.0"})
		if len(got) != 1 || got[0].To != "6.4.0" || !got[0].Older {
			t.Fatalf("going back: rollout = %+v", got)
		}
	})
	t.Run("WEB-16 automating rolls out what the container's policy already selects", func(t *testing.T) {
		e := newEnv(t)
		selecting(t, e, "behind-app", "^6.0.0", "6.7.1")
		got := plan(t, e, "PUT", auto("behind"), map[string]any{"automated": true})
		if !reflect.DeepEqual(got, automated("semver:^6.0.0", "6.7.1")) {
			t.Fatalf("rollout = %+v", got)
		}
	})
	t.Run("WEB-16 FLX-17 a policy opened to every version is answered by the policy that looks past", func(t *testing.T) {
		e := newEnv(t)
		selecting(t, e, "behind-app", "^6.0.0", "6.7.1")
		selecting(t, e, "behind-app.newest", "*", "7.0.0")
		got := plan(t, e, "PUT", auto("behind"), map[string]any{"automated": true, "policy": "semver:*"})
		if !reflect.DeepEqual(got, automated("semver:*", "7.0.0")) {
			t.Fatalf("rollout = %+v", got)
		}
	})
	t.Run("WEB-16 a policy nothing selects with yet has no version", func(t *testing.T) {
		e := newEnv(t)
		selecting(t, e, "behind-app", "^6.0.0", "6.7.1")
		got := plan(t, e, "PUT", auto("behind"), map[string]any{"automated": true, "policy": "semver:~6.5"})
		if !reflect.DeepEqual(got, automated("semver:~6.5", "")) {
			t.Fatalf("rollout = %+v", got)
		}
	})
	t.Run("WEB-16 a policy Flux has not evaluated since it changed has no version", func(t *testing.T) {
		e := newEnv(t)
		if err := e.c.Delete(t.Context(), policy("behind-app", "podinfo", "", nil)); err != nil {
			t.Fatal(err)
		}
		// The range is new; the status is still that of the range before it.
		p := policy("behind-app", "podinfo", "6.7.1", ready(metav1.ConditionTrue, "Succeeded", ""))
		p.Spec.Policy.SemVer = &imagev1.SemVerPolicy{Range: "~6.5"}
		p.Generation, p.Status.ObservedGeneration = 2, 1
		if err := e.c.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		got := plan(t, e, "PUT", auto("behind"), map[string]any{"automated": true, "policy": "semver:~6.5"})
		if !reflect.DeepEqual(got, automated("semver:~6.5", "")) {
			t.Fatalf("rollout = %+v", got)
		}
		if err := e.c.Delete(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		p.ResourceVersion, p.Status.ObservedGeneration = "", 2
		if err := e.c.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		got = plan(t, e, "PUT", auto("behind"), map[string]any{"automated": true, "policy": "semver:~6.5"})
		if !reflect.DeepEqual(got, automated("semver:~6.5", "6.7.1")) {
			t.Fatalf("once evaluated: rollout = %+v", got)
		}
	})
	t.Run("WEB-16 automation that goes back to an older version says so", func(t *testing.T) {
		e := newEnv(t)
		selecting(t, e, "behind-app", "^6.0.0", "6.4.2")
		got := plan(t, e, "PUT", auto("behind"), map[string]any{"automated": true})
		want := automated("semver:^6.0.0", "6.4.2")
		want[0].Older = true
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("rollout = %+v", got)
		}
	})
	t.Run("WEB-16 what sets nothing running rolls out nothing", func(t *testing.T) {
		e := newEnv(t)
		selecting(t, e, "behind-app", "^6.0.0", "6.7.1")
		for _, c := range []struct {
			method, path string
			body         any
		}{
			{"PUT", auto("behind"), map[string]any{"automated": false, "policy": "semver:~6.5"}},
			{"PUT", lock("behind"), map[string]any{"locked": true}},
			{"PUT", lock("auto"), map[string]any{"locked": true}},
			{"DELETE", auto("auto"), nil},
		} {
			if got := plan(t, e, c.method, c.path, c.body); len(got) != 0 {
				t.Errorf("%s %s: rollout = %+v", c.method, c.path, got)
			}
		}
	})
}
