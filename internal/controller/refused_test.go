package controller

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kingdonb/flux-retro/internal/gitops"
)

// Spec: CTL-19 GIT-21 — a commit the Git host refuses for the branch is a
// refusal, not a host that is down.
func TestRefusedCommitIsHeldBack(t *testing.T) {
	const file = "apps/podinfo.yaml"
	rule := []string{"GH013: Repository rule violations found for refs/heads/main.", "- Changes must be made through a pull request."}
	refused := func(t *testing.T) *env {
		t.Helper()
		e := newEnv(t, map[string]string{file: manifest("podinfo", podinfoImage, automated)})
		e.sync(file)
		e.remote.Protect(rule...)
		now := time.Now()
		e.r.now = func() time.Time { return now }
		t.Cleanup(func() { e.r.now = nil })

		before := e.remote.SHA()
		res := e.reconcile()
		got := e.status("podinfo").Reasons
		if len(got) != 1 || got[0].Reason != ReasonPushRefused || got[0].Waiting {
			t.Fatalf("reasons = %+v, want one %s", got, ReasonPushRefused)
		}
		for _, want := range []string{"Changes must be made through a pull request", "branch main", "remove that rule"} {
			if !strings.Contains(got[0].Message, want) {
				t.Errorf("message lacks %q: %s", want, got[0].Message)
			}
		}
		if res.RequeueAfter != refusedRetry {
			t.Fatalf("RequeueAfter = %v, want %v", res.RequeueAfter, refusedRetry)
		}
		if e.remote.SHA() != before {
			t.Fatal("the branch moved")
		}
		if !slices.ContainsFunc(e.events.events, func(ev event) bool { return ev.warning && ev.reason == ReasonPushRefused }) {
			t.Errorf("events = %+v, want a warning %s", e.events.events, ReasonPushRefused)
		}
		// Setup reads this record (WEB-23): the writer is shared.
		ref := gitops.RepoRef{URL: e.remote.URL(), Branch: "main"}
		if was, ok := e.r.Writer.Repos.Refused(ref); !ok || !strings.Contains(was.Reason, "pull request") {
			t.Fatalf("the writer remembers %+v, %v", was, ok)
		}
		return e
	}
	marked := func(e *env) bool { return strings.Contains(e.remote.File(file), "$imagepolicy") }

	t.Run("CTL-19 not pushed again until the slow interval has passed", func(t *testing.T) {
		e := refused(t)
		// The rule is gone, but nothing in the cluster says so.
		e.remote.Unprotect()
		start := e.r.now()
		e.r.now = func() time.Time { return start.Add(4 * time.Minute) }
		res := e.reconcile()
		if marked(e) {
			t.Fatal("the refused commit was pushed again before the interval had passed")
		}
		if got := e.reasons("podinfo"); !slices.Equal(got, []string{ReasonPushRefused}) {
			t.Fatalf("reasons = %v", got)
		}
		if res.RequeueAfter != 6*time.Minute {
			t.Fatalf("RequeueAfter = %v, want what is left of the interval", res.RequeueAfter)
		}
		if len(e.events.events) != 0 {
			t.Errorf("the same refusal was recorded again: %+v", e.events.events)
		}

		e.r.now = func() time.Time { return start.Add(refusedRetry) }
		res = e.reconcile()
		if !marked(e) {
			t.Fatalf("not tried again after the interval:\n%s", e.remote.File(file))
		}
		if got := e.reasons("podinfo"); slices.Contains(got, ReasonPushRefused) || res.RequeueAfter == refusedRetry {
			t.Fatalf("reasons = %v, RequeueAfter = %v", got, res.RequeueAfter)
		}
		ref := gitops.RepoRef{URL: e.remote.URL(), Branch: "main"}
		if _, ok := e.r.Writer.Repos.Refused(ref); ok {
			t.Error("GIT-21: the refusal is still remembered after a push went through")
		}
	})

	t.Run("CTL-19 refused again, held again", func(t *testing.T) {
		e := refused(t)
		start := e.r.now()
		e.r.now = func() time.Time { return start.Add(refusedRetry) }
		res := e.reconcile()
		if marked(e) || res.RequeueAfter != refusedRetry || !slices.Equal(e.reasons("podinfo"), []string{ReasonPushRefused}) {
			t.Fatalf("RequeueAfter = %v, reasons = %v", res.RequeueAfter, e.reasons("podinfo"))
		}
	})

	t.Run("CTL-19 tried at once when Flux has applied another revision", func(t *testing.T) {
		e := refused(t)
		e.remote.Unprotect()
		e.push(map[string]string{"apps/other.yaml": manifest("other", podinfoImage)})
		e.sync(file)
		e.reconcile()
		if !marked(e) {
			t.Fatalf("a new revision did not bring the commit back:\n%s", e.remote.File(file))
		}
	})
}
