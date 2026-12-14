package locate

import (
	"strings"
	"testing"
)

// as rewrites the Deployment manifest of deploy into one of another kind
// with a pod template of the same shape.
func as(kind, manifest string) string {
	return strings.Replace(manifest, "kind: Deployment", "kind: "+kind, 1)
}

// cronJob is a CronJob with the containers of deploy.
func cronJob(name, namespace, image string) string {
	ns := ""
	if namespace != "" {
		ns = "\n  namespace: " + namespace
	}
	return `apiVersion: batch/v1
kind: CronJob
metadata:
  name: ` + name + ns + `
  annotations:
    team: web
spec:
  schedule: "0 3 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: OnFailure
          initContainers:
            - name: init
              image: busybox:1.36
          containers:
            - name: app
              image: ` + image + `
`
}

const cronPatch = `apiVersion: batch/v1
kind: CronJob
metadata:
  name: nightly
spec:
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - name: app
              image: ghcr.io/acme/report:2.9.9
`

func web(kind string) Workload {
	return Workload{Kind: kind, Namespace: "default", Name: "web", Containers: []string{"app"}}
}

// Spec: LOC-4 — a document matches by its kind and that kind's API version,
// so workloads of one name and different kinds are each found.
func TestMatchingByKind(t *testing.T) {
	files := map[string]string{
		"apps/deployment.yaml":  deploy("web", "default", "ghcr.io/acme/web:1.0.0"),
		"apps/statefulset.yaml": as(KindStatefulSet, deploy("web", "default", "ghcr.io/acme/web:2.0.0")),
		"apps/daemonset.yaml":   as(KindDaemonSet, deploy("web", "default", "ghcr.io/acme/web:3.0.0")),
		"apps/cronjob.yaml":     cronJob("web", "default", "ghcr.io/acme/web:4.0.0"),
	}
	t.Run("LOC-4 LOC-5 a Deployment and a StatefulSet of one name each resolve", func(t *testing.T) {
		for kind, want := range map[string][2]string{
			"":              {"apps/deployment.yaml", "1.0.0"},
			KindDeployment:  {"apps/deployment.yaml", "1.0.0"},
			KindStatefulSet: {"apps/statefulset.yaml", "2.0.0"},
			KindDaemonSet:   {"apps/daemonset.yaml", "3.0.0"},
			KindCronJob:     {"apps/cronjob.yaml", "4.0.0"},
		} {
			res, err := Find(tree(files), Source{Path: "apps"}, web(kind))
			if err != nil {
				t.Fatalf("%s: %v", kind, err)
			}
			if site := res.Sites["app"]; res.File != want[0] || site.File != want[0] || site.Tag != want[1] || site.Image != "ghcr.io/acme/web" {
				t.Errorf("%s: file %s, site %+v, errors %v", kind, res.File, site, res.Errors)
			}
			if res.Annotations["team"] != "web" {
				t.Errorf("%s: annotations = %v", kind, res.Annotations)
			}
		}
	})
	t.Run("LOC-4 the API version is the kind's own", func(t *testing.T) {
		for name, manifest := range map[string]string{
			"a CronJob of batch/v1beta1":    strings.Replace(cronJob("web", "default", "x:1"), "batch/v1", "batch/v1beta1", 1),
			"a CronJob of apps/v1":          strings.Replace(cronJob("web", "default", "x:1"), "batch/v1", "apps/v1", 1),
			"a StatefulSet of apps/v1beta2": strings.Replace(as(KindStatefulSet, deploy("web", "default", "x:1")), "apps/v1", "apps/v1beta2", 1),
			"a DaemonSet of extensions":     strings.Replace(as(KindDaemonSet, deploy("web", "default", "x:1")), "apps/v1", "extensions/v1beta1", 1),
		} {
			for _, kind := range []string{KindStatefulSet, KindDaemonSet, KindCronJob} {
				_, err := Find(tree(map[string]string{"apps/x.yaml": manifest}), Source{Path: "apps"}, web(kind))
				if err == nil || err.Reason != ReasonManifestNotFound {
					t.Errorf("%s, looked for as %s: %v", name, kind, err)
				}
			}
		}
	})
	t.Run("LOC-4 a kind that is not a workload's matches no document", func(t *testing.T) {
		for _, kind := range []string{"Job", "Pod", "ReplicaSet", "deployment"} {
			_, err := Find(tree(files), Source{Path: "apps"}, web(kind))
			wantReason(t, err, ReasonManifestNotFound)
			if !strings.Contains(err.Message, "no "+kind+" default/web") {
				t.Errorf("message = %s", err.Message)
			}
		}
	})
	t.Run("LOC-5 two documents of one kind are still ambiguous", func(t *testing.T) {
		twice := map[string]string{
			"apps/a.yaml": as(KindStatefulSet, deploy("web", "", "x:1")),
			"apps/b.yaml": as(KindStatefulSet, deploy("web", "default", "x:2")),
			"apps/c.yaml": deploy("web", "default", "x:3"),
		}
		_, err := Find(tree(twice), Source{Path: "apps"}, web(KindStatefulSet))
		wantReason(t, err, ReasonAmbiguousManifest)
		if strings.Contains(err.Message, "c.yaml") {
			t.Errorf("message = %s", err.Message)
		}
	})
}

