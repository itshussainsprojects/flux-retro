package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
)

func lock(name string) string { return "/api/v1/workloads/default/" + name + "/lock" }

func decodeInto(t *testing.T, r response, v any) {
	t.Helper()
	if err := json.Unmarshal(r.body, v); err != nil {
		t.Fatalf("not JSON (%d): %s", r.status, r.body)
	}
}

func TestLock(t *testing.T) {
	e := newEnv(t)
	const file = "apps/auto.yaml"

	t.Run("WEB-11 GIT-15 locking commits the lock and removes the marker", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("PUT", lock("auto"), "jane", map[string]any{"locked": true, "message": "release freeze"})
		if r.status != http.StatusAccepted || e.remote.Commits() != n+1 {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		got := e.remote.File(file)
		for _, want := range []string{`locked: "true"`, `locked_user: "jane@example.com"`, `locked_msg: "release freeze"`, `automated: "true"`} {
			if !strings.Contains(got, P+want) {
				t.Errorf("missing %s in:\n%s", want, got)
			}
		}
		if strings.Contains(got, "$imagepolicy") {
			t.Fatalf("the marker survived:\n%s", got)
		}
		head := e.remote.Head()
		if !strings.Contains(head.Message, "flux-retro: lock default/auto\n") || !strings.Contains(head.Message, "Reason: release freeze") || head.Author.Name != "Jane" {
			t.Errorf("message = %q by %s", head.Message, head.Author.Name)
		}
		if w := e.workloads("jane")["default/auto"]; w.Pending == nil || w.Pending.Action != "lock" || w.Locked {
			t.Fatalf("before sync: pending = %+v, locked = %v", w.Pending, w.Locked)
		}
	})
	t.Run("WEB-2 WEB-3 a locked workload says who and why, and is not shown as automated", func(t *testing.T) {
		e.sync(file)
		w := e.workloads("bob")["default/auto"]
		if !w.Locked || w.LockedBy != "jane@example.com" || w.LockedMsg != "release freeze" || w.Pending != nil || !w.Automated {
			t.Fatalf("workload = %+v", w)
		}
		if w.Containers[0].Status != StatusUpdateAvailable {
			t.Fatalf("status = %s", w.Containers[0].Status)
		}
	})
	t.Run("WEB-6 a tag change is refused while locked", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("POST", image("auto"), "jane", map[string]string{"container": "app", "tag": "1.2.0"})
		if r.status != http.StatusConflict || r.errorCode(t) != "Locked" || e.remote.Commits() != n {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})
	t.Run("WEB-11 unlocking an automated workload restores the marker", func(t *testing.T) {
		r := e.do("PUT", lock("auto"), "jane", map[string]any{"locked": false})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got := e.remote.File(file); got != files[file] {
			t.Fatalf("lock then unlock is not the identity:\n%s", got)
		}
		e.sync(file)
		if w := e.workloads("jane")["default/auto"]; w.Locked || w.Containers[0].Status != StatusAutomated {
			t.Fatalf("workload = %+v", w)
		}
	})
	t.Run("WEB-11 an untracked workload can be locked too", func(t *testing.T) {
		r := e.do("PUT", lock("plain"), "jane", map[string]any{"locked": true})
		if r.status != http.StatusAccepted || strings.Contains(e.remote.File("apps/plain.yaml"), "locked_msg") {
			t.Fatalf("status = %d: %s\n%s", r.status, r.body, e.remote.File("apps/plain.yaml"))
		}
		e.sync("apps/plain.yaml")
		if w := e.workloads("jane")["default/plain"]; !w.Locked || w.Tracked {
			t.Fatalf("workload = %+v", w)
		}
	})
	t.Run("WEB-11 WEB-7 AUTHZ-2 validation", func(t *testing.T) {
		n := e.remote.Commits()
		cases := []struct {
			user string
			body any
			want int
		}{
			{"jane", map[string]any{}, http.StatusBadRequest},
			{"jane", map[string]any{"locked": true, "message": "two\nlines"}, http.StatusBadRequest},
			{"jane", map[string]any{"locked": true, "message": strings.Repeat("x", 201)}, http.StatusBadRequest},
			{"bob", map[string]any{"locked": true}, http.StatusForbidden},
		}
		for _, c := range cases {
			if r := e.do("PUT", lock("behind"), c.user, c.body); r.status != c.want {
				t.Errorf("%s %v: status = %d: %s", c.user, c.body, r.status, r.body)
			}
		}
		if e.remote.Commits() != n {
			t.Fatal("a refused request committed")
		}
	})
}

