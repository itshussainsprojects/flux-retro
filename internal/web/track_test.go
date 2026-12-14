package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fluxcd/pkg/apis/meta"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/gittest"
)

// second adds another repository to the cluster: a GitRepository and a
// Kustomization called name, and the Deployment default/<name>-app applied
// from it and tracked by nobody. With a secret the GitRepository has
// credentials, those of the user "reader".
func (e *env) second(name, secret string) *gittest.Remote {
	e.t.Helper()
	m := manifest(name+"-app", "default", "nginx:1.25.0")
	remote := gittest.New(e.t, map[string]string{"apps/" + name + ".yaml": m})
	sha := remote.SHA()
	gr := fluxtest.GitRepository(remote.URL(), sha)
	gr.Name = name
	ks := fluxtest.Kustomization("./apps", sha)
	ks.Name = name
	ks.Spec.SourceRef.Name = name
	d := fluxtest.Deployment(e.t, m)
	d.Labels[flux.KustomizeNameLabel] = name
	objs := []client.Object{gr, ks, d}
	if secret != "" {
		gr.Spec.SecretRef = &meta.LocalObjectReference{Name: secret}
		objs = append(objs, fluxtest.Secret(secret, map[string]string{"username": "reader", "password": "s3cret"}))
	}
	for _, o := range objs {
		if err := e.c.Create(context.Background(), o); err != nil {
			e.t.Fatal(err)
		}
	}
	return remote
}

// add commits a Deployment's manifest to the fixture repository and applies
// it, as Flux would.
func (e *env) add(path, content string) {
	e.t.Helper()
	e.remote.Push("add "+path, map[string]string{path: content})
	if err := e.c.Create(context.Background(), fluxtest.Deployment(e.t, content)); err != nil {
		e.t.Fatal(err)
	}
	fluxtest.Sync(e.t, e.c, e.remote.SHA())
}

func named(ns, name string) map[string]string {
	return map[string]string{"namespace": ns, "name": name}
}

func tracks(workloads ...map[string]string) map[string]any {
	return map[string]any{"workloads": workloads}
}

