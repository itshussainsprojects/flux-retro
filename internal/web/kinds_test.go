package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

// podManifest is the manifest of a pod workload of the given kind with one
// container, app.
func podManifest(kind, name, image string, ann ...string) string {
	head := "apiVersion: apps/v1\nkind: " + kind + "\nmetadata:\n  name: " + name + "\n  namespace: default\n" + annotated(ann)
	switch kind {
	case flux.KindCronJob:
		return strings.Replace(head, "apps/v1", "batch/v1", 1) + `spec:
  schedule: "0 3 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: Never
          containers:
            - name: app
              image: ` + image + "\n"
	case flux.KindStatefulSet:
		head += "spec:\n  serviceName: " + name + "\n"
	default:
		head += "spec:\n"
	}
	return head + `  template:
    spec:
      containers:
        - name: app
          image: ` + image + "\n"
}

// The pod workloads newKindsEnv adds. The StatefulSet has the name of a
// Deployment of the usual cluster, default/plain.
var kindFiles = map[string]string{
	"apps/plain-sts.yaml": podManifest(flux.KindStatefulSet, "plain", "ghcr.io/acme/db:1.0.0"),
	"apps/agent.yaml":     podManifest(flux.KindDaemonSet, "agent", "ghcr.io/acme/agent:1.0.0"),
	"apps/nightly.yaml":   podManifest(flux.KindCronJob, "nightly", "ghcr.io/acme/job:1.0.0"),
	"apps/held.yaml": strings.Replace(podManifest(flux.KindStatefulSet, "held", "ghcr.io/acme/db:1.0.0"),
		"spec:\n", "spec:\n  updateStrategy:\n    type: OnDelete\n", 1),
}

// newKindsEnv adds to the usual cluster one StatefulSet, one DaemonSet and
// one CronJob, each in Git and applied, and a StatefulSet that replaces its
// pods only when they are deleted.
func newKindsEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.remote.Push("add workloads of other kinds", kindFiles)
	for _, m := range kindFiles {
		if err := e.c.Create(t.Context(), fluxtest.Object(t, m)); err != nil {
			t.Fatal(err)
		}
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())
	return e
}

// syncKinds plays Flux's part for the named files of kindFiles.
func (e *env) syncKinds(paths ...string) {
	e.t.Helper()
	var manifests []string
	for _, p := range paths {
		manifests = append(manifests, e.remote.File(p))
	}
	fluxtest.Sync(e.t, e.c, e.remote.SHA(), manifests...)
}

func (e *env) trailOfKind(kind, name string, at time.Time) *Trail {
	e.t.Helper()
	e.now = at
	w, _ := e.row("jane", kind, "default", name)
	return w.Trail
}

var otherKinds = []struct{ kind, name, path, word string }{
	{flux.KindStatefulSet, "plain", "apps/plain-sts.yaml", "statefulset"},
	{flux.KindDaemonSet, "agent", "apps/agent.yaml", "daemonset"},
	{flux.KindCronJob, "nightly", "apps/nightly.yaml", "cronjob"},
}

// Spec: WEB-2 WEB-17 DSC-19 DSC-20 AUTHZ-7 — a StatefulSet, a DaemonSet and
// a CronJob are rows as a Deployment is, each seen and changed by the
// permission on its own kind.
func TestOtherKindsAreRows(t *testing.T) {
	e := newKindsEnv(t)

	t.Run("WEB-2 WEB-17 DSC-19 each kind is a row with its containers", func(t *testing.T) {
		for _, k := range otherKinds {
			w, ok := e.row("jane", k.kind, "default", k.name)
			if !ok {
				t.Fatalf("no row for %s default/%s", k.kind, k.name)
			}
			if !w.Source.Writable || w.Source.Kustomization != "flux-system/apps" || !w.CanWrite || w.Tracked {
				t.Errorf("%s: %+v", k.kind, w)
			}
			if len(w.Containers) != 1 || w.Containers[0].Name != "app" || w.Containers[0].Tag != "1.0.0" {
				t.Errorf("%s: containers = %+v", k.kind, w.Containers)
			}
		}
		// The Deployment of the same name is another row.
		if d, ok := e.row("jane", flux.KindDeployment, "default", "plain"); !ok || d.Containers[0].Image != "nginx" {
			t.Fatalf("the Deployment default/plain = %+v", d)
		}
	})

	t.Run("DSC-20 a workload an operator made is not declared in Git", func(t *testing.T) {
		owned := fluxtest.Object(t, podManifest(flux.KindStatefulSet, "made", "ghcr.io/acme/db:1.0.0"))
		yes := true
		owned.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "db.example.com/v1", Kind: "Database", Name: "main", UID: "uid-db", Controller: &yes}})
		owned.SetAnnotations(map[string]string{"image-automation.fluxcd.io/automated": "true"})
		if err := e.c.Create(t.Context(), owned); err != nil {
			t.Fatal(err)
		}
		w, ok := e.row("jane", flux.KindStatefulSet, "default", "made")
		if !ok || w.Source.Writable || w.Source.Reason != flux.ReasonUnmanaged || !strings.Contains(w.Source.Message, "made by Database main") {
			t.Fatalf("row = %+v", w.Source)
		}
		// Tracked by its own annotations, and never shown as automated:
		// nothing is written to it.
		if !w.Tracked || w.Automated {
			t.Fatalf("tracked %v, automated %v", w.Tracked, w.Automated)
		}
		r := e.do("PUT", ofKind(auto("made"), flux.KindStatefulSet), "jane", map[string]any{"automated": false})
		if r.status != http.StatusConflict || r.errorCode(t) != flux.ReasonUnmanaged {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})

	t.Run("AUTHZ-7 who may list Deployments only sees no other kind", func(t *testing.T) {
		if _, ok := e.row("pat", flux.KindDeployment, "default", "plain"); !ok {
			t.Fatal("pat does not see the Deployment")
		}
		for _, k := range otherKinds {
			if _, ok := e.row("pat", k.kind, "default", k.name); ok {
				t.Errorf("pat sees %s default/%s", k.kind, k.name)
			}
			// What cannot be seen is as good as not there (WEB-7).
			r := e.do("PUT", ofKind(auto(k.name), k.kind), "pat", map[string]any{"automated": false})
			if r.status != http.StatusNotFound {
				t.Errorf("%s: status = %d: %s", k.kind, r.status, r.body)
			}
		}
	})

	t.Run("AUTHZ-7 patching the Deployment of the same name is not enough", func(t *testing.T) {
		// Dana may patch Deployments and nothing else.
		if d, _ := e.row("dana", flux.KindDeployment, "default", "plain"); !d.CanWrite {
			t.Fatal("dana may not write the Deployment")
		}
		for _, k := range otherKinds {
			if w, ok := e.row("dana", k.kind, "default", k.name); !ok || w.CanWrite {
				t.Errorf("%s: listed %v, canWrite %v", k.kind, ok, w.CanWrite)
			}
			r := e.do("PUT", ofKind(auto(k.name), k.kind), "dana", map[string]any{"automated": false})
			if r.status != http.StatusForbidden {
				t.Errorf("%s: status = %d: %s", k.kind, r.status, r.body)
			}
		}
	})

	t.Run("WEB-17 a kind that is no workload's is refused", func(t *testing.T) {
		for _, kind := range []string{"Job", "Pod", "statefulset"} {
			r := e.do("PUT", ofKind(auto("plain"), kind), "jane", map[string]any{"automated": false})
			if r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "StatefulSet, DaemonSet, CronJob") {
				t.Errorf("%s: status = %d: %s", kind, r.status, r.body)
			}
		}
		// There is a Deployment default/plain, and no Deployment default/agent.
		if r := e.do("PUT", auto("agent")+"?dryRun=true", "jane", map[string]any{"automated": false}); r.status != http.StatusNotFound {
			t.Errorf("a DaemonSet's name as a Deployment: status = %d: %s", r.status, r.body)
		}
	})
}