func TestDryRun(t *testing.T) {
	e := newEnv(t)
	type plans struct {
		DryRun  bool
		Changed bool
		Plans   []Plan
	}

	t.Run("WEB-12 GIT-13 the plan shows what would be committed, and commits nothing", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("POST", image("behind")+"?dryRun=true", "jane", map[string]string{"container": "app", "tag": "6.7.1"})
		if r.status != http.StatusOK {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		var got plans
		decodeInto(t, r, &got)
		if !got.DryRun || !got.Changed || len(got.Plans) != 1 {
			t.Fatalf("got %+v", got)
		}
		p := got.Plans[0]
		if p.Repository != e.remote.URL() || p.Branch != "main" || p.Head != e.remote.SHA() ||
			p.Subject != "flux-retro: update default/behind app to 6.7.1" || p.Author.Name != "Jane" || p.Author.Email != "jane@example.com" {
			t.Fatalf("plan = %+v", p)
		}
		if len(p.Workloads) != 1 || p.Workloads[0] != "default/behind" || !strings.Contains(p.Message, "Requested-by: Jane") {
			t.Fatalf("plan = %+v", p)
		}
		want := []gitops.DiffLine{
			{Op: "-", Line: 14, Text: "          image: ghcr.io/stefanprodan/podinfo:6.5.0"},
			{Op: "+", Line: 14, Text: "          image: ghcr.io/stefanprodan/podinfo:6.7.1"},
		}
		if len(p.Files) != 1 || p.Files[0].Path != "apps/behind.yaml" || len(p.Files[0].Lines) != 2 ||
			p.Files[0].Lines[0] != want[0] || p.Files[0].Lines[1] != want[1] {
			t.Fatalf("files = %+v", p.Files)
		}
		if e.remote.Commits() != n || e.workloads("jane")["default/behind"].Pending != nil {
			t.Fatal("the dry run committed or left a pending change")
		}
	})
	t.Run("WEB-12 automation and lock can be planned too", func(t *testing.T) {
		for _, c := range []struct {
			method, path string
			body         any
			lines        int
		}{
			{"PUT", auto("behind") + "?dryRun=true", map[string]any{"automated": true}, 4},
			{"PUT", lock("behind") + "?dryRun=true", map[string]any{"locked": true}, 2},
			{"DELETE", auto("behind") + "?dryRun=true", nil, 3},
		} {
			r := e.do(c.method, c.path, "jane", c.body)
			var got plans
			decodeInto(t, r, &got)
			if r.status != http.StatusOK || len(got.Plans) != 1 || len(got.Plans[0].Files) != 1 || len(got.Plans[0].Files[0].Lines) != c.lines {
				t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.body)
			}
		}
	})
	t.Run("WEB-12 a request that changes nothing says so", func(t *testing.T) {
		r := e.do("POST", image("behind")+"?dryRun=true", "jane", map[string]string{"container": "app", "tag": "6.5.0"})
		var got plans
		decodeInto(t, r, &got)
		if r.status != http.StatusOK || got.Changed || len(got.Plans[0].Files) != 0 {
			t.Fatalf("got %d %s", r.status, r.body)
		}
	})
	t.Run("WEB-12 it validates exactly as the real request does", func(t *testing.T) {
		if r := e.do("PUT", auto("theirs")+"?dryRun=true", "jane", map[string]any{"automated": true}); r.status != http.StatusUnprocessableEntity || r.errorCode(t) != "ForeignMarker" {
			t.Errorf("refused edit: %d %s", r.status, r.body)
		}
		if r := e.do("POST", image("auto")+"?dryRun=true", "jane", map[string]string{"container": "app", "tag": "2"}); r.status != http.StatusConflict {
			t.Errorf("automated: %d %s", r.status, r.body)
		}
		if r := e.do("POST", image("behind")+"?dryRun=true", "bob", map[string]string{"container": "app", "tag": "2"}); r.status != http.StatusForbidden {
			t.Errorf("read-only user: %d %s", r.status, r.body)
		}
		if r := e.do("POST", image("behind")+"?dryRun=true", "jane", map[string]string{"container": "app", "tag": "2"}, "X-CSRF-Token", ""); r.status != http.StatusForbidden {
			t.Errorf("no CSRF token: %d %s", r.status, r.body)
		}
	})
}

func TestRelease(t *testing.T) {
	e := newEnv(t)
	up := func(ns, name, tag string) map[string]string {
		return map[string]string{"namespace": ns, "name": name, "container": "app", "tag": tag}
	}
	body := func(updates ...map[string]string) map[string]any { return map[string]any{"updates": updates} }

	t.Run("WEB-13 any refusal refuses the whole request", func(t *testing.T) {
		n := e.remote.Commits()
		cases := []struct {
			name string
			user string
			body any
			want int
		}{
			{"automated workload", "jane", body(up("default", "behind", "6.7.1"), up("default", "auto", "1.2.0")), http.StatusConflict},
			{"invalid tag", "jane", body(up("default", "behind", "6.7.1"), up("default", "plain", "a b")), http.StatusBadRequest},
			{"unknown workload", "jane", body(up("default", "behind", "6.7.1"), up("default", "nope", "1")), http.StatusNotFound},
			{"no writable source", "jane", body(up("default", "behind", "6.7.1"), up("default", "manual", "2")), http.StatusConflict},
			{"invisible namespace", "bob", body(up("team-b", "elsewhere", "2")), http.StatusNotFound},
			{"read-only user", "bob", body(up("default", "behind", "6.7.1")), http.StatusForbidden},
			{"listed twice", "jane", body(up("default", "behind", "6.7.1"), up("default", "behind", "6.7.0")), http.StatusBadRequest},
			{"empty", "jane", body(), http.StatusBadRequest},
		}
		for _, c := range cases {
			if r := e.do("POST", "/api/v1/releases", c.user, c.body); r.status != c.want {
				t.Errorf("%s: status = %d: %s", c.name, r.status, r.body)
			}
		}
		if e.remote.Commits() != n {
			t.Fatal("a refused release committed something")
		}
	})
	t.Run("WEB-13 WEB-12 the release can be planned", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("POST", "/api/v1/releases?dryRun=true", "jane", body(up("default", "behind", "6.7.1"), up("default", "plain", "1.27.3")))
		var got struct{ Plans []Plan }
		decodeInto(t, r, &got)
		if r.status != http.StatusOK || len(got.Plans) != 1 || len(got.Plans[0].Files) != 2 || len(got.Plans[0].Workloads) != 2 || e.remote.Commits() != n {
			t.Fatalf("got %d %s", r.status, r.body)
		}
	})
	t.Run("WEB-13 GIT-14 several workloads are released in one commit", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("POST", "/api/v1/releases", "jane", body(up("default", "behind", "6.7.1"), up("default", "plain", "1.27.3")))
		if r.status != http.StatusAccepted || e.remote.Commits() != n+1 {
			t.Fatalf("status = %d: %s (commits %d -> %d)", r.status, r.body, n, e.remote.Commits())
		}
		if !strings.Contains(e.remote.File("apps/behind.yaml"), "podinfo:6.7.1\n") || !strings.Contains(e.remote.File("apps/plain.yaml"), "nginx:1.27.3\n") {
			t.Fatal("the tags were not both written")
		}
		msg := e.remote.Head().Message
		for _, want := range []string{
			"flux-retro: update 2 images\n", "Tag: default/behind app 6.5.0 -> 6.7.1", "Tag: default/plain app 1.25.0 -> 1.27.3",
			"Workload: Deployment default/behind", "Workload: Deployment default/plain", "Requested-by: Jane <jane@example.com>",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("message lacks %q:\n%s", want, msg)
			}
		}
		ws := e.workloads("jane")
		for _, name := range []string{"default/behind", "default/plain"} {
			if p := ws[name].Pending; p == nil || p.Action != "update" || p.Commit != e.remote.SHA() {
				t.Errorf("%s pending = %+v", name, p)
			}
		}
	})
}