// Spec: LOC-19 — a CronJob's containers are those of its job template.
func TestCronJob(t *testing.T) {
	nightly := Workload{Kind: KindCronJob, Namespace: "default", Name: "nightly", Containers: []string{"app", "init"}}
	base := func(kustomization string) map[string]string {
		return map[string]string{
			"kustomization.yaml": kustomization,
			"cron.yaml":          cronJob("nightly", "default", "ghcr.io/acme/report:2.1.0"),
			"patch.yaml":         cronPatch,
			// A patch that is right for a Deployment sets nothing of a CronJob.
			"template.yaml": strings.Replace(strings.Replace(smp, "name: podinfo", "name: nightly", 1), "kind: Deployment", "kind: CronJob", 1),
			"ops.yaml":      "- op: replace\n  path: /spec/jobTemplate/spec/template/spec/containers/0/image\n  value: x:1\n",
			"pod-ops.yaml":  "- op: replace\n  path: /spec/template/spec/containers/0/image\n  value: x:1\n",
		}
	}

	t.Run("LOC-6 LOC-19 the site is under spec.jobTemplate", func(t *testing.T) {
		res := find(t, map[string]string{"cron.yaml": cronJob("nightly", "default", "ghcr.io/acme/report:2.1.0")}, Source{}, nightly)
		site := res.Sites["app"]
		if got := site.Path.String(); got != ".spec.jobTemplate.spec.template.spec.containers[name=app].image" {
			t.Errorf("path = %s", got)
		}
		if site.File != "cron.yaml" || site.TagOnly || site.Image != "ghcr.io/acme/report" || site.Tag != "2.1.0" {
			t.Errorf("site = %+v", site)
		}
		if got := res.Sites["init"].Path.String(); got != ".spec.jobTemplate.spec.template.spec.initContainers[name=init].image" {
			t.Errorf("init path = %s", got)
		}
	})
	t.Run("LOC-19 a pod template of its own is not where a CronJob's containers are", func(t *testing.T) {
		shaped := strings.Replace(strings.Replace(deploy("nightly", "default", "x:1"), "kind: Deployment", "kind: CronJob", 1), "apps/v1", "batch/v1", 1)
		res := find(t, map[string]string{"cron.yaml": shaped}, Source{}, nightly)
		if res.Errors["app"] == nil || res.Errors["app"].Reason != ReasonContainerNotFound {
			t.Errorf("app: %v, %+v", res.Errors["app"], res.Sites["app"])
		}
	})
	t.Run("LOC-7 LOC-19 a strategic-merge patch file moves the site", func(t *testing.T) {
		for _, k := range []string{
			"resources: [cron.yaml]\npatches:\n  - path: patch.yaml\n",
			"resources: [cron.yaml]\npatchesStrategicMerge:\n  - patch.yaml\n",
			"resources: [cron.yaml]\npatches:\n  - path: patch.yaml\n    target:\n      kind: CronJob\n      name: night.*\n",
		} {
			res := find(t, base(k), Source{}, nightly)
			site := res.Sites["app"]
			if site.File != "patch.yaml" || site.Tag != "2.9.9" || site.TagOnly ||
				site.Path.String() != ".spec.jobTemplate.spec.template.spec.containers[name=app].image" {
				t.Fatalf("%q: site = %+v (%s)", k, site, site.Path)
			}
			if res.Sites["init"].File != "cron.yaml" || res.File != "cron.yaml" {
				t.Fatalf("%q: init %+v, manifest %s", k, res.Sites["init"], res.File)
			}
		}
	})
	t.Run("LOC-7 LOC-19 a patch that sets spec.template of a CronJob sets no image", func(t *testing.T) {
		site := find(t, base("resources: [cron.yaml]\npatches:\n  - path: template.yaml\n"), Source{}, nightly).Sites["app"]
		if site.File != "cron.yaml" || site.Tag != "2.1.0" {
			t.Fatalf("site = %+v", site)
		}
	})
	t.Run("LOC-9 LOC-19 a JSON patch on the job template's image is refused", func(t *testing.T) {
		for name, k := range map[string]string{
			"file":            "resources: [cron.yaml]\npatches:\n  - path: ops.yaml\n    target:\n      kind: CronJob\n",
			"patchesJson6902": "resources: [cron.yaml]\npatchesJson6902:\n  - path: ops.yaml\n    target:\n      kind: CronJob\n      name: nightly\n",
			"inline": "resources: [cron.yaml]\npatches:\n  - target:\n      kind: CronJob\n      name: nightly\n    patch: |-\n" +
				"      - op: replace\n        path: /spec/jobTemplate/spec/template/spec/initContainers/0/image\n        value: x:1\n",
			"the whole list": "resources: [cron.yaml]\npatches:\n  - target:\n      kind: CronJob\n    patch: |-\n" +
				"      - op: replace\n        path: /spec/jobTemplate/spec/template/spec/containers\n        value: []\n",
		} {
			res := find(t, base(k), Source{}, nightly)
			if res.Errors["app"] == nil || res.Errors["app"].Reason != ReasonUnsupportedPatch {
				t.Errorf("%s: app error = %v, site = %+v", name, res.Errors["app"], res.Sites["app"])
			}
		}
	})
	t.Run("LOC-9 LOC-19 a JSON patch for another kind, or on another path, is not", func(t *testing.T) {
		for name, k := range map[string]string{
			"for a Deployment":         "resources: [cron.yaml]\npatches:\n  - path: ops.yaml\n    target:\n      kind: Deployment\n      name: nightly\n",
			"a Deployment's pod path":  "resources: [cron.yaml]\npatches:\n  - path: pod-ops.yaml\n    target:\n      kind: CronJob\n",
			"a strategic one, inline,": "resources: [cron.yaml]\npatches:\n  - target:\n      kind: CronJob\n    patch: |-\n      spec:\n        suspend: true\n",
		} {
			res := find(t, base(k), Source{}, nightly)
			if site := res.Sites["app"]; res.Errors["app"] != nil || site.File != "cron.yaml" || site.Tag != "2.1.0" {
				t.Errorf("%s: app error = %v, site = %+v", name, res.Errors["app"], site)
			}
		}
	})
	t.Run("LOC-9 LOC-19 an inline patch that sets the image is refused", func(t *testing.T) {
		inline := "    " + strings.ReplaceAll(strings.TrimSuffix(cronPatch, "\n"), "\n", "\n      ")
		res := find(t, base("resources: [cron.yaml]\npatches:\n  - patch: |-\n  "+inline+"\n"), Source{}, nightly)
		if res.Errors["app"] == nil || res.Errors["app"].Reason != ReasonUnsupportedPatch {
			t.Errorf("app error = %v, site = %+v", res.Errors["app"], res.Sites["app"])
		}
	})
	// LOC-8: kustomize's image transformer reaches a CronJob's job template.
	// That is kustomize's behaviour and is not run here: go.mod carries no
	// kustomize build. Where it did not hold, Git and the cluster would
	// disagree and CTL-4 would refuse the marker with ImageMismatch.
	t.Run("LOC-8 LOC-19 an images entry moves a CronJob's site to newTag", func(t *testing.T) {
		k := "resources: [cron.yaml]\nimages:\n  - name: ghcr.io/acme/report\n    newTag: 3.0.0\n"
		site := find(t, base(k), Source{}, nightly).Sites["app"]
		if site.File != "kustomization.yaml" || !site.TagOnly || site.Tag != "3.0.0" || site.Path.String() != ".images[0].newTag" {
			t.Fatalf("site = %+v (%s)", site, site.Path)
		}
	})
}