// Spec: WEB-25 — tracking many workloads at once: one commit per repository
// and branch, nothing automated, nothing released.
func TestTrackMany(t *testing.T) {
	e := newEnv(t)
	other := e.second("other", "")
	e.add("apps/held.yaml", manifest("held", "default", "busybox:1.36", P+`locked: "true"`))
	// In the cluster as if applied from Git, and not in Git: the Git layers
	// cannot find its manifest.
	if err := e.c.Create(context.Background(), fluxtest.Deployment(t, manifest("ghost", "default", "busybox:1"))); err != nil {
		t.Fatal(err)
	}

	t.Run("WEB-25 any refusal refuses the whole request", func(t *testing.T) {
		n := e.remote.Commits()
		many := make([]map[string]string, maxTrackWorkloads+1)
		for i := range many {
			many[i] = named("default", "plain")
		}
		cases := []struct {
			name string
			user string
			body any
			want int
			code string
		}{
			{"tracked already", "jane", tracks(named("default", "plain"), named("default", "behind")), http.StatusConflict, "AlreadyTracked"},
			{"automated", "jane", tracks(named("default", "plain"), named("default", "auto")), http.StatusConflict, "AlreadyTracked"},
			{"invalid annotations", "jane", tracks(named("default", "plain"), named("default", "invalid")), http.StatusConflict, "InvalidAnnotations"},
			{"locked", "jane", tracks(named("default", "plain"), named("default", "held")), http.StatusConflict, "Locked"},
			{"unknown workload", "jane", tracks(named("default", "plain"), named("default", "nope")), http.StatusNotFound, "NotFound"},
			{"no writable source", "jane", tracks(named("default", "plain"), named("default", "manual")), http.StatusConflict, flux.ReasonUnmanaged},
			{"invisible namespace", "bob", tracks(named("team-b", "elsewhere")), http.StatusNotFound, "NotFound"},
			{"read-only user", "bob", tracks(named("default", "plain")), http.StatusForbidden, "Forbidden"},
			{"listed twice", "jane", tracks(named("default", "plain"), named("default", "plain")), http.StatusBadRequest, "BadRequest"},
			{"unknown kind", "jane", tracks(map[string]string{"kind": "StatefulSet", "namespace": "default", "name": "plain"}), http.StatusBadRequest, "BadRequest"},
			{"none", "jane", tracks(), http.StatusBadRequest, "BadRequest"},
			{"too many", "jane", tracks(many...), http.StatusBadRequest, "BadRequest"},
		}
		for _, c := range cases {
			for _, path := range []string{"/api/v1/tracks", "/api/v1/tracks?dryRun=true"} {
				if r := e.do("POST", path, c.user, c.body); r.status != c.want || r.errorCode(t) != c.code {
					t.Errorf("%s (%s): %d %s", c.name, path, r.status, r.body)
				}
			}
		}
		if e.remote.Commits() != n || !strings.Contains(e.remote.File("apps/auto.yaml"), P+`automated: "true"`) {
			t.Fatal("a refused request committed something")
		}
	})

	t.Run("WEB-25 WEB-12 WEB-16 the plan: one commit, and nothing rolls out", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("POST", "/api/v1/tracks?dryRun=true", "jane", tracks(named("default", "plain"), named("team-b", "elsewhere")))
		var got struct {
			Changed bool
			Plans   []Plan
		}
		decodeInto(t, r, &got)
		if r.status != http.StatusOK || !got.Changed || len(got.Plans) != 1 || e.remote.Commits() != n {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		p := got.Plans[0]
		if p.Subject != "flux-retro: track 2 workloads" || len(p.Files) != 2 || len(p.Workloads) != 2 || len(p.Rollout) != 0 || len(p.Notes) != 0 {
			t.Fatalf("plan = %+v", p)
		}
		for _, f := range p.Files {
			for _, l := range f.Lines {
				if l.Op == "+" && !strings.Contains(l.Text, "annotations:") && !strings.Contains(l.Text, P+`automated: "false"`) {
					t.Errorf("%s adds %q", f.Path, l.Text)
				}
				if l.Op == "-" {
					t.Errorf("%s removes %q", f.Path, l.Text)
				}
			}
		}
		if w := e.workloads("jane")["default/plain"]; w.Pending != nil || w.Tracked {
			t.Fatalf("a dry run left its mark: %+v", w)
		}
	})

	t.Run("WEB-25 GIT-12 what the Git layers cannot edit is left out, and the plan says so", func(t *testing.T) {
		r := e.do("POST", "/api/v1/tracks?dryRun=true", "jane", tracks(named("default", "ghost"), named("default", "plain"), named("default", "other-app")))
		var got struct{ Plans []Plan }
		decodeInto(t, r, &got)
		if r.status != http.StatusOK || len(got.Plans) != 2 {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		p := got.Plans[0]
		if len(p.Workloads) != 1 || p.Workloads[0] != "default/plain" || p.Subject != "flux-retro: track default/plain" ||
			len(p.Notes) != 1 || !strings.HasPrefix(p.Notes[0], "Deployment default/ghost is left out: ") {
			t.Fatalf("plan = %+v", p)
		}
		// With nothing left there is nothing to plan, and every reason is given.
		n := e.remote.Commits()
		for _, path := range []string{"/api/v1/tracks", "/api/v1/tracks?dryRun=true"} {
			r = e.do("POST", path, "jane", tracks(named("default", "ghost")))
			if r.status != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), `"reasons"`) || !strings.Contains(string(r.body), "default/ghost") {
				t.Fatalf("%s: %d %s", path, r.status, r.body)
			}
		}
		if e.remote.Commits() != n {
			t.Fatal("a refused request committed something")
		}
	})

	t.Run("WEB-25 one commit for each repository and branch, and only tracking", func(t *testing.T) {
		n, m := e.remote.Commits(), other.Commits()
		r := e.do("POST", "/api/v1/tracks", "jane",
			tracks(named("default", "plain"), named("default", "ghost"), named("team-b", "elsewhere"), named("default", "other-app")))
		var got struct {
			Changed bool
			Commits []struct{ Commit, Repository, Branch string }
		}
		decodeInto(t, r, &got)
		if r.status != http.StatusAccepted || !got.Changed || len(got.Commits) != 2 || e.remote.Commits() != n+1 || other.Commits() != m+1 {
			t.Fatalf("status = %d: %s (commits %d -> %d, %d -> %d)", r.status, r.body, n, e.remote.Commits(), m, other.Commits())
		}
		if got.Commits[0].Commit != e.remote.SHA() || got.Commits[1].Commit != other.SHA() {
			t.Fatalf("commits = %+v", got.Commits)
		}
		// The annotation and nothing else: no marker, and the tag as it was.
		for remote, paths := range map[*gittest.Remote][]string{e.remote: {"apps/plain.yaml", "apps/elsewhere.yaml"}, other: {"apps/other.yaml"}} {
			for _, path := range paths {
				f := remote.File(path)
				if !strings.Contains(f, P+`automated: "false"`) || strings.Contains(f, "$imagepolicy") || strings.Contains(f, `"true"`) {
					t.Errorf("%s:\n%s", path, f)
				}
			}
		}
		if !strings.Contains(e.remote.File("apps/plain.yaml"), "image: nginx:1.25.0\n") {
			t.Errorf("the tag moved:\n%s", e.remote.File("apps/plain.yaml"))
		}
		msg := e.remote.Head().Message
		for _, want := range []string{
			"flux-retro: track 2 workloads\n", "Workload: Deployment default/plain", "Workload: Deployment team-b/elsewhere", "Requested-by: Jane <jane@example.com>",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("message lacks %q:\n%s", want, msg)
			}
		}
		if strings.Contains(msg, "ghost") || strings.Contains(msg, "other-app") {
			t.Errorf("message names what is not in the commit:\n%s", msg)
		}
		if msg := other.Head().Message; !strings.Contains(msg, "flux-retro: track default/other-app\n") {
			t.Errorf("message:\n%s", msg)
		}
		// WEB-9, WEB-24: each has its pending change and its trail.
		ws := e.workloads("jane")
		for name, sha := range map[string]string{"default/plain": e.remote.SHA(), "team-b/elsewhere": e.remote.SHA(), "default/other-app": other.SHA()} {
			w := ws[name]
			if p := w.Pending; p == nil || p.Action != "track" || p.Commit != sha {
				t.Errorf("%s pending = %+v", name, p)
			}
			if w.Trail == nil || w.Trail.Action != "track" || w.Trail.Commit != sha {
				t.Errorf("%s trail = %+v", name, w.Trail)
			}
		}
		if w := ws["default/ghost"]; w.Pending != nil || w.Trail != nil {
			t.Errorf("ghost = %+v", w)
		}
		// WEB-14: the history tells it as tracking.
		var h struct{ Entries []HistoryEntry }
		decodeInto(t, e.do("GET", "/api/v1/history", "jane", nil), &h)
		found := false
		for _, entry := range h.Entries {
			if entry.Commit == e.remote.SHA() {
				found = entry.Action == "track" && len(entry.Workloads) == 2
			}
		}
		if !found {
			t.Errorf("history = %+v", h.Entries)
		}
	})

	t.Run("WEB-25 tracking again is refused, and changes nothing", func(t *testing.T) {
		fluxtest.Sync(t, e.c, e.remote.SHA(), e.remote.File("apps/plain.yaml"))
		n := e.remote.Commits()
		if r := e.do("POST", "/api/v1/tracks", "jane", tracks(named("default", "plain"))); r.status != http.StatusConflict || r.errorCode(t) != "AlreadyTracked" || e.remote.Commits() != n {
			t.Fatalf("got %d %s", r.status, r.body)
		}
	})
}