func TestHistory(t *testing.T) {
	e := newEnv(t)
	type history struct {
		Entries []HistoryEntry
		Errors  []map[string]string
	}
	get := func(user string) history {
		t.Helper()
		e.now = e.now.Add(logTTL + time.Second) // past the log cache
		r := e.do("GET", "/api/v1/history", user, nil)
		if r.status != http.StatusOK {
			t.Fatalf("history = %d: %s", r.status, r.body)
		}
		var h history
		decodeInto(t, r, &h)
		return h
	}

	t.Run("WEB-14 commits that are not flux-retro's are not history", func(t *testing.T) {
		if h := get("jane"); len(h.Entries) != 0 || len(h.Errors) != 0 {
			t.Fatalf("history = %+v", h)
		}
	})

	t.Run("WEB-14 a release from the UI, before and after Flux applies it", func(t *testing.T) {
		r := e.do("POST", image("behind"), "jane", map[string]string{"container": "app", "tag": "6.7.1"})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		h := get("bob")
		if len(h.Entries) != 1 {
			t.Fatalf("history = %+v", h)
		}
		got := h.Entries[0]
		if got.Commit != e.remote.SHA() || got.Action != "update" || got.Author != "Jane" || got.Email != "jane@example.com" ||
			got.Subject != "update default/behind app to 6.7.1" || got.Repository != e.remote.URL() || got.Branch != "main" || got.Time.IsZero() {
			t.Fatalf("entry = %+v", got)
		}
		if len(got.Workloads) != 1 || got.Workloads[0] != (WorkloadRef{Namespace: "default", Name: "behind"}) {
			t.Fatalf("workloads = %+v", got.Workloads)
		}
		if len(got.Changes) != 1 || got.Changes[0] != (HistoryChange{Namespace: "default", Name: "behind", Container: "app", Old: "6.5.0", New: "6.7.1"}) {
			t.Fatalf("changes = %+v", got.Changes)
		}
		if got.Applied {
			t.Fatal("applied before Flux synced")
		}
		e.sync("apps/behind.yaml")
		if h := get("bob"); !h.Entries[0].Applied {
			t.Fatal("not applied after Flux synced")
		}
	})

	t.Run("WEB-14 FLX-15 an automation commit is attributed through its setter", func(t *testing.T) {
		bumped := strings.Replace(e.remote.File("apps/auto.yaml"), "api:1.0.0", "api:1.2.0", 1)
		e.remote.Push(flux.AutomationSubject+"\n\n- default:auto-app: ghcr.io/org/api:1.0.0 -> ghcr.io/org/api:1.2.0\n", map[string]string{"apps/auto.yaml": bumped})
		h := get("jane")
		if len(h.Entries) != 2 {
			t.Fatalf("history = %+v", h)
		}
		got := h.Entries[0]
		if got.Action != "automation" || got.Applied || len(got.Workloads) != 1 || got.Workloads[0] != (WorkloadRef{Namespace: "default", Name: "auto"}) {
			t.Fatalf("entry = %+v", got)
		}
		want := HistoryChange{Namespace: "default", Name: "auto", Container: "app", Setter: "default:auto-app", Old: "1.0.0", New: "1.2.0"}
		if len(got.Changes) != 1 || got.Changes[0] != want {
			t.Fatalf("changes = %+v", got.Changes)
		}
		// The older entry stays applied; the newer one is not yet.
		if !h.Entries[1].Applied {
			t.Fatal("the earlier commit lost its applied state")
		}
	})

	t.Run("WEB-14 AUTHZ-1 a commit naming a namespace the user may not view is hidden", func(t *testing.T) {
		e.remote.Push("flux-retro: update team-b/elsewhere app to 2\n\nTag: team-b/elsewhere app 1 -> 2\nWorkload: Deployment team-b/elsewhere\n",
			map[string]string{"apps/elsewhere.yaml": strings.Replace(files["apps/elsewhere.yaml"], "api:1", "api:2", 1)})
		e.remote.Push("flux-retro: update 2 images\n\nTag: default/current app 7.2.4 -> 7.2.5\nTag: team-b/elsewhere app 2 -> 3\n",
			map[string]string{"apps/elsewhere.yaml": strings.Replace(files["apps/elsewhere.yaml"], "api:1", "api:3", 1)})
		if h := get("bob"); len(h.Entries) != 2 {
			t.Fatalf("bob sees %+v", h.Entries)
		}
		if h := get("jane"); len(h.Entries) != 4 || h.Entries[0].Action != "update" || len(h.Entries[0].Workloads) != 2 {
			t.Fatalf("jane sees %+v", h.Entries)
		}
	})

	t.Run("WEB-14 the limit", func(t *testing.T) {
		e.now = e.now.Add(logTTL + time.Second)
		r := e.do("GET", "/api/v1/history?limit=1", "jane", nil)
		var h history
		decodeInto(t, r, &h)
		if r.status != http.StatusOK || len(h.Entries) != 1 {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		for _, bad := range []string{"0", "abc", "100000"} {
			if r := e.do("GET", "/api/v1/history?limit="+bad, "jane", nil); r.status != http.StatusBadRequest {
				t.Errorf("limit=%s: %d", bad, r.status)
			}
		}
	})

	t.Run("WEB-14 an unreadable repository is reported, not fatal", func(t *testing.T) {
		if err := os.RemoveAll(e.remote.Dir); err != nil {
			t.Fatal(err)
		}
		h := get("jane")
		if len(h.Entries) != 0 || len(h.Errors) != 1 || h.Errors[0]["repository"] != e.remote.URL() || h.Errors[0]["message"] == "" {
			t.Fatalf("history = %+v", h)
		}
	})
}

func controller(name string, available int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "flux-system", Name: name},
		Status:     appsv1.DeploymentStatus{AvailableReplicas: available},
	}
}