// Spec: LOC-7 LOC-9 — a patch counts when it is for the workload's kind.
func TestPatchesByKind(t *testing.T) {
	// smp is a patch for the Deployment podinfo.
	base := func(kustomization string) map[string]string {
		return map[string]string{
			"kustomization.yaml": kustomization,
			"d.yaml":             deploy("podinfo", "default", "ghcr.io/stefanprodan/podinfo:6.5.0"),
			"s.yaml":             as(KindStatefulSet, deploy("podinfo", "default", "ghcr.io/stefanprodan/podinfo:6.5.0")),
			"patch.yaml":         smp,
			"sts-patch.yaml":     strings.Replace(as(KindStatefulSet, smp), "6.9.9", "6.8.8", 1),
			"ops.yaml":           "- op: replace\n  path: /spec/template/spec/containers/0/image\n  value: x:1\n",
		}
	}
	workload := func(kind string) Workload {
		return Workload{Kind: kind, Namespace: "default", Name: "podinfo", Containers: []string{"app"}}
	}
	t.Run("LOC-7 a Deployment's patch does not move a StatefulSet's site", func(t *testing.T) {
		for _, k := range []string{
			"resources: [d.yaml, s.yaml]\npatches:\n  - path: patch.yaml\n",
			"resources: [d.yaml, s.yaml]\npatchesStrategicMerge:\n  - patch.yaml\n",
			"resources: [d.yaml, s.yaml]\npatches:\n  - path: patch.yaml\n    target:\n      kind: Deployment\n      name: podinfo\n",
		} {
			if site := find(t, base(k), Source{}, workload(KindStatefulSet)).Sites["app"]; site.File != "s.yaml" || site.Tag != "6.5.0" {
				t.Errorf("%q: StatefulSet site = %+v", k, site)
			}
			if site := find(t, base(k), Source{}, workload(KindDeployment)).Sites["app"]; site.File != "patch.yaml" || site.Tag != "6.9.9" {
				t.Errorf("%q: Deployment site = %+v", k, site)
			}
		}
	})
	t.Run("LOC-7 each kind's own patch moves its own site", func(t *testing.T) {
		k := "resources: [d.yaml, s.yaml]\npatches:\n  - path: patch.yaml\n  - path: sts-patch.yaml\n"
		if site := find(t, base(k), Source{}, workload(KindStatefulSet)).Sites["app"]; site.File != "sts-patch.yaml" || site.Tag != "6.8.8" {
			t.Errorf("StatefulSet site = %+v", site)
		}
		if site := find(t, base(k), Source{}, workload(KindDeployment)).Sites["app"]; site.File != "patch.yaml" || site.Tag != "6.9.9" {
			t.Errorf("Deployment site = %+v", site)
		}
		// A target of the workload's kind applies a patch whatever kind the
		// patch itself is written as.
		k = "resources: [s.yaml]\npatches:\n  - path: patch.yaml\n    target:\n      kind: StatefulSet\n"
		if site := find(t, base(k), Source{}, workload(KindStatefulSet)).Sites["app"]; site.File != "patch.yaml" {
			t.Errorf("targeted: site = %+v", site)
		}
	})
	t.Run("LOC-9 a JSON patch for a Deployment refuses nothing of a StatefulSet", func(t *testing.T) {
		k := "resources: [d.yaml, s.yaml]\npatches:\n  - path: ops.yaml\n    target:\n      kind: Deployment\n      name: podinfo\n"
		res := find(t, base(k), Source{}, workload(KindStatefulSet))
		if res.Errors["app"] != nil || res.Sites["app"].File != "s.yaml" {
			t.Errorf("StatefulSet: %v, %+v", res.Errors["app"], res.Sites["app"])
		}
		res = find(t, base(k), Source{}, workload(KindDeployment))
		if res.Errors["app"] == nil || res.Errors["app"].Reason != ReasonUnsupportedPatch {
			t.Errorf("Deployment: %v", res.Errors["app"])
		}
	})
	t.Run("LOC-9 a JSON patch for the StatefulSet, or for any kind, is refused", func(t *testing.T) {
		for _, k := range []string{
			"resources: [s.yaml]\npatches:\n  - path: ops.yaml\n    target:\n      kind: StatefulSet\n",
			"resources: [s.yaml]\npatches:\n  - path: ops.yaml\n    target:\n      name: podinfo\n",
		} {
			for _, kind := range []string{KindStatefulSet, KindDaemonSet} {
				files := base(k)
				files["s.yaml"] = as(kind, deploy("podinfo", "default", "x:1"))
				k := strings.Replace(k, "kind: StatefulSet", "kind: "+kind, 1)
				files["kustomization.yaml"] = k
				res := find(t, files, Source{}, workload(kind))
				if res.Errors["app"] == nil || res.Errors["app"].Reason != ReasonUnsupportedPatch {
					t.Errorf("%s %q: %v", kind, k, res.Errors["app"])
				}
			}
		}
	})
	t.Run("LOC-8 an images entry moves the site of every kind", func(t *testing.T) {
		k := "resources: [s.yaml]\nimages:\n  - name: ghcr.io/stefanprodan/podinfo\n    newTag: 7.0.0\n"
		for _, kind := range []string{KindStatefulSet, KindDaemonSet} {
			files := base(k)
			files["s.yaml"] = as(kind, deploy("podinfo", "default", "ghcr.io/stefanprodan/podinfo:6.5.0"))
			site := find(t, files, Source{}, workload(kind)).Sites["app"]
			if site.File != "kustomization.yaml" || !site.TagOnly || site.Tag != "7.0.0" {
				t.Errorf("%s: site = %+v", kind, site)
			}
		}
	})
}