// Spec: WEB-25 WEB-17 ANN-18 — a chart is tracked by its OCIRepository, and
// a Deployment that a HelmRelease renders by that HelmRelease.
func TestTrackManyKinds(t *testing.T) {
	e := newReleaseEnv(t, releaseChartManifest(`tag: "6.5.0"`), ledRelease("6.5.0"))
	n := e.remote.Commits()
	chart := map[string]string{"kind": flux.KindChart, "namespace": "default", "name": "podinfo-chart"}
	r := e.do("POST", "/api/v1/tracks", "jane", tracks(chart, named("default", "plain"), named("default", "chart")))
	if r.status != http.StatusAccepted || e.remote.Commits() != n+1 {
		t.Fatalf("status = %d: %s", r.status, r.body)
	}
	for _, path := range []string{releaseChartFile, chartFile, "apps/plain.yaml"} {
		if f := e.remote.File(path); !strings.Contains(f, P+`automated: "false"`) || strings.Contains(f, "$imagepolicy") {
			t.Errorf("%s:\n%s", path, f)
		}
	}
	if !strings.Contains(e.remote.File(releaseChartFile), `tag: "6.5.0"`) || !strings.Contains(e.remote.File(chartFile), "tag: 6.5.0\n") {
		t.Error("a version moved")
	}
	msg := e.remote.Head().Message
	for _, want := range []string{"flux-retro: track 3 workloads\n", "Workload: OCIRepository default/podinfo-chart", "Workload: Deployment default/chart", "Workload: Deployment default/plain"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if w, ok := e.row("jane", flux.KindChart, "default", "podinfo-chart"); !ok || w.Pending == nil || w.Pending.Action != "track" {
		t.Errorf("chart = %+v", w)
	}
	// Once Flux has applied the commit, the chart is tracked.
	e.syncReleaseAndChart()
	if r := e.do("POST", "/api/v1/tracks?dryRun=true", "jane", tracks(chart)); r.status != http.StatusConflict || r.errorCode(t) != "AlreadyTracked" {
		t.Fatalf("got %d %s", r.status, r.body)
	}
}

// Spec: WEB-26 — the list of workloads carries Setup's verdict on the
// credentials each row is pushed with, and a write that could not be pushed
// is refused before any Git work.
func TestPushVerdict(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	legacy := e.second("legacy", "legacy-auth")
	e.s.APIs = func(context.Context) APIs { return AllAPIs }
	e.s.ControllerRunning = func() bool { return true }
	answers := map[string]gitops.PushCheck{}
	probes := map[string]int{}
	asked := func() int { return probes[e.remote.URL()] + probes[legacy.URL()] }
	e.s.CanPush = func(_ context.Context, url string, creds gitops.Credentials) gitops.PushCheck {
		probes[url]++
		if a, ok := answers[url]; ok {
			return a
		}
		return gitops.PushCheck{OK: true}
	}
	readOnly := gitops.PushCheck{Denied: true, Message: "ERROR: The key you are authenticating with has been marked as read only."}
	verdict := func(name string) *PushVerdict {
		t.Helper()
		w, ok := e.workloads("jane")[name]
		if !ok {
			t.Fatalf("%s is not listed", name)
		}
		return w.Source.Push
	}
	setup := func() []SourceCheck {
		t.Helper()
		var s Setup
		decodeInto(t, e.do("GET", "/api/v1/setup", "jane", nil), &s)
		for _, st := range s.Steps {
			if st.ID == "git-write" {
				return st.Sources
			}
		}
		t.Fatal("no git-write step")
		return nil
	}
	automate := map[string]any{"automated": true}

	t.Run("WEB-26 the list carries the verdict of the last check and asks the Git host nothing", func(t *testing.T) {
		checked := e.now
		// Never checked: checked by the list, once.
		if v := verdict("default/plain"); v == nil || v.State != PushOK || v.Message != "" || !v.CheckedAt.Equal(checked) {
			t.Fatalf("verdict = %+v", v)
		}
		if v := verdict("default/legacy-app"); v == nil || v.State != PushOK {
			t.Fatalf("verdict = %+v", v)
		}
		if probes[e.remote.URL()] != 1 || probes[legacy.URL()] != 1 {
			t.Fatalf("probes = %v", probes)
		}
		// However old the verdict is, the list does not ask again.
		e.now = e.now.Add(time.Hour)
		if v := verdict("default/plain"); v == nil || !v.CheckedAt.Equal(checked) || asked() != 2 {
			t.Fatalf("verdict = %+v after %d probes", v, asked())
		}
		// Setup does, and the list then carries what it found.
		answers[legacy.URL()] = readOnly
		if src := setup(); len(src) != 2 || src[0].State != PushOK || src[1].State != PushDenied || src[1].GitRepository != "flux-system/legacy" || asked() != 4 {
			t.Fatalf("sources = %+v after %d probes", src, asked())
		}
		v := verdict("default/legacy-app")
		if v == nil || v.State != PushDenied || v.Message != readOnly.Message || !v.CheckedAt.Equal(e.now) || asked() != 4 {
			t.Fatalf("verdict = %+v after %d probes", v, asked())
		}
		if v := verdict("default/plain"); v == nil || v.State != PushOK || !v.CheckedAt.Equal(e.now) {
			t.Fatalf("verdict = %+v", v)
		}
		// What cannot be written anyway has no verdict.
		if v := verdict("default/manual"); v != nil {
			t.Fatalf("verdict = %+v", v)
		}
		if r := e.do("GET", "/api/v1/workloads", "jane", nil); strings.Contains(string(r.body), "s3cret") {
			t.Fatal("the response carries the secret")
		}
	})

	t.Run("WEB-26 a read-only key: every write is refused before any Git work", func(t *testing.T) {
		n, m := e.remote.Commits(), legacy.Commits()
		writes := []struct {
			name, method, path string
			body               any
		}{
			{"automate", "PUT", auto("legacy-app"), automate},
			{"track", "PUT", auto("legacy-app"), map[string]any{"automated": false}},
			{"untrack", "DELETE", auto("legacy-app"), nil},
			{"lock", "PUT", lock("legacy-app"), map[string]any{"locked": true}},
			{"set tag", "POST", image("legacy-app"), map[string]string{"container": "app", "tag": "1.27.3"}},
			{"release many", "POST", "/api/v1/releases", map[string]any{"updates": []map[string]string{
				{"namespace": "default", "name": "plain", "container": "app", "tag": "1.27.3"},
				{"namespace": "default", "name": "legacy-app", "container": "app", "tag": "1.27.3"},
			}}},
			{"track many", "POST", "/api/v1/tracks", tracks(named("default", "plain"), named("default", "legacy-app"))},
		}
		for _, w := range writes {
			for _, dry := range []string{"", "?dryRun=true"} {
				r := e.do(w.method, w.path+dry, "jane", w.body)
				if r.status != http.StatusConflict || r.errorCode(t) != "CannotPush" {
					t.Errorf("%s%s: %d %s", w.name, dry, r.status, r.body)
					continue
				}
				for _, want := range []string{"GitRepository flux-system/legacy", "secret flux-system/legacy-auth", "may not push", "branch main", "Setup"} {
					if !strings.Contains(string(r.body), want) {
						t.Errorf("%s%s: message lacks %q: %s", w.name, dry, want, r.body)
					}
				}
			}
		}
		if e.remote.Commits() != n || legacy.Commits() != m {
			t.Fatal("a refused write committed something")
		}
		// The other repository is not held back by it.
		if r := e.do("PUT", auto("plain")+"?dryRun=true", "jane", automate); r.status != http.StatusOK {
			t.Fatalf("got %d %s", r.status, r.body)
		}
	})

	t.Run("WEB-26 a fix shows soon, and a write finds it by itself", func(t *testing.T) {
		delete(answers, legacy.URL())
		before := asked()
		// The refusal is remembered for twenty seconds, not asked for again.
		if r := e.do("PUT", auto("legacy-app")+"?dryRun=true", "jane", automate); r.status != http.StatusConflict || asked() != before {
			t.Fatalf("got %d %s after %d probes", r.status, r.body, asked()-before)
		}
		e.now = e.now.Add(pushFailTTL + time.Second)
		if r := e.do("PUT", auto("legacy-app")+"?dryRun=true", "jane", automate); r.status != http.StatusOK || asked() != before+1 {
			t.Fatalf("got %d %s after %d probes", r.status, r.body, asked()-before)
		}
		if v := verdict("default/legacy-app"); v == nil || v.State != PushOK || !v.CheckedAt.Equal(e.now) {
			t.Fatalf("verdict = %+v", v)
		}
	})

	t.Run("WEB-26 no credentials at all", func(t *testing.T) {
		answers[e.remote.URL()] = gitops.PushCheck{Denied: true, Message: "authentication required: No anonymous write access."}
		e.now = e.now.Add(pushOKTTL + time.Second)
		r := e.do("PUT", auto("plain")+"?dryRun=true", "jane", automate)
		if r.status != http.StatusConflict || r.errorCode(t) != "CannotPush" || !strings.Contains(string(r.body), "GitRepository flux-system/fleet has no credentials") {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		if v := verdict("default/plain"); v == nil || v.State != PushNoCredentials || v.Message == "" {
			t.Fatalf("verdict = %+v", v)
		}
		delete(answers, e.remote.URL())
		e.now = e.now.Add(pushFailTTL + time.Second)
	})

	t.Run("WEB-26 a secret that cannot be read: the Git host is not asked", func(t *testing.T) {
		reader := e.s.APIReader
		defer func() { e.s.APIReader = reader }()
		var failWith error = apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "legacy-auth", errors.New("no"))
		// A check that is still good, so that what follows is not about its age.
		if r := e.do("PUT", auto("legacy-app")+"?dryRun=true", "jane", automate); r.status != http.StatusOK {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		e.s.APIReader = noSecrets{Reader: reader, err: &failWith}
		before := asked()
		r := e.do("PUT", auto("legacy-app")+"?dryRun=true", "jane", automate)
		if r.status != http.StatusConflict || r.errorCode(t) != "CannotPush" || asked() != before ||
			!strings.Contains(string(r.body), "secret flux-system/legacy-auth, which flux-retro could not read") {
			t.Fatalf("got %d %s after %d probes", r.status, r.body, asked()-before)
		}
		if v := verdict("default/legacy-app"); v == nil || v.State != PushNoAccess || !strings.Contains(v.Message, "forbidden") {
			t.Fatalf("verdict = %+v", v)
		}
		// Readable again: the next check says so, without a probe before its time.
		e.s.APIReader = reader
		if r := e.do("PUT", auto("legacy-app")+"?dryRun=true", "jane", automate); r.status != http.StatusOK || asked() != before {
			t.Fatalf("got %d %s after %d probes", r.status, r.body, asked()-before)
		}
		if v := verdict("default/legacy-app"); v == nil || v.State != PushOK {
			t.Fatalf("verdict = %+v", v)
		}
	})

	t.Run("WEB-26 a repository that could not be reached refuses nothing", func(t *testing.T) {
		answers[legacy.URL()] = gitops.PushCheck{Message: "dial tcp: no route to host"}
		e.now = e.now.Add(pushOKTTL + time.Second)
		if r := e.do("PUT", auto("legacy-app")+"?dryRun=true", "jane", automate); r.status != http.StatusOK {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		if v := verdict("default/legacy-app"); v == nil || v.State != PushError || v.Message != "dial tcp: no route to host" {
			t.Fatalf("verdict = %+v", v)
		}
		delete(answers, legacy.URL())
		e.now = e.now.Add(pushFailTTL + time.Second)
	})

	t.Run("WEB-26 two GitRepositories of one repository with different keys have a verdict each", func(t *testing.T) {
		// A tenant applies from the fixture repository with a key of its own.
		gr := fluxtest.GitRepository(e.remote.URL(), e.remote.SHA())
		gr.Namespace = "tenant"
		gr.Spec.SecretRef = &meta.LocalObjectReference{Name: "tenant-key"}
		ks := fluxtest.Kustomization("./apps", e.remote.SHA())
		ks.Name = "tenant"
		ks.Spec.SourceRef.Namespace = "tenant"
		d := fluxtest.Deployment(t, manifest("tenant-app", "default", "nginx:1.25.0"))
		d.Labels[flux.KustomizeNameLabel] = "tenant"
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant", Name: "tenant-key"}, Data: map[string][]byte{"username": []byte("tenant"), "password": []byte("s3cret")}}
		for _, o := range []client.Object{gr, ks, d, secret} {
			if err := e.c.Create(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
		e.s.CanPush = func(_ context.Context, url string, creds gitops.Credentials) gitops.PushCheck {
			if creds.Username == "tenant" {
				return readOnly
			}
			return gitops.PushCheck{OK: true}
		}
		e.now = e.now.Add(pushOKTTL + time.Second)
		// Each is an entry of Setup's push step, judged by its own secret.
		states := map[string]string{}
		for _, src := range setup() {
			states[src.GitRepository] = src.State + " " + src.Secret
		}
		if len(states) != 3 || states["flux-system/fleet"] != "ok " || states["tenant/fleet"] != "denied tenant/tenant-key" {
			t.Fatalf("sources = %v", states)
		}
		if v := verdict("default/tenant-app"); v == nil || v.State != PushDenied {
			t.Fatalf("verdict = %+v", v)
		}
		if v := verdict("default/plain"); v == nil || v.State != PushOK {
			t.Fatalf("verdict = %+v", v)
		}
		if r := e.do("PUT", auto("tenant-app")+"?dryRun=true", "jane", automate); r.status != http.StatusConflict || r.errorCode(t) != "CannotPush" ||
			!strings.Contains(string(r.body), "GitRepository tenant/fleet (secret tenant/tenant-key)") {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		if r := e.do("PUT", auto("plain")+"?dryRun=true", "jane", automate); r.status != http.StatusOK {
			t.Fatalf("got %d %s", r.status, r.body)
		}
	})
}