func TestSetup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	apis := AllAPIs
	running := true
	push := gitops.PushCheck{OK: true}
	pushes := 0
	var instances []FluxInstance
	e.s.APIs = func(context.Context) APIs { return apis }
	e.s.ControllerRunning = func() bool { return running }
	e.s.FluxInstances = func(context.Context) []FluxInstance { return instances }
	e.s.CanPush = func(context.Context, string, gitops.Credentials) gitops.PushCheck {
		pushes++
		return push
	}
	get := func(user string) (Setup, map[string]SetupStep) {
		t.Helper()
		r := e.do("GET", "/api/v1/setup", user, nil)
		if r.status != http.StatusOK {
			t.Fatalf("setup = %d: %s", r.status, r.body)
		}
		var s Setup
		decodeInto(t, r, &s)
		steps := map[string]SetupStep{}
		for _, st := range s.Steps {
			steps[st.ID] = st
		}
		return s, steps
	}
	states := func(s Setup) string {
		var out []string
		for _, st := range s.Steps {
			out = append(out, st.ID+"="+st.State)
		}
		return strings.Join(out, " ")
	}

	t.Run("WEB-15 no Flux: the first step is to do, the rest are blocked", func(t *testing.T) {
		apis = APIs{}
		s, steps := get("jane")
		if s.Ready || s.Next != "flux" || s.Distribution != "none" ||
			states(s) != "flux=todo image-controllers=blocked git-write=blocked first-workload=blocked" {
			t.Fatalf("setup = %+v (%s)", s, states(s))
		}
		if len(steps["flux"].Fixes) == 0 || !strings.Contains(steps["flux"].Fixes[0].Text, "flux bootstrap") || steps["flux"].Waiting == "" {
			t.Fatalf("flux step = %+v", steps["flux"])
		}
		if len(steps["image-controllers"].Fixes) != 0 {
			t.Fatal("a blocked step offers fixes")
		}
	})

	t.Run("WEB-15 image controllers missing on a plain install", func(t *testing.T) {
		apis = APIs{Flux: true}
		s, steps := get("jane")
		st := steps["image-controllers"]
		if s.Next != "image-controllers" || s.Distribution != "install" || st.State != StepTodo || steps["flux"].State != StepDone {
			t.Fatalf("setup = %s, distribution %s", states(s), s.Distribution)
		}
		if len(st.Fixes) != 3 || st.Fixes[0].Label != "flux install" || st.Fixes[0].Kind != "command" ||
			st.Fixes[0].Text != "flux install --components-extra=image-reflector-controller,image-automation-controller" {
			t.Fatalf("fixes = %+v", st.Fixes)
		}
		// A later step that already holds stays done; one that does not is blocked.
		if steps["git-write"].State != StepDone || steps["first-workload"].State != StepBlocked {
			t.Fatalf("setup = %s", states(s))
		}
	})

	t.Run("WEB-15 instructions follow flux bootstrap", func(t *testing.T) {
		key := types.NamespacedName{Namespace: "flux-system", Name: "flux-system"}
		gr := &sourcev1.GitRepository{
			ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name},
			Spec:       sourcev1.GitRepositorySpec{URL: "ssh://git@github.com/acme/fleet", Reference: &sourcev1.GitRepositoryRef{Branch: "trunk"}},
		}
		ks := &kustomizev1.Kustomization{
			ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name},
			Spec:       kustomizev1.KustomizationSpec{Path: "./clusters/prod"},
		}
		for _, o := range []client.Object{gr, ks} {
			if err := e.c.Create(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
		s, steps := get("jane")
		fix := steps["image-controllers"].Fixes[0]
		want := "flux bootstrap github --owner=acme --repository=fleet --branch=trunk --path=clusters/prod \\\n" +
			"  --components-extra=image-reflector-controller,image-automation-controller \\\n  --read-write-key"
		if s.Distribution != "bootstrap" || fix.Label != "flux bootstrap" || fix.Text != want {
			t.Fatalf("distribution %s, fix = %+v", s.Distribution, fix)
		}
	})

	t.Run("WEB-15 instructions follow the Flux Operator and keep its components", func(t *testing.T) {
		apis = APIs{Flux: true, Operator: true}
		instances = []FluxInstance{{Namespace: "flux-system", Name: "flux", Components: []string{"source-controller", "kustomize-controller"}}}
		s, steps := get("jane")
		fix := steps["image-controllers"].Fixes[0]
		want := "kubectl -n flux-system patch fluxinstance flux --type=merge \\\n" +
			`  -p '{"spec":{"components":["source-controller","kustomize-controller","image-reflector-controller","image-automation-controller"]}}'`
		if s.Distribution != "flux-operator" || fix.Label != "Flux Operator" || fix.Kind != "command" || fix.Text != want {
			t.Fatalf("distribution %s, fix = %+v", s.Distribution, fix)
		}
		instances = nil
		_, steps = get("jane")
		if fix := steps["image-controllers"].Fixes[0]; fix.Kind != "yaml" || !strings.Contains(fix.Text, "- image-automation-controller") || !strings.Contains(fix.Text, "- helm-controller") {
			t.Fatalf("without a readable FluxInstance: %+v", fix)
		}
	})

	t.Run("WEB-15 image APIs older than v1", func(t *testing.T) {
		apis = APIs{Flux: true, ImagesOld: true}
		_, steps := get("jane")
		if st := steps["image-controllers"]; st.State != StepTodo || !strings.Contains(st.Detail, "image.toolkit.fluxcd.io/v1") || len(st.Fixes) != 0 {
			t.Fatalf("step = %+v", st)
		}
	})

	t.Run("WEB-15 APIs served but the controllers are not available", func(t *testing.T) {
		apis = AllAPIs
		reflector, automation := controller("image-reflector-controller", 1), controller("image-automation-controller", 0)
		for _, o := range []client.Object{reflector, automation} {
			if err := e.c.Create(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
		_, steps := get("jane")
		if st := steps["image-controllers"]; st.State != StepTodo || !strings.Contains(st.Detail, "image-automation-controller is not available") || strings.Contains(st.Detail, "reflector") {
			t.Fatalf("step = %+v", st)
		}
		automation.Status.AvailableReplicas = 1
		if err := e.c.Status().Update(ctx, automation); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("WEB-15 CTL-13 installed, but flux-retro's controller is not running yet", func(t *testing.T) {
		running = false
		s, steps := get("jane")
		if st := steps["image-controllers"]; s.ControllerRunning || st.State != StepTodo || !strings.Contains(st.Detail, "restarting") {
			t.Fatalf("step = %+v", st)
		}
		running = true
	})

	t.Run("WEB-15 everything in place", func(t *testing.T) {
		s, steps := get("jane")
		if !s.Ready || s.Next != "" || !s.ControllerRunning || states(s) != "flux=done image-controllers=done git-write=done first-workload=done" {
			t.Fatalf("setup = %+v (%s)", s, states(s))
		}
		src := steps["git-write"].Sources
		if len(src) != 1 || src[0].State != "ok" || src[0].GitRepository != "flux-system/fleet" || src[0].URL != e.remote.URL() || src[0].Branch != "main" {
			t.Fatalf("sources = %+v", src)
		}
	})

	t.Run("WEB-15 GIT-17 credentials that cannot push", func(t *testing.T) {
		e.now = e.now.Add(pushOKTTL + time.Second)
		push = gitops.PushCheck{Denied: true, Message: "the key is read only"}
		s, steps := get("jane")
		st := steps["git-write"]
		if s.Ready || s.Next != "git-write" || st.State != StepTodo {
			t.Fatalf("setup = %s", states(s))
		}
		// The fixture's GitRepository has no secret: that is what is said,
		// not that a key may only read.
		if len(st.Sources) != 1 || st.Sources[0].State != "no-credentials" || st.Sources[0].Secret != "" || st.Sources[0].Message != "the key is read only" || len(st.Sources[0].Fixes) != 2 {
			t.Fatalf("sources = %+v", st.Sources)
		}
		if !strings.Contains(st.Detail, "often has no credentials, or a key that may only read") {
			t.Errorf("detail = %s", st.Detail)
		}

		// The refusal is re-checked soon, so a fix is noticed.
		push = gitops.PushCheck{OK: true}
		before := pushes
		if _, steps := get("jane"); steps["git-write"].State != StepTodo || pushes != before {
			t.Fatalf("the refusal was not remembered (pushes %d -> %d)", before, pushes)
		}
		e.now = e.now.Add(pushFailTTL + time.Second)
		if s, _ := get("jane"); !s.Ready {
			t.Fatalf("setup = %s", states(s))
		}
		push = gitops.PushCheck{Message: "dial tcp: connection refused"}
		e.now = e.now.Add(pushOKTTL + time.Second)
		if _, steps := get("jane"); steps["git-write"].Sources[0].State != "error" {
			t.Fatalf("sources = %+v", steps["git-write"].Sources)
		}
		push = gitops.PushCheck{OK: true}
		e.now = e.now.Add(pushFailTTL + time.Second)
	})

	t.Run("WEB-15 AUTHZ-1 UI-33 nothing tracked, or nothing visible", func(t *testing.T) {
		s, steps := get("nobody")
		if s.Next != "git-write" || len(steps["git-write"].Sources) != 0 || !strings.Contains(steps["git-write"].Detail, "nothing to check") {
			t.Fatalf("setup = %s: %+v", states(s), steps["git-write"])
		}
		fixes := steps["git-write"].Fixes
		if len(fixes) != 2 || !strings.Contains(fixes[0].Intro, "plain manifests") {
			t.Fatalf("fixes = %+v", fixes)
		}
		// UI-33: nothing is visible, so the step says whom Kubernetes was asked
		// about, and how to ask it the same.
		who := fixes[1]
		if who.Label != "Who Kubernetes was asked about" || !strings.Contains(who.Intro, "nobody@example.com, in no group") ||
			who.Kind != "command" || who.Text != "kubectl auth can-i list deployments.apps --namespace=<namespace> --as=nobody@example.com" {
			t.Errorf("who = %+v", who)
		}
	})

	t.Run("WEB-15 DSC-21 workloads, but none that can be changed: the step says why", func(t *testing.T) {
		for name, labels := range map[string]map[string]string{
			"engine": {flux.HelmNameLabel: "engine"},
			"web":    {flux.HelmNameLabel: "web"},
			"byhand": nil,
			// A controller of a bootstrapped Flux: its repository may take
			// a push, but it is not changed from here.
			"source-controller": {flux.PartOfLabel: "flux", flux.KustomizeNameLabel: "flux-system", flux.KustomizeNamespaceLabel: "flux-system"},
		} {
			d := fluxtest.Deployment(t, manifest(name, "charts", "busybox:1"))
			d.Labels = labels
			if err := e.c.Create(ctx, d); err != nil {
				t.Fatal(err)
			}
		}
		s, steps := get("helen")
		git := steps["git-write"]
		if s.Next != "git-write" || git.State != StepTodo || len(git.Sources) != 0 || git.Waiting == "" {
			t.Fatalf("setup = %s: %+v", states(s), git)
		}
		for _, want := range []string{
			"sees 4 workloads here and can change none of them",
			"2 are rendered by a Helm release that is not a HelmRelease on this cluster",
			"1 is not applied by a Flux Kustomization",
			"1 is a controller of Flux, which flux bootstrap upgrades",
			"no repository to check",
		} {
			if !strings.Contains(git.Detail, want) {
				t.Errorf("detail lacks %q: %s", want, git.Detail)
			}
		}
		if strings.Contains(git.Detail, "nothing to check") || strings.Contains(git.Detail, "cannot be pushed to") {
			t.Errorf("detail reads as if nothing were there: %s", git.Detail)
		}
		if len(git.Fixes) != 2 || !strings.Contains(git.Fixes[0].Intro, "plain manifests") || !strings.Contains(git.Fixes[1].Label, "Helm release") {
			t.Errorf("fixes = %+v", git.Fixes)
		}
		// The step after it is not reached: it must not say that all is well.
		last := steps["first-workload"]
		if last.State != StepBlocked || strings.Contains(last.Detail, "in place") || len(last.Fixes) != 0 || last.Detail != aboutTracking {
			t.Errorf("first-workload = %+v", last)
		}
	})
}

// Spec: WEB-15.
func TestPushFixes(t *testing.T) {
	denied := gitops.PushCheck{Denied: true, Message: "read only"}
	src := func(url, secret string) flux.Source {
		return flux.Source{GitRepository: types.NamespacedName{Namespace: "flux-system", Name: "fleet"}, URL: url, Branch: "main", SecretName: secret}
	}
	t.Run("ssh: the public key to register, and where", func(t *testing.T) {
		creds := gitops.Credentials{PublicKey: []byte("ssh-ed25519 AAAAC3Nza flux\n")}
		fixes := pushFixes(src("ssh://git@github.com/acme/fleet.git", "flux-system"), creds, denied)
		if len(fixes) != 2 || fixes[0].Kind != "key" || fixes[0].Text != "ssh-ed25519 AAAAC3Nza flux" ||
			!strings.Contains(fixes[0].Outro, "https://github.com/acme/fleet/settings/keys") || !strings.Contains(fixes[0].Intro, "flux-system/flux-system") {
			t.Fatalf("fixes = %+v", fixes)
		}
		if !strings.Contains(fixes[1].Text, "--read-write-key") {
			t.Fatalf("fixes = %+v", fixes)
		}
	})
	t.Run("https: a token that may write, never the token itself", func(t *testing.T) {
		creds := gitops.Credentials{Username: "git", Password: "s3cret"}
		fixes := pushFixes(src("https://github.com/acme/fleet", "token"), creds, denied)
		raw, _ := json.Marshal(fixes)
		if len(fixes) != 1 || fixes[0].Kind != "" || !strings.Contains(fixes[0].Intro, "flux-system/token") || strings.Contains(string(raw), "s3cret") {
			t.Fatalf("fixes = %s", raw)
		}
	})
	t.Run("no credentials at all: a GitRepository to push with, or a secret for this one", func(t *testing.T) {
		fixes := pushFixes(src("https://github.com/acme/fleet", ""), gitops.Credentials{}, denied)
		if len(fixes) != 2 || fixes[0].Kind != "yaml" || !strings.Contains(fixes[1].Intro, "no spec.secretRef") {
			t.Fatalf("fixes = %+v", fixes)
		}
		for _, want := range []string{"name: fleet-push\n", "namespace: flux-system\n", "url: ssh://git@github.com/acme/fleet\n", "branch: main\n", "secretRef:\n    name: fleet-push-auth"} {
			if !strings.Contains(fixes[0].Text, want) {
				t.Errorf("manifest lacks %q:\n%s", want, fixes[0].Text)
			}
		}
		if !strings.Contains(fixes[0].Intro, "no other GitRepository in namespace flux-system follows branch main") {
			t.Errorf("intro = %s", fixes[0].Intro)
		}
		// An address that is not a host's HTTPS one is given as it is, without what may be embedded in it.
		if got := pushURL("ssh://git@git.example.com/team/fleet.git"); got != "ssh://git@git.example.com/team/fleet.git" {
			t.Errorf("pushURL = %q", got)
		}
		if got := pushURL("https://user:t0ken@git.example.com/team/fleet.git"); got != "ssh://git@git.example.com/team/fleet.git" {
			t.Errorf("pushURL = %q", got)
		}
	})
	t.Run("unreachable is not a permissions problem", func(t *testing.T) {
		fixes := pushFixes(src("https://github.com/acme/fleet", "token"), gitops.Credentials{}, gitops.PushCheck{Message: "no route to host"})
		if len(fixes) != 1 || !strings.Contains(fixes[0].Intro, "no route to host") {
			t.Fatalf("fixes = %+v", fixes)
		}
	})
}

// noSecrets is a reader that answers every read of a Secret with an error.
type noSecrets struct {
	client.Reader
	err *error
}

func (r noSecrets) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*corev1.Secret); ok {
		return *r.err
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

// Spec: WEB-23 DSC-15 GIT-19.
func TestPushWithAnotherGitRepository(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	type probe struct {
		url   string
		creds gitops.Credentials
	}
	var probes []probe
	e.s.APIs = func(context.Context) APIs { return AllAPIs }
	e.s.ControllerRunning = func() bool { return true }
	e.s.CanPush = func(_ context.Context, url string, creds gitops.Credentials) gitops.PushCheck {
		probes = append(probes, probe{url, creds})
		if creds.Username == "" {
			return gitops.PushCheck{Denied: true, Message: "authentication required: No anonymous write access."}
		}
		return gitops.PushCheck{OK: true}
	}
	source := func() (SetupStep, SourceCheck) {
		t.Helper()
		r := e.do("GET", "/api/v1/setup", "jane", nil)
		var s Setup
		decodeInto(t, r, &s)
		for _, st := range s.Steps {
			if st.ID == "git-write" {
				if len(st.Sources) != 1 {
					t.Fatalf("sources = %+v", st.Sources)
				}
				return st, st.Sources[0]
			}
		}
		t.Fatal("no git-write step")
		return SetupStep{}, SourceCheck{}
	}
	auto := "/api/v1/workloads/default/behind/automation"

	t.Run("WEB-23 no credentials is what Setup says", func(t *testing.T) {
		st, src := source()
		if st.State == StepDone || src.State != "no-credentials" || src.PushWith != "" || src.Secret != "" || src.GitRepository != "flux-system/fleet" {
			t.Fatalf("step %s, source %+v", st.State, src)
		}
	})

	t.Run("DSC-15 WEB-23 a GitRepository beside it is pushed with", func(t *testing.T) {
		push := fluxtest.GitRepository(e.remote.URL(), e.remote.SHA())
		push.Name = "fleet-push"
		push.Spec.SecretRef = &meta.LocalObjectReference{Name: "fleet-push-auth"}
		if err := e.c.Create(ctx, push); err != nil {
			t.Fatal(err)
		}
		if err := e.c.Create(ctx, fluxtest.Secret("fleet-push-auth", map[string]string{"username": "deploy", "password": "s3cret"})); err != nil {
			t.Fatal(err)
		}
		e.now = e.now.Add(pushFailTTL + time.Second)
		st, src := source()
		if st.State != StepDone || src.State != "ok" || src.GitRepository != "flux-system/fleet" || src.PushWith != "flux-system/fleet-push" || src.Secret != "flux-system/fleet-push-auth" {
			t.Fatalf("step %s, source %+v", st.State, src)
		}
		if last := probes[len(probes)-1]; last.creds.Username != "deploy" {
			t.Fatalf("checked with %+v", last.creds)
		}
		w := e.workloads("jane")["default/behind"]
		if w.Source.GitRepository != "flux-system/fleet" || w.Source.PushWith != "flux-system/fleet-push" || !w.Source.Writable {
			t.Fatalf("source = %+v", w.Source)
		}
		if r := e.do("GET", "/api/v1/workloads", "jane", nil); strings.Contains(string(r.body), "s3cret") {
			t.Fatal("the response carries the secret")
		}
	})

	t.Run("WEB-23 DEP-3 a secret flux-retro may not read is said, with the values that let it", func(t *testing.T) {
		reader := e.s.APIReader
		defer func() { e.s.APIReader = reader }()
		forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "fleet-push-auth", errors.New("cannot get resource \"secrets\" in the namespace \"flux-system\""))
		var failWith error = forbidden
		e.s.APIReader = noSecrets{Reader: reader, err: &failWith}
		before := len(probes)
		// The Git host is not asked: there is nothing to ask it with.
		st, src := source()
		if st.State == StepDone || src.State != "no-access" || src.PushWith != "flux-system/fleet-push" || !strings.Contains(src.Message, "forbidden") || len(probes) != before {
			t.Fatalf("step %s, source %+v, %d probes", st.State, src, len(probes)-before)
		}
		pushed := flux.Source{GitRepository: fluxtest.GitRepositoryKey, PushRepository: types.NamespacedName{Namespace: "flux-system", Name: "fleet-push"}, SecretName: "fleet-push-auth"}
		fixes := secretFixes(pushed, forbidden)
		if len(fixes) != 2 {
			t.Fatalf("fixes = %+v", fixes)
		}
		// The narrowest grant comes first: the one secret, then its namespace.
		if one := fixes[0]; one.Kind != "yaml" || one.Text != "gitSecrets:\n  - flux-system/fleet-push-auth" || !strings.Contains(one.Intro, "may not read it") ||
			!strings.Contains(one.Intro, "GitRepository flux-system/fleet-push") || !strings.Contains(one.Outro, "no other in flux-system") {
			t.Fatalf("fix = %+v", one)
		}
		if all := fixes[1]; all.Kind != "yaml" || all.Text != "gitSecretNamespaces:\n  - flux-system" || !strings.Contains(all.Outro, "any secret in flux-system") {
			t.Fatalf("fix = %+v", all)
		}
		// A secret that is not there is not a matter of access.
		failWith = apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, "fleet-push-auth")
		if _, src := source(); src.State != "no-access" || !strings.Contains(src.Message, "not found") {
			t.Fatalf("source %+v", src)
		}
		if fixes := secretFixes(pushed, failWith); len(fixes) != 1 || fixes[0].Kind != "" || !strings.Contains(fixes[0].Intro, "could not be read") {
			t.Fatalf("fixes = %+v", fixes)
		}
	})

	t.Run("GIT-19 WEB-23 a branch rule refuses the commit, and Setup remembers", func(t *testing.T) {
		before := e.remote.SHA()
		e.remote.Protect("GH013: Repository rule violations found for refs/heads/main.", "- Changes must be made through a pull request.")
		r := e.do("PUT", auto, "jane", map[string]any{"automated": true})
		if r.status != http.StatusConflict || r.errorCode(t) != "PushRefused" || e.remote.SHA() != before {
			t.Fatalf("status %d: %s", r.status, r.body)
		}
		for _, want := range []string{"Changes must be made through a pull request", "remove that rule", "branch main"} {
			if !strings.Contains(string(r.body), want) {
				t.Errorf("message lacks %q: %s", want, r.body)
			}
		}
		st, src := source()
		// The step does not wait for a push that only the user can try.
		if st.State != StepDone || !strings.Contains(st.Detail, "a rule on a branch turned the last commit down") || src.State != "refused" || !strings.Contains(src.Message, "pull request") ||
			len(src.Fixes) != 1 || src.Fixes[0].Label != "Branch rule" || !strings.Contains(src.Fixes[0].Intro, "without anyone merging it") {
			t.Fatalf("step %s, source %+v", st.State, src)
		}

		e.remote.Unprotect()
		if r := e.do("PUT", auto, "jane", map[string]any{"automated": true}); r.status != http.StatusAccepted {
			t.Fatalf("status %d: %s", r.status, r.body)
		}
		if st, src := source(); src.State != "ok" || src.Message != "" || len(src.Fixes) != 0 || st.Detail != "flux-retro can push to the repository Flux deploys from." {
			t.Fatalf("step %q, source = %+v", st.Detail, src)
		}
	})

	t.Run("GIT-21 WEB-23 a commit refused for the controller is Setup's verdict too", func(t *testing.T) {
		// The controller commits with the same writer; no request was made here.
		ref := gitops.RepoRef{URL: e.remote.URL(), Branch: "main"}
		write := func() error {
			_, err := e.s.Writer.Repos.Change(ctx, ref, gitops.Credentials{}, gitops.Commit{Subject: "automate default/behind"}, func(tree *gitops.Tree) error {
				return tree.WriteFile("apps/system.yaml", []byte(manifest("coredns", "kube-system", "coredns:1")+"# marker\n"))
			})
			return err
		}
		e.remote.Protect("GH013: Repository rule violations found for refs/heads/main.", "- Changes must be made through a pull request.")
		var refused *gitops.RefusedError
		if err := write(); !errors.As(err, &refused) {
			t.Fatalf("err = %v", err)
		}
		if st, src := source(); st.State != StepDone || src.State != "refused" || !strings.Contains(src.Message, "pull request") || len(src.Fixes) != 1 {
			t.Fatalf("step %s, source %+v", st.State, src)
		}
		e.remote.Unprotect()
		if err := write(); err != nil {
			t.Fatal(err)
		}
		if _, src := source(); src.State != "ok" || src.Message != "" {
			t.Fatalf("source = %+v", src)
		}
	})

	t.Run("WEB-23 where the rule is, on the hosts that are known", func(t *testing.T) {
		gh := ruleFix(flux.Source{URL: "ssh://git@github.com/acme/fleet.git", Branch: "main"})
		if !strings.Contains(gh.Outro, "https://github.com/acme/fleet/settings/rules") || !strings.Contains(gh.Outro, "https://github.com/acme/fleet/settings/branches") {
			t.Errorf("outro = %s", gh.Outro)
		}
		if gl := ruleFix(flux.Source{URL: "https://gitlab.com/acme/fleet", Branch: "main"}); !strings.Contains(gl.Outro, "Protected branches") {
			t.Errorf("outro = %s", gl.Outro)
		}
		if other := ruleFix(flux.Source{URL: "https://git.example.com/acme/fleet", Branch: "trunk"}); other.Outro != "" || !strings.Contains(other.Intro, "branch trunk") {
			t.Errorf("fix = %+v", other)
		}
	})
}

// Spec: CTL-13. Without the image kinds the web layer still lists workloads,
// never asks for the kinds that are missing, and refuses writes.
func TestSetupMode(t *testing.T) {
	e := newEnv(t)
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, sourcev1.AddToScheme, kustomizev1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	sha := e.remote.SHA()
	objs := []client.Object{fluxtest.GitRepository(e.remote.URL(), sha), fluxtest.Kustomization("./apps", sha)}
	for _, content := range files {
		objs = append(objs, fluxtest.Deployment(t, content))
	}
	// A client that does not know the image kinds fails if asked for them.
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	e.s.Reader, e.s.Client, e.s.APIReader = c, c, c
	e.s.APIs = func(context.Context) APIs { return APIs{Flux: true} }
	e.s.ControllerRunning = func() bool { return false }

	ws := e.workloads("jane")
	if w := ws["default/behind"]; !w.Tracked || !w.Source.Writable || w.Containers[0].Latest != "" {
		t.Fatalf("workload = %+v", w)
	}
	n := e.remote.Commits()
	r := e.do("PUT", auto("behind"), "jane", map[string]any{"automated": true})
	if r.status != http.StatusConflict || r.errorCode(t) != "SetupIncomplete" || e.remote.Commits() != n {
		t.Fatalf("write in setup mode: %d %s", r.status, r.body)
	}
	r = e.do("GET", "/api/v1/setup", "jane", nil)
	var s Setup
	decodeInto(t, r, &s)
	if r.status != http.StatusOK || s.Ready || s.Next != "image-controllers" || s.ControllerRunning {
		t.Fatalf("setup = %d %s", r.status, r.body)
	}

	t.Run("without Flux nothing is traced to a source", func(t *testing.T) {
		e.s.APIs = func(context.Context) APIs { return APIs{} }
		bare := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(fluxtest.Deployment(t, files["apps/behind.yaml"])).Build()
		e.s.Reader, e.s.Client, e.s.APIReader = bare, bare, bare
		w := e.workloads("jane")["default/behind"]
		if w.Source.Writable || w.Source.Reason != flux.ReasonUnmanaged {
			t.Fatalf("source = %+v", w.Source)
		}
		r := e.do("GET", "/api/v1/setup", "jane", nil)
		decodeInto(t, r, &s)
		if r.status != http.StatusOK || s.Next != "flux" {
			t.Fatalf("setup = %d %s", r.status, r.body)
		}
	})
}
