package web

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Spec: WEB-3 — a later version than the policy selects is reported.
func TestNewestVersion(t *testing.T) {
	newest := func(t *testing.T, tag string) Container {
		t.Helper()
		e := newEnv(t)
		if tag != "" {
			past := policy("behind-app.newest", "podinfo", tag, ready(metav1.ConditionTrue, "Succeeded", ""))
			if err := e.c.Create(t.Context(), past); err != nil {
				t.Fatal(err)
			}
		}
		return e.workloads("jane")["default/behind"].Containers[0]
	}

	t.Run("WEB-3 a later version outside the range is the newest, and the first candidate", func(t *testing.T) {
		c := newest(t, "7.0.0")
		if c.Latest != "6.7.1" || c.Newest != "7.0.0" || c.Status != StatusUpdateAvailable {
			t.Fatalf("container = %+v", c)
		}
		if len(c.Candidates) != 4 || c.Candidates[0] != "7.0.0" || c.Candidates[1] != "6.7.1" {
			t.Fatalf("candidates = %v", c.Candidates)
		}
	})
	t.Run("WEB-3 nothing is reported when the range already selects the newest", func(t *testing.T) {
		for _, tag := range []string{"", "6.7.1", "6.7.0"} {
			if c := newest(t, tag); c.Newest != "" || len(c.Candidates) != 3 {
				t.Errorf("second policy at %q: newest = %q, candidates = %v", tag, c.Newest, c.Candidates)
			}
		}
	})
	t.Run("WEB-3 a policy that selects nothing still reports what there is", func(t *testing.T) {
		e := newEnv(t)
		past := policy("fresh-app.newest", "busybox", "1.37", ready(metav1.ConditionTrue, "Succeeded", ""))
		if err := e.c.Create(t.Context(), past); err != nil {
			t.Fatal(err)
		}
		if c := e.workloads("jane")["default/fresh"].Containers[0]; c.Latest != "" || c.Newest != "1.37" {
			t.Fatalf("container = %+v", c)
		}
	})
}

// Spec: WEB-3 — a scan the registry refused is told apart from other
// failures.
func TestNeedsCredentials(t *testing.T) {
	e := newEnv(t)
	c := e.workloads("jane")["default/broken"].Containers[0]
	if c.Status != StatusError || !c.NeedsCredentials || c.Message != "401 Unauthorized" {
		t.Fatalf("container = %+v", c)
	}

	for message, want := range map[string]bool{
		"GET https://ghcr.io/v2/org/app/tags/list: UNAUTHORIZED: authentication required": true,
		"GET https://registry.example.com/v2/: DENIED: access denied":                     true,
		"unexpected status code 403 Forbidden":                                            true,
		"dial tcp: lookup registry.example.com: no such host":                             false,
		"context deadline exceeded":                                                       false,
	} {
		got := refused(ready(metav1.ConditionFalse, "ReadOperationFailed", message))
		if got != want {
			t.Errorf("refused(%q) = %v, want %v", message, got, want)
		}
	}
	if !refused(ready(metav1.ConditionFalse, "AuthenticationFailed", "secret not found")) {
		t.Error("AuthenticationFailed is not a refusal")
	}
	if refused(nil) {
		t.Error("no condition is a refusal")
	}
}