// Spec: WEB-17 WEB-4 WEB-9 FLX-22 — a write names its kind, and a workload
// of another kind with the same name is left alone.
func TestWritesNameTheKind(t *testing.T) {
	e := newKindsEnv(t)
	deployment := e.remote.File("apps/plain.yaml")

	t.Run("WEB-17 automating a StatefulSet leaves the Deployment of its name alone", func(t *testing.T) {
		r := e.do("PUT", ofKind(auto("plain"), flux.KindStatefulSet), "jane", map[string]any{"automated": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		want := podManifest(flux.KindStatefulSet, "plain", `ghcr.io/acme/db:1.0.0 # {"$imagepolicy": "default:plain-app.statefulset"}`, P+`automated: "true"`)
		if got := e.remote.File("apps/plain-sts.yaml"); got != want {
			t.Fatalf("the StatefulSet's file:\n%s", got)
		}
		if got := e.remote.File("apps/plain.yaml"); got != deployment {
			t.Fatalf("the Deployment's file changed:\n%s", got)
		}
		msg := e.remote.Head().Message
		for _, want := range []string{"flux-retro: automate statefulset default/plain\n", "Workload: StatefulSet default/plain"} {
			if !strings.Contains(msg, want) {
				t.Errorf("message lacks %q:\n%s", want, msg)
			}
		}
		// WEB-9, WEB-24: the change waits on the StatefulSet's row alone.
		if w, _ := e.row("jane", flux.KindStatefulSet, "default", "plain"); w.Pending == nil || w.Trail == nil {
			t.Errorf("the StatefulSet: pending %v, trail %v", w.Pending, w.Trail)
		}
		if d, _ := e.row("jane", flux.KindDeployment, "default", "plain"); d.Pending != nil || d.Trail != nil {
			t.Errorf("the Deployment of the same name: pending %v, trail %v", d.Pending, d.Trail)
		}
		e.syncKinds("apps/plain-sts.yaml")
		if w, _ := e.row("jane", flux.KindStatefulSet, "default", "plain"); !w.Automated || w.Pending != nil {
			t.Errorf("after the sync: %+v", w)
		}
		if d, _ := e.row("jane", flux.KindDeployment, "default", "plain"); d.Tracked {
			t.Error("the Deployment of the same name reads as tracked")
		}
	})

	t.Run("WEB-17 FLX-22 each kind has a marker of its own name", func(t *testing.T) {
		for _, k := range otherKinds[1:] {
			r := e.do("PUT", ofKind(auto(k.name), k.kind), "jane", map[string]any{"automated": true})
			if r.status != http.StatusAccepted {
				t.Fatalf("%s: status = %d: %s", k.kind, r.status, r.body)
			}
			marker := `# {"$imagepolicy": "default:` + k.name + `-app.` + k.word + `"}`
			if got := e.remote.File(k.path); !strings.Contains(got, marker) || !strings.Contains(got, P+`automated: "true"`) {
				t.Errorf("%s:\n%s", k.kind, got)
			}
			if msg := e.remote.Head().Message; !strings.Contains(msg, "automate "+k.word+" default/"+k.name+"\n") {
				t.Errorf("%s: message:\n%s", k.kind, msg)
			}
		}
	})

	t.Run("WEB-13 WEB-16 an update names its kind, and a CronJob's rollout is its next run", func(t *testing.T) {
		e.syncKinds("apps/agent.yaml", "apps/nightly.yaml")
		// Automated workloads take no tag by hand; stop both first.
		for _, k := range otherKinds[1:] {
			if r := e.do("PUT", ofKind(auto(k.name), k.kind), "jane", map[string]any{"automated": false}); r.status != http.StatusAccepted {
				t.Fatalf("%s: status = %d: %s", k.kind, r.status, r.body)
			}
		}
		e.syncKinds("apps/agent.yaml", "apps/nightly.yaml")
		updates := map[string]any{"updates": []map[string]string{
			{"kind": flux.KindDaemonSet, "namespace": "default", "name": "agent", "container": "app", "tag": "1.1.0"},
			{"kind": flux.KindCronJob, "namespace": "default", "name": "nightly", "container": "app", "tag": "1.2.0"},
		}}
		r := e.do("POST", "/api/v1/releases?dryRun=true", "jane", updates)
		var out struct{ Plans []Plan }
		decodeInto(t, r, &out)
		if r.status != http.StatusOK || len(out.Plans) != 1 || len(out.Plans[0].Rollout) != 2 {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		ro := out.Plans[0].Rollout
		if ro[0].Workload != "daemonset default/agent" || ro[0].NextRun || ro[0].To != "1.1.0" {
			t.Errorf("the DaemonSet's entry = %+v", ro[0])
		}
		if ro[1].Workload != "cronjob default/nightly" || !ro[1].NextRun || ro[1].From != "1.0.0" || ro[1].To != "1.2.0" {
			t.Errorf("the CronJob's entry = %+v", ro[1])
		}
		if r := e.do("POST", "/api/v1/releases", "jane", updates); r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		msg := e.remote.Head().Message
		for _, want := range []string{
			"Tag: DaemonSet default/agent app 1.0.0 -> 1.1.0", "Tag: CronJob default/nightly app 1.0.0 -> 1.2.0",
			"Workload: DaemonSet default/agent", "Workload: CronJob default/nightly",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("message lacks %q:\n%s", want, msg)
			}
		}
		if got := e.remote.File("apps/nightly.yaml"); !strings.Contains(got, "              image: ghcr.io/acme/job:1.2.0\n") {
			t.Errorf("the CronJob's file:\n%s", got)
		}
	})

	t.Run("WEB-14 the history names the kind, from every line that can", func(t *testing.T) {
		e.syncKinds("apps/agent.yaml", "apps/nightly.yaml")
		// Flux's automation writes the StatefulSet's tag through its policy.
		bumped := strings.Replace(e.remote.File("apps/plain-sts.yaml"), "db:1.0.0", "db:1.0.1", 1)
		e.remote.Push(flux.AutomationSubject+"\n\n- default:plain-app.statefulset: ghcr.io/acme/db:1.0.0 -> ghcr.io/acme/db:1.0.1\n",
			map[string]string{"apps/plain-sts.yaml": bumped})
		e.now = e.now.Add(logTTL + time.Second)
		r := e.do("GET", "/api/v1/history", "jane", nil)
		var h struct{ Entries []HistoryEntry }
		decodeInto(t, r, &h)
		if r.status != http.StatusOK || len(h.Entries) < 2 {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		got := h.Entries[0]
		sts := WorkloadRef{Kind: flux.KindStatefulSet, Namespace: "default", Name: "plain"}
		want := HistoryChange{Kind: flux.KindStatefulSet, Namespace: "default", Name: "plain", Container: "app", Setter: "default:plain-app.statefulset", Old: "1.0.0", New: "1.0.1"}
		if got.Action != "automation" || len(got.Workloads) != 1 || got.Workloads[0] != sts || len(got.Changes) != 1 || got.Changes[0] != want {
			t.Fatalf("the automation's entry = %+v", got)
		}
		update := h.Entries[1]
		if update.Action != "update" || len(update.Workloads) != 2 ||
			update.Workloads[0] != (WorkloadRef{Kind: flux.KindDaemonSet, Namespace: "default", Name: "agent"}) ||
			update.Workloads[1] != (WorkloadRef{Kind: flux.KindCronJob, Namespace: "default", Name: "nightly"}) {
			t.Fatalf("the update's entry = %+v", update)
		}
		if c := update.Changes[1]; c.Kind != flux.KindCronJob || c.Name != "nightly" || c.Old != "1.0.0" || c.New != "1.2.0" {
			t.Errorf("the CronJob's change = %+v", c)
		}
		// AUTHZ-7: pat may not see these kinds, nor the commits that name them.
		r = e.do("GET", "/api/v1/history", "pat", nil)
		var mine struct{ Entries []HistoryEntry }
		decodeInto(t, r, &mine)
		for _, entry := range mine.Entries {
			for _, w := range entry.Workloads {
				if w.Kind != "" {
					t.Errorf("pat sees a commit naming %+v", w)
				}
			}
			// The automation's commit names the StatefulSet by its policy
			// alone, and the policy's name says the kind (FLX-22).
			for _, c := range entry.Changes {
				if strings.HasSuffix(c.Setter, ".statefulset") {
					t.Errorf("pat sees a commit of the StatefulSet's policy: %+v", c)
				}
			}
		}
		// A policy whose workload is gone still says its kind: who may see
		// StatefulSets sees the commit, with no name for the workload.
		e.remote.Push(flux.AutomationSubject+"\n\n- default:gone-app.statefulset: ghcr.io/acme/db:1.0.0 -> ghcr.io/acme/db:1.0.1\n",
			map[string]string{"apps/note.txt": "nothing\n"})
		e.now = e.now.Add(logTTL + time.Second)
		gone := WorkloadRef{Kind: flux.KindStatefulSet, Namespace: "default"}
		for user, sees := range map[string]bool{"jane": true, "pat": false} {
			var h struct{ Entries []HistoryEntry }
			decodeInto(t, e.do("GET", "/api/v1/history", user, nil), &h)
			found := false
			for _, entry := range h.Entries {
				found = found || (len(entry.Workloads) == 1 && entry.Workloads[0] == gone)
			}
			if found != sees {
				t.Errorf("%s sees the commit of a StatefulSet that is gone: %v, want %v", user, found, sees)
			}
		}
	})
}

// Spec: WEB-11 GIT-15 CTL-12 WEB-17 AUTHZ-7 — a StatefulSet, a DaemonSet
// and a CronJob are locked as a Deployment is: the lock lands on the
// object's own document, takes its marker away, and is asked of the
// permission on its own kind.
func TestLockOtherKinds(t *testing.T) {
	e := newKindsEnv(t)
	deployment := e.remote.File("apps/plain.yaml")

	for _, k := range otherKinds {
		t.Run("WEB-11 GIT-15 CTL-12 locking a "+k.kind+" writes its own document", func(t *testing.T) {
			before := map[string]string{}
			for p := range kindFiles {
				before[p] = e.remote.File(p)
			}
			if r := e.do("PUT", ofKind(auto(k.name), k.kind), "jane", map[string]any{"automated": true}); r.status != http.StatusAccepted {
				t.Fatalf("automate: status = %d: %s", r.status, r.body)
			}
			e.syncKinds(k.path)
			automated := e.remote.File(k.path)
			at := strings.Index(automated, "$imagepolicy")
			if at < 0 {
				t.Fatalf("automating set no marker:\n%s", automated)
			}
			// The marker is on the image line, under jobTemplate for a CronJob.
			line := automated[strings.LastIndex(automated[:at], "\n")+1 : at]
			if !strings.Contains(line, "image: ghcr.io/") {
				t.Errorf("the marker is not on the image line:\n%s", automated)
			}
			if k.kind == flux.KindCronJob && !strings.Contains(automated[:at], "jobTemplate:") {
				t.Errorf("the marker is not under jobTemplate:\n%s", automated)
			}

			// AUTHZ-7: patching Deployments is not enough to lock it.
			n := e.remote.Commits()
			if r := e.do("PUT", ofKind(lock(k.name), k.kind), "dana", map[string]any{"locked": true}); r.status != http.StatusForbidden || e.remote.Commits() != n {
				t.Fatalf("dana: status = %d: %s", r.status, r.body)
			}

			r := e.do("PUT", ofKind(lock(k.name), k.kind), "jane", map[string]any{"locked": true, "message": "freeze"})
			if r.status != http.StatusAccepted || e.remote.Commits() != n+1 {
				t.Fatalf("lock: status = %d: %s", r.status, r.body)
			}
			got := e.remote.File(k.path)
			for _, want := range []string{`locked: "true"`, `locked_user: "jane@example.com"`, `locked_msg: "freeze"`, `automated: "true"`} {
				if !strings.Contains(got, P+want) {
					t.Errorf("missing %s in:\n%s", want, got)
				}
			}
			if strings.Contains(got, "$imagepolicy") {
				t.Errorf("the marker survived:\n%s", got)
			}
			if !strings.Contains(got, "image: ghcr.io/") {
				t.Errorf("the image line is gone:\n%s", got)
			}
			if got := e.remote.File("apps/plain.yaml"); got != deployment {
				t.Errorf("the Deployment default/plain changed:\n%s", got)
			}
			for p, was := range before {
				if got := e.remote.File(p); p != k.path && got != was {
					t.Errorf("%s changed:\n%s", p, got)
				}
			}
			if msg := e.remote.Head().Message; !strings.Contains(msg, "flux-retro: lock "+k.word+" default/"+k.name+"\n") || !strings.Contains(msg, "Reason: freeze") {
				t.Errorf("message:\n%s", msg)
			}
			e.syncKinds(k.path)
			if w, _ := e.row("jane", k.kind, "default", k.name); !w.Locked || w.LockedBy != "jane@example.com" || w.Pending != nil {
				t.Errorf("after the sync: locked %v by %q, pending %v", w.Locked, w.LockedBy, w.Pending)
			}
			if d, _ := e.row("jane", flux.KindDeployment, "default", "plain"); d.Locked {
				t.Error("the Deployment default/plain reads as locked")
			}

			if r := e.do("PUT", ofKind(lock(k.name), k.kind), "jane", map[string]any{"locked": false}); r.status != http.StatusAccepted {
				t.Fatalf("unlock: status = %d: %s", r.status, r.body)
			}
			if got := e.remote.File(k.path); got != automated {
				t.Errorf("lock then unlock is not the identity:\n%s", got)
			}
		})
	}
}

// Spec: WEB-11 GIT-15 — a Deployment and a StatefulSet of the same name in
// one file: locking the StatefulSet writes its document and leaves the
// Deployment's as it was.
func TestLockKindInSharedFile(t *testing.T) {
	e := newEnv(t)
	deployment := e.remote.File("apps/plain.yaml")
	sts := podManifest(flux.KindStatefulSet, "plain", "ghcr.io/acme/db:1.0.0")
	e.remote.Push("add a StatefulSet to the Deployment's file", map[string]string{"apps/plain.yaml": deployment + "---\n" + sts})
	if err := e.c.Create(t.Context(), fluxtest.Object(t, sts)); err != nil {
		t.Fatal(err)
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())

	if r := e.do("PUT", ofKind(lock("plain"), flux.KindStatefulSet), "jane", map[string]any{"locked": true, "message": "freeze"}); r.status != http.StatusAccepted {
		t.Fatalf("lock: status = %d: %s", r.status, r.body)
	}
	docs := strings.Split(e.remote.File("apps/plain.yaml"), "---\n")
	if len(docs) != 2 {
		t.Fatalf("%d documents:\n%s", len(docs), e.remote.File("apps/plain.yaml"))
	}
	if docs[0] != deployment {
		t.Errorf("the Deployment's document changed:\n%s", docs[0])
	}
	if !strings.Contains(docs[1], "kind: StatefulSet") || !strings.Contains(docs[1], P+`locked: "true"`) || !strings.Contains(docs[1], P+`locked_msg: "freeze"`) {
		t.Errorf("the StatefulSet's document has no lock:\n%s", docs[1])
	}
	fluxtest.Sync(t, e.c, e.remote.SHA(), docs[1])
	if w, _ := e.row("jane", flux.KindStatefulSet, "default", "plain"); !w.Locked {
		t.Error("the StatefulSet default/plain is not locked")
	}
	if d, _ := e.row("jane", flux.KindDeployment, "default", "plain"); d.Locked {
		t.Error("the Deployment default/plain reads as locked")
	}
}

// Spec: WEB-25 GIT-14 — "Track all" takes a workload of any kind, and one
// that Git cannot edit is left out by its kind and name.
func TestTrackManyOfOtherKinds(t *testing.T) {
	e := newKindsEnv(t)
	// A StatefulSet the cluster has and Git does not, named as a Deployment
	// that Git has.
	ghost := fluxtest.Object(t, podManifest(flux.KindStatefulSet, "behind", "ghcr.io/acme/db:1.0.0"))
	if err := e.c.Create(t.Context(), ghost); err != nil {
		t.Fatal(err)
	}
	of := func(kind, name string) map[string]string {
		return map[string]string{"kind": kind, "namespace": "default", "name": name}
	}
	body := tracks(of(flux.KindStatefulSet, "behind"), of(flux.KindStatefulSet, "plain"), named("default", "plain"),
		of(flux.KindDaemonSet, "agent"), of(flux.KindCronJob, "nightly"))

	r := e.do("POST", "/api/v1/tracks?dryRun=true", "jane", body)
	var got struct{ Plans []Plan }
	decodeInto(t, r, &got)
	if r.status != http.StatusOK || len(got.Plans) != 1 {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	p := got.Plans[0]
	want := []string{"statefulset default/plain", "default/plain", "daemonset default/agent", "cronjob default/nightly"}
	if strings.Join(p.Workloads, ", ") != strings.Join(want, ", ") || p.Subject != "flux-retro: track 4 workloads" {
		t.Fatalf("plan: workloads %v, subject %q", p.Workloads, p.Subject)
	}
	if len(p.Notes) != 1 || !strings.HasPrefix(p.Notes[0], "StatefulSet default/behind is left out: ") {
		t.Fatalf("notes = %q", p.Notes)
	}

	if r := e.do("POST", "/api/v1/tracks", "jane", body); r.status != http.StatusAccepted {
		t.Fatalf("status = %d: %s", r.status, r.body)
	}
	for _, k := range otherKinds {
		if got := e.remote.File(k.path); !strings.Contains(got, P+`automated: "false"`) || strings.Contains(got, "$imagepolicy") {
			t.Errorf("%s:\n%s", k.kind, got)
		}
	}
	// The Deployment default/behind was not asked for and is as it was.
	if got := e.remote.File("apps/behind.yaml"); got != files["apps/behind.yaml"] {
		t.Errorf("the Deployment default/behind changed:\n%s", got)
	}
	msg := e.remote.Head().Message
	for _, want := range []string{"Workload: StatefulSet default/plain", "Workload: Deployment default/plain", "Workload: DaemonSet default/agent", "Workload: CronJob default/nightly"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	e.syncKinds("apps/plain-sts.yaml", "apps/agent.yaml", "apps/nightly.yaml", "apps/plain.yaml")
	for _, k := range otherKinds {
		if w, _ := e.row("jane", k.kind, "default", k.name); !w.Tracked || w.Automated || w.Trail == nil || w.Trail.Action != "track" {
			t.Errorf("%s after: tracked %v, automated %v, trail %+v", k.kind, w.Tracked, w.Automated, w.Trail)
		}
	}
}

// sec is n seconds after base.
func sec(base time.Time, n int) time.Time { return base.Add(time.Duration(n) * time.Second) }

// setTag asks for a tag by hand and plays Flux as far as the apply: the
// trail is then at its rollout.
func (e *env) setTag(kind, name, path, tag string, base time.Time) {
	e.t.Helper()
	e.now = base
	r := e.do("POST", ofKind(image(name), kind), "jane", map[string]any{"container": "app", "tag": tag})
	if r.status != http.StatusAccepted {
		e.t.Fatalf("status = %d: %s", r.status, r.body)
	}
	sha := e.remote.SHA()
	e.fetched(sha, sec(base, 1))
	e.applied("apps", sha, sec(base, 2))
	// Applied: the object holds the tag.
	want := fluxtest.Object(e.t, e.remote.File(path))
	fluxtest.RunKind(e.t, e.c, kind, client.ObjectKeyFromObject(want), "app", flux.PodSpecOf(want).Containers[0].Image)
}

// Spec: WEB-28 WEB-24 — when a pod workload's part of the rollout ends
// depends on its kind.
func TestRolloutByKind(t *testing.T) {
	ctx := context.Background()

	t.Run("WEB-28 a StatefulSet ends when its pods are of the update revision and ready", func(t *testing.T) {
		e := newKindsEnv(t)
		base := e.now.Add(time.Minute).Truncate(time.Second)
		key := types.NamespacedName{Namespace: "default", Name: "plain"}
		// It was rolled out long before anyone asked.
		fluxtest.RolledOut(t, e.c, flux.KindStatefulSet, key)
		e.setTag(flux.KindStatefulSet, "plain", "apps/plain-sts.yaml", "1.0.1", base)

		var sts appsv1.StatefulSet
		if err := e.c.Get(ctx, key, &sts); err != nil {
			t.Fatal(err)
		}
		// The controller has made the new revision and replaced no pod yet.
		sts.Status.UpdateRevision = "plain-2"
		if err := e.c.Status().Update(ctx, &sts); err != nil {
			t.Fatal(err)
		}
		tr := e.trailOfKind(flux.KindStatefulSet, "plain", sec(base, 3))
		if got := shape(tr); !strings.HasSuffix(got, "apply rollout[rollout…]…") {
			t.Fatalf("ended while the revisions differ: %s", got)
		}
		if part := tr.Steps[len(tr.Steps)-1].Steps[0]; part.Of != "StatefulSet default/plain" {
			t.Fatalf("part = %+v", part)
		}
		// The new pod is not ready yet.
		sts.Status.CurrentRevision, sts.Status.ReadyReplicas = "plain-2", 0
		if err := e.c.Status().Update(ctx, &sts); err != nil {
			t.Fatal(err)
		}
		if got := shape(e.trailOfKind(flux.KindStatefulSet, "plain", sec(base, 4))); !strings.HasSuffix(got, "rollout[rollout…]…") {
			t.Fatalf("ended before the pod was ready: %s", got)
		}
		fluxtest.RolledOut(t, e.c, flux.KindStatefulSet, key)
		tr = e.trailOfKind(flux.KindStatefulSet, "plain", sec(base, 6))
		part := tr.Steps[len(tr.Steps)-1].Steps[0]
		// A StatefulSet does not say when: the end is when flux-retro saw it.
		if got := shape(tr); !strings.HasSuffix(got, "rollout[rollout]") || tr.Outcome != TrailLive || part.Note != "" || !part.End.Equal(sec(base, 6)) {
			t.Fatalf("steps = %s, outcome %q, part %+v", got, tr.Outcome, part)
		}
		// The Deployment of the same name has no part in it.
		if d, _ := e.row("jane", flux.KindDeployment, "default", "plain"); d.Trail != nil {
			t.Errorf("the Deployment has a trail: %+v", d.Trail)
		}
	})

	t.Run("WEB-28 a DaemonSet ends when every scheduled pod is updated and available", func(t *testing.T) {
		e := newKindsEnv(t)
		base := e.now.Add(time.Minute).Truncate(time.Second)
		key := types.NamespacedName{Namespace: "default", Name: "agent"}
		e.setTag(flux.KindDaemonSet, "agent", "apps/agent.yaml", "1.1.0", base)

		var ds appsv1.DaemonSet
		if err := e.c.Get(ctx, key, &ds); err != nil {
			t.Fatal(err)
		}
		// Two nodes: both pods updated, one not available yet.
		ds.Status = appsv1.DaemonSetStatus{DesiredNumberScheduled: 2, CurrentNumberScheduled: 2, UpdatedNumberScheduled: 2, NumberReady: 1, NumberAvailable: 1}
		if err := e.c.Status().Update(ctx, &ds); err != nil {
			t.Fatal(err)
		}
		if got := shape(e.trailOfKind(flux.KindDaemonSet, "agent", sec(base, 3))); !strings.HasSuffix(got, "rollout[rollout…]…") {
			t.Fatalf("ended with a node unavailable: %s", got)
		}
		ds.Status.UpdatedNumberScheduled, ds.Status.NumberAvailable = 1, 2
		if err := e.c.Status().Update(ctx, &ds); err != nil {
			t.Fatal(err)
		}
		if got := shape(e.trailOfKind(flux.KindDaemonSet, "agent", sec(base, 4))); !strings.HasSuffix(got, "rollout[rollout…]…") {
			t.Fatalf("ended with a pod not updated: %s", got)
		}
		ds.Status.UpdatedNumberScheduled = 2
		if err := e.c.Status().Update(ctx, &ds); err != nil {
			t.Fatal(err)
		}
		tr := e.trailOfKind(flux.KindDaemonSet, "agent", sec(base, 5))
		part := tr.Steps[len(tr.Steps)-1].Steps[0]
		if got := shape(tr); !strings.HasSuffix(got, "rollout[rollout]") || tr.Outcome != TrailLive || part.Of != "DaemonSet default/agent" {
			t.Fatalf("steps = %s, outcome %q, part %+v", got, tr.Outcome, part)
		}
	})

	t.Run("WEB-28 a CronJob ends once it holds the version: its next run uses it", func(t *testing.T) {
		e := newKindsEnv(t)
		base := e.now.Add(time.Minute).Truncate(time.Second)
		e.now = base
		r := e.do("POST", ofKind(image("nightly"), flux.KindCronJob), "jane", map[string]any{"container": "app", "tag": "1.2.0"})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		sha := e.remote.SHA()
		e.fetched(sha, sec(base, 1))
		e.applied("apps", sha, sec(base, 2))
		// Git is applied by the Kustomization's word, and the object is the old one.
		if got := shape(e.trailOfKind(flux.KindCronJob, "nightly", sec(base, 3))); !strings.HasSuffix(got, "rollout[rollout…]…") {
			t.Fatalf("ended before the object held the version: %s", got)
		}
		fluxtest.RunKind(t, e.c, flux.KindCronJob, types.NamespacedName{Namespace: "default", Name: "nightly"}, "app", "ghcr.io/acme/job:1.2.0")
		tr := e.trailOfKind(flux.KindCronJob, "nightly", sec(base, 4))
		part := tr.Steps[len(tr.Steps)-1].Steps[0]
		if got := shape(tr); !strings.HasSuffix(got, "rollout[rollout(next-run)]") || tr.Outcome != TrailLive {
			t.Fatalf("steps = %s, outcome %q", got, tr.Outcome)
		}
		if part.Of != "CronJob default/nightly" || part.Note != NoteNextRun || !part.End.Equal(sec(base, 4)) {
			t.Fatalf("part = %+v", part)
		}
	})

	t.Run("WEB-28 pods replaced only when deleted are not waited for", func(t *testing.T) {
		e := newKindsEnv(t)
		base := e.now.Add(time.Minute).Truncate(time.Second)
		e.setTag(flux.KindStatefulSet, "held", "apps/held.yaml", "1.0.1", base)
		tr := e.trailOfKind(flux.KindStatefulSet, "held", sec(base, 3))
		part := tr.Steps[len(tr.Steps)-1].Steps[0]
		if got := shape(tr); !strings.HasSuffix(got, "rollout[rollout(manual)]") || tr.Outcome != TrailLive || part.Note != NoteManual {
			t.Fatalf("steps = %s, outcome %q, part %+v", got, tr.Outcome, part)
		}
	})

	t.Run("WEB-28 what ends each kind's part", func(t *testing.T) {
		two, one, zero := int32(2), int32(1), int32(0)
		for _, c := range []struct {
			name string
			obj  client.Object
			note string
			done bool
		}{
			{"a StatefulSet of an older generation", &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Generation: 2},
				Status:     appsv1.StatefulSetStatus{ObservedGeneration: 1, ReadyReplicas: 1, CurrentRevision: "a", UpdateRevision: "a"},
			}, "", false},
			{"a StatefulSet with a replica not ready", &appsv1.StatefulSet{
				Spec:   appsv1.StatefulSetSpec{Replicas: &two},
				Status: appsv1.StatefulSetStatus{ReadyReplicas: 1, CurrentRevision: "a", UpdateRevision: "a"},
			}, "", false},
			{"a StatefulSet scaled to none", &appsv1.StatefulSet{
				Spec:   appsv1.StatefulSetSpec{Replicas: &zero},
				Status: appsv1.StatefulSetStatus{CurrentRevision: "a", UpdateRevision: "a"},
			}, "", true},
			{"a StatefulSet with a partition", &appsv1.StatefulSet{
				Spec: appsv1.StatefulSetSpec{UpdateStrategy: appsv1.StatefulSetUpdateStrategy{
					Type: appsv1.RollingUpdateStatefulSetStrategyType, RollingUpdate: &appsv1.RollingUpdateStatefulSetStrategy{Partition: &one}}},
				Status: appsv1.StatefulSetStatus{CurrentRevision: "a", UpdateRevision: "b"},
			}, NoteManual, true},
			{"a StatefulSet with partition 0", &appsv1.StatefulSet{
				Spec: appsv1.StatefulSetSpec{UpdateStrategy: appsv1.StatefulSetUpdateStrategy{
					Type: appsv1.RollingUpdateStatefulSetStrategyType, RollingUpdate: &appsv1.RollingUpdateStatefulSetStrategy{Partition: &zero}}},
				Status: appsv1.StatefulSetStatus{ReadyReplicas: 1, CurrentRevision: "a", UpdateRevision: "b"},
			}, "", false},
			{"a DaemonSet on no node", &appsv1.DaemonSet{}, "", true},
			{"a DaemonSet of an older generation", &appsv1.DaemonSet{
				ObjectMeta: metav1.ObjectMeta{Generation: 3},
				Status:     appsv1.DaemonSetStatus{ObservedGeneration: 2},
			}, "", false},
			{"a DaemonSet that updates on delete", &appsv1.DaemonSet{
				Spec:   appsv1.DaemonSetSpec{UpdateStrategy: appsv1.DaemonSetUpdateStrategy{Type: appsv1.OnDeleteDaemonSetStrategyType}},
				Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 3},
			}, NoteManual, true},
			{"a suspended CronJob", &batchv1.CronJob{Spec: batchv1.CronJobSpec{Suspend: new(bool)}}, NoteNextRun, true},
		} {
			if _, note, done := rolledOut(c.obj); note != c.note || done != c.done {
				t.Errorf("%s: note %q, done %v; want %q, %v", c.name, note, done, c.note, c.done)
			}
		}
	})
}

// newRenderedEnv is a cluster whose HelmRelease releases/podinfo, with its
// chart, renders one pod workload of the given kind, default/chart.
func newRenderedEnv(t *testing.T, kind, chart, release string) *env {
	t.Helper()
	e := newEnv(t)
	e.remote.Push("add a release and its chart", map[string]string{chartFile: release, releaseChartFile: chart})
	hr := fluxtest.HelmRelease(t, release)
	for _, o := range []client.Object{
		hr, fluxtest.Chart(t, chart),
		fluxtest.RenderedObject(t, hr, podManifest(kind, "chart", "ghcr.io/stefanprodan/podinfo:6.5.0")),
	} {
		if err := e.c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())
	return e
}

// Spec: WEB-28 WEB-24 — a pod workload of any kind that a chart renders is
// looked at after its release has upgraded.
func TestRenderedDaemonSetWaitsForItsRelease(t *testing.T) {
	e := newRenderedEnv(t, flux.KindDaemonSet, releaseChartManifest(`tag: "6.5.0"`), ledRelease("6.5.0"))
	base := e.now.Add(time.Minute).Truncate(time.Second)
	e.now = base
	key := types.NamespacedName{Namespace: "default", Name: "chart"}
	release := types.NamespacedName{Namespace: "releases", Name: "podinfo"}
	// The DaemonSet has run its pods since long before anyone asked.
	fluxtest.RolledOut(t, e.c, flux.KindDaemonSet, key)
	e.upgraded(release, "6.5.0", base.Add(-time.Hour), base.Add(-time.Hour))

	r := e.do("POST", ofKind(image("chart"), flux.KindDaemonSet), "jane", map[string]any{"container": "app", "tag": "6.6.0"})
	if r.status != http.StatusAccepted {
		t.Fatalf("status = %d: %s", r.status, r.body)
	}
	if got, want := e.remote.File(chartFile), ledRelease("6.6.0"); got != want {
		t.Fatalf("the release's values:\n%s", got)
	}
	sha := e.remote.SHA()
	e.syncReleaseAndChart()
	e.fetched(sha, sec(base, 1))
	e.applied("apps", sha, sec(base, 2))
	tr := e.trailOfKind(flux.KindDaemonSet, "chart", sec(base, 3))
	if got := shape(tr); !strings.HasSuffix(got, "apply rollout[rollout… rollout…]…") {
		t.Fatalf("steps = %s", got)
	}
	parts := tr.Steps[len(tr.Steps)-1].Steps
	if parts[0].Of != "HelmRelease releases/podinfo" || parts[1].Of != "DaemonSet default/chart" {
		t.Fatalf("parts = %+v", parts)
	}
	// Helm changes the DaemonSet, whose status still says rolled out, and
	// has not said it is done.
	e.upgraded(release, "6.5.0", sec(base, 3), time.Time{})
	fluxtest.RunKind(t, e.c, flux.KindDaemonSet, key, "app", "ghcr.io/stefanprodan/podinfo:6.6.0")
	if got := shape(e.trailOfKind(flux.KindDaemonSet, "chart", sec(base, 4))); !strings.HasSuffix(got, "rollout[rollout… rollout…]…") {
		t.Fatalf("a part ended before the release said it was done: %s", got)
	}
	e.upgraded(release, "6.5.0", sec(base, 3), sec(base, 6))
	tr = e.trailOfKind(flux.KindDaemonSet, "chart", sec(base, 7))
	if got := shape(tr); !strings.HasSuffix(got, "rollout[rollout rollout]") || tr.Outcome != TrailLive {
		t.Fatalf("steps = %s, outcome %q", got, tr.Outcome)
	}
}

// Spec: WEB-19 WEB-20 WEB-21 WEB-22 AUTHZ-5 — a HelmRelease that renders
// only a StatefulSet is upgraded one way, as one that renders a Deployment.
func TestReleaseRenderingAStatefulSet(t *testing.T) {
	const marker = `6.5.0 # {"$imagepolicy": "default:chart-app.statefulset:tag"}`
	e := newRenderedEnv(t, flux.KindStatefulSet, releaseChartManifest(`tag: "6.5.0"`), ledRelease("6.5.0"))
	chartPath := ofKind(auto("podinfo-chart"), flux.KindChart)
	stsPath := ofKind(auto("chart"), flux.KindStatefulSet)

	t.Run("WEB-19 a rendered StatefulSet names its release's chart and where its image is decided", func(t *testing.T) {
		w, ok := e.row("jane", flux.KindStatefulSet, "default", "chart")
		if !ok || w.Source.HelmRelease != "releases/podinfo" || w.Chart == nil || w.Chart.Name != "podinfo-chart" {
			t.Fatalf("row = %+v, chart %+v", w, w.Chart)
		}
		if c := w.Containers[0]; c.Pin != "tag" || c.ChartDefault {
			t.Errorf("container = %+v", c)
		}
	})

	t.Run("AUTHZ-5 patching the StatefulSet is not enough: the HelmRelease is what changes", func(t *testing.T) {
		// Cora may patch every kind of workload and no HelmRelease.
		if w, ok := e.row("cora", flux.KindStatefulSet, "default", "chart"); !ok || w.CanWrite {
			t.Fatalf("cora: listed %v, canWrite %v", ok, w.CanWrite)
		}
		if w, _ := e.row("jane", flux.KindStatefulSet, "default", "chart"); !w.CanWrite {
			t.Fatal("jane may not write it")
		}
		r := e.do("PUT", stsPath, "cora", map[string]any{"automated": false})
		if r.status != http.StatusForbidden || !strings.Contains(string(r.body), "HelmRelease releases/podinfo, which renders StatefulSet default/chart") {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})

	t.Run("WEB-20 with the chart not automated, an image tag may be", func(t *testing.T) {
		r := e.do("PUT", stsPath, "jane", map[string]any{"automated": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), ledRelease(marker, P+`automated: "true"`); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		e.syncReleaseAndChart()
	})

	t.Run("WEB-21 automating the chart ends the image tag automation in the same commit", func(t *testing.T) {
		r := e.do("PUT", chartPath, "jane", map[string]any{"automated": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), ledRelease("6.5.0", P+`automated: "false"`); got != want {
			t.Fatalf("release: the marker and the automation should be gone:\n%s", got)
		}
		msg := e.remote.Head().Message
		for _, want := range []string{
			"automate chart default/podinfo-chart, not the image tag of releases/podinfo",
			"Workload: OCIRepository default/podinfo-chart", "Workload: StatefulSet default/chart",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("message lacks %q:\n%s", want, msg)
			}
		}
		e.syncReleaseAndChart()
	})

	t.Run("WEB-20 with the chart automated, an image tag is not automated as well", func(t *testing.T) {
		r := e.do("PUT", stsPath, "jane", map[string]any{"automated": true})
		if r.status != http.StatusConflict || r.errorCode(t) != "ChartAutomated" {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
	})

	t.Run("WEB-22 the chart takes the image over", func(t *testing.T) {
		r := e.do("PUT", chartPath, "jane", map[string]any{"automated": true, "unpin": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), unpinned(); got != want {
			t.Fatalf("release: the tag and the annotations should be gone:\n%s", got)
		}
		if msg := e.remote.Head().Message; !strings.Contains(msg, "let chart default/podinfo-chart decide the image of releases/podinfo") {
			t.Errorf("message:\n%s", msg)
		}
	})
}

// Spec: DSC-17 FLX-21 — one line of a release's values that a StatefulSet
// and a Deployment both run has one policy: that of the first by name,
// whatever its kind.
func TestSharedLineAcrossKinds(t *testing.T) {
	e := newEnv(t)
	release := chartRelease("6.5.0", P+`automated: "false"`)
	e.remote.Push("add a HelmRelease", map[string]string{chartFile: release})
	hr := fluxtest.HelmRelease(t, release)
	for _, o := range []client.Object{
		hr,
		fluxtest.RenderedObject(t, hr, podManifest(flux.KindStatefulSet, "alpha", "ghcr.io/stefanprodan/podinfo:6.5.0")),
		fluxtest.RenderedObject(t, hr, manifest("beta", "default", "ghcr.io/stefanprodan/podinfo:6.5.0")),
	} {
		if err := e.c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())

	holder, _ := e.row("jane", flux.KindStatefulSet, "default", "alpha")
	sharer, _ := e.row("jane", flux.KindDeployment, "default", "beta")
	if len(holder.Containers) != 1 || holder.Containers[0].SharedWith != "" {
		t.Fatalf("the StatefulSet's line = %+v", holder.Containers)
	}
	if len(sharer.Containers) != 1 || sharer.Containers[0].SharedWith != "statefulset alpha/app" {
		t.Fatalf("the Deployment's line = %+v", sharer.Containers)
	}
	// Who holds the line does not depend on who looks: pat sees no
	// StatefulSet (AUTHZ-7), and the Deployment still has no policy of its own.
	if _, ok := e.row("pat", flux.KindStatefulSet, "default", "alpha"); ok {
		t.Fatal("pat sees the StatefulSet")
	}
	if mine, _ := e.row("pat", flux.KindDeployment, "default", "beta"); len(mine.Containers) != 1 || mine.Containers[0].SharedWith != "statefulset alpha/app" {
		t.Fatalf("the Deployment's line as pat sees it = %+v", mine.Containers)
	}
	// Automating through either names the holder's policy in the marker.
	r := e.do("PUT", auto("beta"), "jane", map[string]any{"automated": true})
	if r.status != http.StatusAccepted {
		t.Fatalf("status = %d: %s", r.status, r.body)
	}
	want := chartRelease(`6.5.0 # {"$imagepolicy": "default:alpha-app.statefulset:tag"}`, P+`automated: "true"`)
	if got := e.remote.File(chartFile); got != want {
		t.Fatalf("remote file:\n%s", got)
	}
}

// newMixedReleaseEnv is a cluster whose HelmRelease releases/podinfo, with
// its chart, renders StatefulSet default/a-db and Deployment default/b-web,
// running the given images. By name the StatefulSet comes first.
func newMixedReleaseEnv(t *testing.T, db, web string) *env {
	t.Helper()
	e := newEnv(t)
	release, chart := ledRelease("6.5.0"), releaseChartManifest(`tag: "6.5.0"`)
	e.remote.Push("add a release and its chart", map[string]string{chartFile: release, releaseChartFile: chart})
	hr := fluxtest.HelmRelease(t, release)
	for _, o := range []client.Object{
		hr, fluxtest.Chart(t, chart),
		fluxtest.RenderedObject(t, hr, podManifest(flux.KindStatefulSet, "a-db", db)),
		fluxtest.RenderedObject(t, hr, manifest("b-web", "default", web)),
	} {
		if err := e.c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())
	return e
}

// chartPlan is the one plan of a dry run of automating the release's chart.
func (e *env) chartPlan(user string, body map[string]any) Plan {
	e.t.Helper()
	r := e.do("PUT", ofKind(auto("podinfo-chart"), flux.KindChart)+"&dryRun=true", user, body)
	if r.status != http.StatusOK {
		e.t.Fatalf("status = %d: %s", r.status, r.body)
	}
	var out struct{ Plans []Plan }
	decodeInto(e.t, r, &out)
	if len(out.Plans) != 1 {
		e.t.Fatalf("plans = %+v", out.Plans)
	}
	return out.Plans[0]
}

// Spec: WEB-21 WEB-22 AUTHZ-7 — any workload a release renders that the
// user may see and change carries the change of the release's annotations,
// whatever comes first by name, and the plan names none the user may not see.
func TestReleaseRenderingKindsTheUserMayNotSee(t *testing.T) {
	chartPath := ofKind(auto("podinfo-chart"), flux.KindChart)

	t.Run("WEB-21 WEB-22 a Deployment carries the release's change when the StatefulSet before it is not seen", func(t *testing.T) {
		e := newMixedReleaseEnv(t, "ghcr.io/acme/proxy:1.0.0", "ghcr.io/stefanprodan/podinfo:6.5.0")
		if r := e.do("PUT", auto("b-web"), "jane", map[string]any{"automated": true}); r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		e.syncReleaseAndChart()
		// Ivy may change the chart, the HelmRelease and the Deployment, and
		// sees no StatefulSet.
		p := e.chartPlan("ivy", map[string]any{"automated": true})
		if len(p.Notes) != 0 {
			t.Errorf("notes = %q", p.Notes)
		}
		if !strings.Contains(p.Subject, "not the image tag of releases/podinfo") {
			t.Errorf("subject = %q", p.Subject)
		}
		r := e.do("PUT", chartPath, "ivy", map[string]any{"automated": true, "unpin": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got, want := e.remote.File(chartFile), unpinned(); got != want {
			t.Fatalf("release: the tag and the annotations should be gone:\n%s", got)
		}
		msg := e.remote.Head().Message
		if !strings.Contains(msg, "Workload: Deployment default/b-web") || strings.Contains(msg, "a-db") {
			t.Errorf("message:\n%s", msg)
		}
	})

	t.Run("AUTHZ-7 WEB-21 WEB-22 the plan does not name a workload the user may not see", func(t *testing.T) {
		e := newMixedReleaseEnv(t, "ghcr.io/stefanprodan/podinfo:6.5.0", "ghcr.io/acme/proxy:1.0.0")
		if r := e.do("PUT", ofKind(auto("a-db"), flux.KindStatefulSet), "jane", map[string]any{"automated": true}); r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		e.syncReleaseAndChart()
		p := e.chartPlan("ivy", map[string]any{"automated": true, "unpin": true})
		if len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "HelmRelease releases/podinfo") || !strings.Contains(p.Notes[0], "may not see") {
			t.Fatalf("notes = %q", p.Notes)
		}
		for _, hidden := range []string{"a-db", "StatefulSet", "stefanprodan"} {
			if strings.Contains(p.Notes[0], hidden) {
				t.Errorf("the note names %q: %q", hidden, p.Notes[0])
			}
		}
		// The tag stays, so the release stays tracked; its automation ends.
		if !strings.Contains(p.Subject, "not the image tag of releases/podinfo") || strings.Contains(p.Subject, "decide") {
			t.Errorf("subject = %q", p.Subject)
		}
		r := e.do("PUT", chartPath, "ivy", map[string]any{"automated": true, "unpin": true})
		if r.status != http.StatusAccepted {
			t.Fatalf("status = %d: %s", r.status, r.body)
		}
		if got := e.remote.File(chartFile); !strings.Contains(got, P+`automated: "false"`) || !strings.Contains(got, "tag: 6.5.0") {
			t.Fatalf("release:\n%s", got)
		}
	})
}

// Spec: DSC-21 WEB-25 UI-27 — a controller of a Flux that `flux bootstrap`
// installed is a row that cannot be changed, and tracking many leaves it out.
func TestBootstrappedFluxRow(t *testing.T) {
	e := newEnv(t)
	// As gotk-components.yaml declares it, committed and applied by a
	// Kustomization.
	m := strings.Replace(manifest("source-controller", "default", "ghcr.io/fluxcd/source-controller:v1.4.1"),
		"metadata:\n", "metadata:\n  labels:\n    app.kubernetes.io/part-of: flux\n", 1)
	e.remote.Push("add flux", map[string]string{"apps/gotk-components.yaml": m})
	d := fluxtest.Deployment(t, m)
	if d.Labels[flux.PartOfLabel] != "flux" {
		t.Fatalf("labels = %v", d.Labels)
	}
	if err := e.c.Create(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	fluxtest.Sync(t, e.c, e.remote.SHA())

	t.Run("DSC-21 the row says Flux was installed by flux bootstrap", func(t *testing.T) {
		w, ok := e.row("jane", flux.KindDeployment, "default", "source-controller")
		if !ok || w.Source.Writable || w.Source.Reason != flux.ReasonFluxBootstrap || !strings.Contains(w.Source.Message, "flux bootstrap") {
			t.Fatalf("row = %+v", w.Source)
		}
	})
	t.Run("DSC-21 it is not tracked or automated from here", func(t *testing.T) {
		n := e.remote.Commits()
		for _, automated := range []bool{false, true} {
			r := e.do("PUT", auto("source-controller"), "jane", map[string]any{"automated": automated})
			if r.status != http.StatusConflict || r.errorCode(t) != flux.ReasonFluxBootstrap {
				t.Errorf("automated %v: %d %s", automated, r.status, r.body)
			}
		}
		if e.remote.Commits() != n {
			t.Fatal("a commit was made")
		}
	})
	t.Run("DSC-21 WEB-25 tracking many refuses it", func(t *testing.T) {
		n := e.remote.Commits()
		r := e.do("POST", "/api/v1/tracks", "jane", tracks(named("default", "plain"), named("default", "source-controller")))
		if r.status != http.StatusConflict || r.errorCode(t) != flux.ReasonFluxBootstrap || e.remote.Commits() != n {
			t.Fatalf("%d %s", r.status, r.body)
		}
	})

	t.Run("DSC-21 WEB-5 what a release before 0.3.1 put on one can be taken out", func(t *testing.T) {
		const file = "apps/notify.yaml"
		boot := func(image string, ann ...string) string {
			return strings.Replace(manifest("notify-controller", "default", image, ann...),
				"metadata:\n", "metadata:\n  labels:\n    app.kubernetes.io/part-of: flux\n", 1)
		}
		plain := boot("ghcr.io/fluxcd/notification-controller:v1.4.0")
		old := boot(`ghcr.io/fluxcd/notification-controller:v1.4.0 # {"$imagepolicy": "default:notify-controller-app"}`, P+`automated: "true"`)
		e.remote.Push("as 0.3.0 left it", map[string]string{file: old})
		d := fluxtest.Deployment(t, old)
		if err := e.c.Create(t.Context(), d); err != nil {
			t.Fatal(err)
		}
		fluxtest.Sync(t, e.c, e.remote.SHA())

		w, ok := e.row("jane", flux.KindDeployment, "default", "notify-controller")
		if !ok || w.Source.Writable || w.Source.Reason != flux.ReasonFluxBootstrap || !w.Source.Undoable {
			t.Fatalf("row = %+v", w.Source)
		}
		n := e.remote.Commits()
		if r := e.do("PUT", auto("notify-controller"), "jane", map[string]any{"automated": false}); r.status != http.StatusConflict {
			t.Errorf("stop automating: %d %s", r.status, r.body)
		}
		if e.remote.Commits() != n {
			t.Fatal("a commit was made")
		}
		r := e.do("DELETE", auto("notify-controller"), "jane", nil)
		if r.status != http.StatusAccepted {
			t.Fatalf("untrack: %d %s", r.status, r.body)
		}
		if got := e.remote.File(file); got != plain {
			t.Fatalf("remote file:\n%s", got)
		}
	})
}
