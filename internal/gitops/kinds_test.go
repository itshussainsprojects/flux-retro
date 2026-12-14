package gitops

import (
	"context"
	"strings"
	"testing"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/locate"
)

const cronManifest = `# The nightly report.
apiVersion: batch/v1
kind: CronJob
metadata:
  name: nightly
  namespace: default
spec:
  schedule: "0 3 * * *"   # every night
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: OnFailure
          containers:
            - name: app
              image: ghcr.io/acme/report:2.1.0
`

// A Deployment of the same name, in the same directory.
const cronNamesake = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: nightly
  namespace: default
spec:
  template:
    spec:
      containers:
        - name: app
          image: ghcr.io/acme/report:2.1.0
`

// Spec: GIT-10 GIT-11 LOC-19 — the writer changes a CronJob's manifest under
// its job template, and nothing of a Deployment of the same name.
func TestCronJobManifest(t *testing.T) {
	ctx := context.Background()
	r := newRemote(t, map[string]string{"apps/nightly.yaml": cronManifest, "apps/deployment.yaml": cronNamesake})
	w := newWriter(t)
	tgt := Target{Repo: ref(r), Source: locate.Source{Path: "./apps"}, Kind: locate.KindCronJob, Namespace: "default", Name: "nightly"}
	const marked = `report:2.1.0 # {"$imagepolicy": "default:nightly-app.cronjob"}`
	annotated := strings.Replace(cronManifest, "  namespace: default\n", "  namespace: default\n  annotations:\n"+
		"    image-automation.fluxcd.io/automated: \"true\"\n", 1)

	t.Run("GIT-10 LOC-19 the annotation and the marker land in the CronJob", func(t *testing.T) {
		ch := annotations.Config{}.Render(true, nil)
		out, err := w.Apply(ctx, tgt, Edit{
			Annotations: &ch,
			Markers:     []MarkerChange{{Container: "app", Policy: "nightly-app.cronjob", Present: true}},
			LiveImages:  map[string]string{"app": "ghcr.io/acme/report:2.1.0"},
		}, Commit{Subject: "automate cronjob default/nightly", Body: []string{"Workload: CronJob default/nightly"}})
		if err != nil || !out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		// Every other byte is as it was: the comments, the quoting, the order.
		if got, want := r.File("apps/nightly.yaml"), strings.Replace(annotated, "report:2.1.0", marked, 1); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
		if got := r.File("apps/deployment.yaml"); got != cronNamesake {
			t.Fatalf("the Deployment of the same name changed:\n%s", got)
		}
	})
	t.Run("GIT-11 LOC-19 a tag is set under the job template", func(t *testing.T) {
		out, err := w.Apply(ctx, tgt, Edit{Tag: &TagChange{Container: "app", Tag: "2.2.0"}}, Commit{Subject: "release cronjob default/nightly"})
		if err != nil || !out.Changed || len(out.Problems) != 0 {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		want := strings.Replace(annotated, "report:2.1.0", strings.Replace(marked, "2.1.0", "2.2.0", 1), 1)
		if got := r.File("apps/nightly.yaml"); got != want {
			t.Fatalf("remote file:\n%s", got)
		}
	})
	t.Run("GIT-10 LOC-19 untracking restores the file", func(t *testing.T) {
		out, err := w.Apply(ctx, tgt, Edit{
			Untrack: true,
			Markers: []MarkerChange{{Container: "app", Policy: "nightly-app.cronjob", Present: false}},
		}, Commit{Subject: "untrack cronjob default/nightly"})
		if err != nil || !out.Changed {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
		if got := r.File("apps/nightly.yaml"); got != strings.Replace(cronManifest, "2.1.0", "2.2.0", 1) {
			t.Fatalf("remote file:\n%s", got)
		}
	})
	t.Run("GIT-12 LOC-4 a kind Git does not declare under that name is not found", func(t *testing.T) {
		sts := tgt
		sts.Kind = locate.KindStatefulSet
		out, err := w.Check(ctx, sts, Edit{Markers: []MarkerChange{{Container: "app", Policy: "nightly-app.statefulset", Present: true}}}, "")
		if err != nil || len(out.Problems) != 1 || out.Problems[0].Reason != locate.ReasonManifestNotFound {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	})
}

// Spec: GIT-14 LOC-4 — in a change of several workloads, a problem names the
// one it is about, also where two of them share a name.
func TestProblemsNameTheKind(t *testing.T) {
	ctx := context.Background()
	// Git declares the Deployment and not the CronJob's container "job".
	r := newRemote(t, map[string]string{"apps/nightly.yaml": cronManifest, "apps/deployment.yaml": cronNamesake})
	w := newWriter(t)
	deployment := Target{Repo: ref(r), Source: locate.Source{Path: "./apps"}, Namespace: "default", Name: "nightly"}
	cron := deployment
	cron.Kind = locate.KindCronJob
	if deployment.Label() != "default/nightly" || cron.Label() != "default/CronJob/nightly" {
		t.Fatalf("labels: %q, %q", deployment.Label(), cron.Label())
	}
	for kind, want := range map[string]string{
		locate.KindDeployment: "default/nightly", locate.KindStatefulSet: "default/StatefulSet/nightly",
		locate.KindDaemonSet: "default/DaemonSet/nightly", locate.KindOCIRepository: "default/nightly", locate.KindFluxInstance: "default/nightly",
	} {
		named := deployment
		named.Kind = kind
		if named.Label() != want {
			t.Errorf("%s: label %q, want %q", kind, named.Label(), want)
		}
	}

	ch := annotations.Config{}.Render(false, nil)
	steps := []Step{
		{Target: deployment, Edit: Edit{Annotations: &ch}},
		{Target: cron, Edit: Edit{Annotations: &ch, Markers: []MarkerChange{{Container: "job", Policy: "nightly-job.cronjob", Present: true}}}},
	}
	out, err := w.CheckAll(ctx, steps, "")
	if err != nil || len(out.Problems) != 1 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	if p := out.Problems[0]; p.Workload != "default/CronJob/nightly" || p.Reason != locate.ReasonContainerNotFound {
		t.Fatalf("problem = %+v", p)
	}
	// Without the one that cannot be edited, the other is: both in one commit
	// when both can.
	steps[1].Edit.Markers = nil
	res, err := w.ApplyAll(ctx, steps, Commit{Subject: "track 2 workloads"})
	if err != nil || !res.Changed || len(res.Problems) != 0 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	for _, file := range []string{"apps/nightly.yaml", "apps/deployment.yaml"} {
		if !strings.Contains(r.File(file), `image-automation.fluxcd.io/automated: "false"`) {
			t.Errorf("%s was not annotated:\n%s", file, r.File(file))
		}
	}
}
