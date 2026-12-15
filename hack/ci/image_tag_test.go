package ci

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/kingdonb/flux-retro/internal/annotations"
)

const commit = "1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d"

// The filter Flux's guide gives for tags of the form <branch>-<sha>-<timestamp>.
const (
	canaryPattern = `^main-[a-f0-9]+-(?P<ts>[0-9]+)`
	canaryExtract = `$ts`
)

// The chart in this repository, and what it says its version is.
const chartFile = "../../charts/flux-retro/Chart.yaml"

func chartVersions(t *testing.T) (version, appVersion string) {
	t.Helper()
	b, err := os.ReadFile(chartFile)
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Version    string `json:"version"`
		AppVersion string `json:"appVersion"`
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c.Version, c.AppVersion
}

// tag runs the script as CI does. env adds to, or overrides, its environment.
func tag(t *testing.T, ref, sha, now string, env ...string) (string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	cmd := exec.Command(bash, "image-tag.sh")
	cmd.Env = append(os.Environ(), "GITHUB_REF="+ref, "GITHUB_SHA="+sha, "BUILD_TIME="+now)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// chartAt writes a chart of the given versions and returns the CHART setting
// that points the script at it.
func chartAt(t *testing.T, version, appVersion string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "Chart.yaml")
	body := "apiVersion: v2\nname: flux-retro\nversion: " + version + "\nappVersion: " + appVersion + "\n"
	if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return "CHART=" + f
}

// Spec: DEP-8 — what CI calls the images it publishes.
func TestImageTag(t *testing.T) {
	t.Run("a commit on main is <branch>-<sha8>-<unix time>", func(t *testing.T) {
		got, err := tag(t, "refs/heads/main", commit, "1797132276")
		if err != nil || got != "main-1a2b3c4d-1797132276" {
			t.Fatalf("tag = %q, %v", got, err)
		}
	})
	t.Run("Flux's sortable-tag filter selects the newest build", func(t *testing.T) {
		re := regexp.MustCompile(canaryPattern)
		ts := func(now string) int {
			got, err := tag(t, "refs/heads/main", commit, now)
			if err != nil {
				t.Fatal(err)
			}
			m := re.FindStringSubmatch(got)
			if m == nil {
				t.Fatalf("%q does not match %s", got, canaryPattern)
			}
			n, err := strconv.Atoi(m[re.SubexpIndex("ts")])
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		// Numerical order, so a longer number is newer: 999 < 1000.
		if older, newer := ts("999999999"), ts("1000000000"); older >= newer {
			t.Errorf("older build sorts as %d, newer as %d", older, newer)
		}
		if re.MatchString("0.2.0") {
			t.Error("a release tag matches the canary filter")
		}
	})
	t.Run("flux-retro's own annotations can follow the canary", func(t *testing.T) {
		p, err := annotations.ParsePolicy("numerical:asc", canaryPattern, canaryExtract)
		if err != nil {
			t.Fatal(err)
		}
		if p.Filter != canaryPattern || p.Extract != canaryExtract {
			t.Errorf("policy = %+v", p)
		}
	})
	t.Run("a release tag is its version, without the v", func(t *testing.T) {
		for ref, want := range map[string]string{
			"refs/tags/v0.2.0":       "0.2.0",
			"refs/tags/v1.10.3-rc.1": "1.10.3-rc.1",
		} {
			if got, err := tag(t, ref, commit, "1", chartAt(t, want, `"`+want+`"`)); err != nil || got != want {
				t.Errorf("%s -> %q, %v; want %q", ref, got, err, want)
			}
		}
	})
	t.Run("a branch name is made safe for a tag", func(t *testing.T) {
		got, err := tag(t, "refs/heads/feature/new ui", commit, "5")
		if err != nil || got != "feature-new-ui-1a2b3c4d-5" {
			t.Fatalf("tag = %q, %v", got, err)
		}
		if !regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`).MatchString(got) {
			t.Errorf("%q is not a valid image tag", got)
		}
	})
	t.Run("anything else is refused rather than guessed", func(t *testing.T) {
		for _, c := range [][2]string{
			{"refs/tags/vnext", commit},
			{"refs/tags/v1.2", commit},
			{"refs/tags/release-1", commit},
			{"refs/pull/7/head", commit},
			{"refs/pull/x/merge", commit},
			{"refs/heads/main", "not-a-sha"},
			{"refs/pull/7/merge", "not-a-sha"},
		} {
			if got, err := tag(t, c[0], c[1], "1"); err == nil || got != "" {
				t.Errorf("%s %s -> %q, %v; want an error and no tag", c[0], c[1], got, err)
			}
		}
	})
}

// Spec: DEP-9 — a pull request's image has a name of its own, which the
// filter for main does not select.
func TestPullRequestTag(t *testing.T) {
	got, err := tag(t, "refs/pull/7/merge", commit, "1797132276")
	if err != nil || got != "pr-7-1a2b3c4d-1797132276" {
		t.Fatalf("tag = %q, %v", got, err)
	}
	if regexp.MustCompile(canaryPattern).MatchString(got) {
		t.Errorf("%q matches the filter for builds of main", got)
	}
}

// Spec: DEP-10 — a release is the chart's version, or it is refused.
func TestReleaseMatchesChart(t *testing.T) {
	version, appVersion := chartVersions(t)
	if version != appVersion {
		t.Errorf("chart version %q and appVersion %q differ", version, appVersion)
	}
	// The same rule as image-tag.sh and chart.sh: a release candidate is a
	// version too (docs/releasing.md, "Release candidates").
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`).MatchString(version) {
		t.Errorf("chart version %q is not MAJOR.MINOR.PATCH[-PRERELEASE]", version)
	}
	t.Run("the chart in this repository can be released as it is", func(t *testing.T) {
		if got, err := tag(t, "refs/tags/v"+version, commit, "1"); err != nil || got != version {
			t.Errorf("v%s -> %q, %v", version, got, err)
		}
	})
	t.Run("a tag the chart does not agree with is refused", func(t *testing.T) {
		for _, c := range []struct{ ref, version, appVersion string }{
			{"refs/tags/v0.0.2", "0.0.1", `"0.0.1"`},
			{"refs/tags/v0.0.2", "0.0.2", `"0.0.1"`},
			{"refs/tags/v0.0.2", "0.0.1", `"0.0.2"`},
			{"refs/tags/v0.0.2", "0.0.20", `"0.0.20"`},
		} {
			if got, err := tag(t, c.ref, commit, "1", chartAt(t, c.version, c.appVersion)); err == nil || got != "" {
				t.Errorf("%s with chart %s/%s -> %q, %v; want an error and no tag", c.ref, c.version, c.appVersion, got, err)
			}
		}
	})
	t.Run("quoting in the chart does not matter", func(t *testing.T) {
		for _, c := range [][2]string{{"0.0.2", "0.0.2"}, {`"0.0.2"`, `'0.0.2'`}} {
			if got, err := tag(t, "refs/tags/v0.0.2", commit, "1", chartAt(t, c[0], c[1])); err != nil || got != "0.0.2" {
				t.Errorf("chart %s/%s -> %q, %v", c[0], c[1], got, err)
			}
		}
	})
}

type step struct {
	ID   string            `json:"id"`
	If   string            `json:"if"`
	Uses string            `json:"uses"`
	Run  string            `json:"run"`
	With map[string]string `json:"with"`
	Env  map[string]string `json:"env"`
}

// needs is a job's "needs": one name, or a list of them.
type needs []string

func (n *needs) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*n = needs{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(n))
}

type job struct {
	Needs       needs             `json:"needs"`
	If          string            `json:"if"`
	Timeout     int               `json:"timeout-minutes"`
	Permissions map[string]string `json:"permissions"`
	Env         map[string]string `json:"env"`
	Services    map[string]struct {
		Image string   `json:"image"`
		Ports []string `json:"ports"`
	} `json:"services"`
	Steps []step `json:"steps"`
}

// find returns the index of the first step for which match holds, or fails.
func (j job) find(t *testing.T, what string, match func(step) bool) int {
	t.Helper()
	for i, s := range j.Steps {
		if match(s) {
			return i
		}
	}
	t.Fatalf("the job has no step that %s", what)
	return -1
}

func uses(action string) func(step) bool {
	return func(s step) bool { return strings.HasPrefix(s.Uses, action+"@") }
}

const (
	workflowFile   = "../../.github/workflows/ci.yaml"
	notPullRequest = "github.event_name != 'pull_request'"
	notTag         = "github.ref_type != 'tag'"
)

func workflow(t *testing.T) (text string, jobs map[string]job) {
	t.Helper()
	b, err := os.ReadFile(workflowFile)
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]job `json:"jobs"`
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatalf("ci.yaml is not valid YAML: %v", err)
	}
	return string(b), wf.Jobs
}

// The step that builds every platform: the only one that may push.
func publishing(t *testing.T, image job) step {
	t.Helper()
	return image.Steps[image.find(t, "builds for every platform", func(s step) bool {
		return uses("docker/build-push-action")(s) && strings.Contains(s.With["platforms"], ",")
	})]
}

// Spec: DEP-8 — the workflow publishes from main and from version tags, only
// after the checks, and never moves a tag.
func TestWorkflowPublishes(t *testing.T) {
	text, jobs := workflow(t)
	for _, want := range []string{"branches: [main]", `tags: ["v*"]`} {
		if !strings.Contains(text, want) {
			t.Errorf("ci.yaml is not triggered by %s", want)
		}
	}
	image := jobs["image"]
	if !slices.Contains(image.Needs, "check") {
		t.Errorf("image job needs %q: nothing may be published before the checks pass", image.Needs)
	}
	if image.Permissions["packages"] != "write" || image.Permissions["contents"] != "read" {
		t.Errorf("image job permissions = %v", image.Permissions)
	}
	image.find(t, "runs hack/ci/image-tag.sh", func(s step) bool {
		return s.ID == "tag" && strings.Contains(s.Run, "hack/ci/image-tag.sh")
	})
	build := publishing(t, image)
	if build.With["tags"] != "${{ env.IMAGE }}:${{ steps.tag.outputs.tag }}" {
		t.Errorf("published tags = %q: exactly one, immutable tag is expected", build.With["tags"])
	}
	for _, p := range []string{"linux/amd64", "linux/arm64"} {
		if !strings.Contains(build.With["platforms"], p) {
			t.Errorf("platforms %q lack %s", build.With["platforms"], p)
		}
	}
	// A release that exists is not replaced.
	guard := image.find(t, "refuses to replace a release", func(s step) bool {
		return s.If == "startsWith(github.ref, 'refs/tags/')" &&
			strings.Contains(s.Run, `imagetools inspect "$IMAGE:$TAG"`) && strings.Contains(s.Run, "exit 1")
	})
	login := image.find(t, "logs in to the registry", uses("docker/login-action"))
	push := image.find(t, "builds for every platform", func(s step) bool { return s.With["tags"] == build.With["tags"] })
	if !(login < guard && guard < push) {
		t.Errorf("steps out of order: login %d, guard %d, push %d", login, guard, push)
	}
	// Only one workflow may publish, or the tags of two could disagree.
	others, err := filepath.Glob("../../.github/workflows/*")
	if err != nil || len(others) != 1 {
		t.Errorf("workflows = %v, %v; want only ci.yaml", others, err)
	}
}

// Spec: DEP-9 — a pull request builds and starts the same image, pushes
// nothing, and every build keeps the caches the next one needs.
func TestWorkflowBuildsPullRequests(t *testing.T) {
	text, jobs := workflow(t)
	if !strings.Contains(text, "\n  pull_request:\n") {
		t.Error("ci.yaml is not triggered by pull requests")
	}
	if !strings.Contains(text, "cancel-in-progress: ${{ github.event_name == 'pull_request' }}") {
		t.Error("a run on main could be cancelled, or a superseded pull request run is not")
	}
	image := jobs["image"]

	build := publishing(t, image)
	if build.With["push"] != "${{ "+notPullRequest+" }}" {
		t.Errorf("push = %q: a pull request must not push", build.With["push"])
	}
	login := image.Steps[image.find(t, "logs in to the registry", uses("docker/login-action"))]
	if login.If != notPullRequest {
		t.Errorf("login runs if %q: a pull request must not log in", login.If)
	}
	for _, s := range image.Steps {
		if uses("docker/build-push-action")(s) && s.With["push"] != "" && s.With["push"] != build.With["push"] {
			t.Errorf("a second step pushes: %v", s.With)
		}
	}

	// The image is started before anything is pushed.
	smoke := image.find(t, "starts the image", func(s step) bool {
		return strings.HasPrefix(s.Run, "docker run ")
	})
	loaded := image.find(t, "loads the image it built", func(s step) bool {
		return uses("docker/build-push-action")(s) && s.With["load"] == "true"
	})
	pushed := image.find(t, "builds for every platform", func(s step) bool { return s.With["tags"] == build.With["tags"] })
	if !(loaded < smoke && smoke < pushed) {
		t.Errorf("steps out of order: load %d, start %d, push %d", loaded, smoke, pushed)
	}
	if tag := image.Steps[loaded].With["tags"]; !strings.Contains(image.Steps[smoke].Run, tag) {
		t.Errorf("the image started is not the one built (%s): %s", tag, image.Steps[smoke].Run)
	}

	// Layers.
	if !strings.HasPrefix(build.With["cache-from"], "type=gha") || !strings.Contains(build.With["cache-to"], "'type=gha,mode=max") {
		t.Errorf("layer cache: from %q, to %q", build.With["cache-from"], build.With["cache-to"])
	}
	// No other run can read what a tag saves, so a tag saves nothing.
	if !strings.HasPrefix(build.With["cache-to"], "${{ "+notTag+" && ") || !strings.HasSuffix(build.With["cache-to"], " || '' }}") {
		t.Errorf("a tag would save layers: cache-to = %q", build.With["cache-to"])
	}
	// The Dockerfile's cache mounts: restored before they are put into the
	// builder, and that before anything is built.
	saved := image.find(t, "keeps the Go caches", uses("actions/cache"))
	dance := image.find(t, "puts the Go caches into the builder", uses("reproducible-containers/buildkit-cache-dance"))
	if !(saved < dance && dance < loaded) {
		t.Errorf("steps out of order: cache %d, into the builder %d, build %d", saved, dance, loaded)
	}
	if dir := image.Steps[saved].With["path"]; dir == "" || dir != image.Steps[dance].With["cache-dir"] {
		t.Errorf("cache path %q is not the builder's %q", dir, image.Steps[dance].With["cache-dir"])
	}
	if !strings.Contains(image.Steps[saved].With["key"], "hashFiles('go.sum'") {
		t.Errorf("Go cache key %q does not follow go.sum", image.Steps[saved].With["key"])
	}
	// A new go.sum starts from the closest cache, and a tag reads the same
	// caches through a step that does not save.
	if image.Steps[saved].If != notTag || !strings.HasPrefix(image.Steps[saved].With["key"], strings.TrimSpace(image.Steps[saved].With["restore-keys"])) {
		t.Errorf("image Go cache: if %q, key %q, restore-keys %q", image.Steps[saved].If, image.Steps[saved].With["key"], image.Steps[saved].With["restore-keys"])
	}
	read := image.Steps[image.find(t, "reads the Go caches for a tag", func(s step) bool {
		return uses("actions/cache/restore")(s) && s.If == "github.ref_type == 'tag'"
	})]
	for _, k := range []string{"path", "key", "restore-keys"} {
		if read.With[k] != image.Steps[saved].With[k] {
			t.Errorf("a tag reads another cache: %s = %q, want %q", k, read.With[k], image.Steps[saved].With[k])
		}
	}
	if skip := image.Steps[dance].With["skip-extraction"]; !strings.Contains(skip, "github.ref_type == 'tag' ||") {
		t.Errorf("a tag takes the caches back out of the builder for nothing: skip-extraction = %q", skip)
	}
	dockerfile, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, mount := range []string{"/go/pkg/mod", "/root/.cache/go-build"} {
		if !strings.Contains(string(dockerfile), "--mount=type=cache,target="+mount) {
			t.Errorf("the Dockerfile has no cache mount at %s for CI to keep", mount)
		}
	}
	// Go's caches for the checks: read before them, with a fallback, and
	// saved after them by every run but a tag's.
	check := jobs["check"]
	setup := check.Steps[check.find(t, "sets up Go", uses("actions/setup-go"))]
	if setup.With["cache"] != "false" {
		t.Errorf("setup-go keeps a cache of its own, which a tag would save: cache = %q", setup.With["cache"])
	}
	restored := check.find(t, "reads the Go caches", uses("actions/cache/restore"))
	checked := check.find(t, "runs the checks", func(s step) bool { return s.Run == "make check" })
	kept := check.find(t, "saves the Go caches", uses("actions/cache/save"))
	if !(restored < checked && checked < kept) {
		t.Errorf("steps out of order: read %d, check %d, save %d", restored, checked, kept)
	}
	r, k := check.Steps[restored], check.Steps[kept]
	if !strings.Contains(r.With["key"], "hashFiles('go.sum')") || r.With["restore-keys"] == "" {
		t.Errorf("check Go cache: key %q, restore-keys %q", r.With["key"], r.With["restore-keys"])
	}
	for _, prefix := range strings.Split(strings.TrimSpace(r.With["restore-keys"]), "\n") {
		if !strings.HasPrefix(r.With["key"], prefix) {
			t.Errorf("fallback %q is not the start of the key %q", prefix, r.With["key"])
		}
	}
	if k.With["path"] != r.With["path"] || k.With["key"] != "${{ steps."+r.ID+".outputs.cache-primary-key }}" {
		t.Errorf("what is saved is not what was read: path %q, key %q", k.With["path"], k.With["key"])
	}
	if !strings.Contains(k.If, notTag) || !strings.Contains(k.If, "steps."+r.ID+".outputs.cache-hit != 'true'") {
		t.Errorf("the Go caches are saved if %q", k.If)
	}
}

// Spec: DEP-8 — a tag publishes only after the end-to-end run passes; a pull
// request and main do not run it and publish as before; a run started by
// hand publishes nothing.
func TestWorkflowRunsEndToEndBeforeARelease(t *testing.T) {
	const (
		release = "startsWith(github.ref, 'refs/tags/')"
		byHand  = "github.event_name == 'workflow_dispatch'"
	)
	text, jobs := workflow(t)
	if !strings.Contains(text, "\n  workflow_dispatch:\n") {
		t.Error("ci.yaml cannot be started by hand")
	}
	// Of the runs waiting in one group GitHub keeps only the newest. A run
	// started by hand on main must not be the one that replaces a commit
	// waiting to be published, so it waits in a group of its own.
	if !strings.Contains(text, "\n  group: ci-${{ github.ref }}${{ "+byHand+" && '-by-hand' || '' }}\n") {
		t.Error("a run started by hand shares the concurrency group of the pushes to its branch")
	}

	e2e, ok := jobs["e2e"]
	if !ok {
		t.Fatal("ci.yaml has no e2e job")
	}
	if e2e.If != release+" || "+byHand {
		t.Errorf("e2e runs if %q: for a tag and by hand, and not for every pull request", e2e.If)
	}
	// The run takes about 8 minutes and its longest wait is 7; GitHub's
	// own limit is 360.
	if e2e.Timeout < 30 || e2e.Timeout > 90 {
		t.Errorf("e2e timeout-minutes = %d", e2e.Timeout)
	}
	// It pushes nothing; it reads the code, and the runs of main (DEP-17).
	if len(e2e.Needs) != 0 || e2e.Permissions["packages"] != "" || e2e.Permissions["contents"] != "read" || len(e2e.Permissions) > 2 {
		t.Errorf("e2e permissions %v, needs %v: it needs nothing and may only read", e2e.Permissions, e2e.Needs)
	}
	run := e2e.Steps[e2e.find(t, "runs hack/e2e/run.sh", func(s step) bool { return s.Run == "hack/e2e/run.sh" })]
	if run.If != "" || len(run.Env) != 0 {
		t.Errorf("the run is conditional or configured: if %q, env %v", run.If, run.Env)
	}
	// The runner has no flux CLI. Pinned, action and CLI alike.
	flux := e2e.Steps[e2e.find(t, "installs the flux CLI", uses("fluxcd/flux2/action"))]
	version := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	if at := strings.TrimPrefix(flux.Uses, "fluxcd/flux2/action@v"); !version.MatchString(at) || flux.With["version"] != at {
		t.Errorf("flux: action %q installs version %q; want one pinned version for both", flux.Uses, flux.With["version"])
	}
	e2e.find(t, "prints the versions of its tools", func(s step) bool {
		for _, tool := range []string{"docker version", "kind version", "kubectl version", "helm version", "flux --version", "jq --version"} {
			if !strings.Contains(s.Run, tool) {
				return false
			}
		}
		return true
	})
	// It pushes nothing and uploads nothing: the temporary directory holds
	// the Git server's password.
	for _, s := range e2e.Steps {
		for _, a := range []string{"docker/login-action", "docker/build-push-action", "actions/upload-artifact"} {
			if uses(a)(s) {
				t.Errorf("the e2e job uses %s", s.Uses)
			}
		}
	}

	// The image waits for it. e2e is skipped for a pull request and on main,
	// and only there may the image be built without it.
	image := jobs["image"]
	if !slices.Equal(image.Needs, needs{"check", "e2e"}) {
		t.Errorf("image job needs %q", image.Needs)
	}
	const when = "${{ !cancelled() && github.event_name != 'workflow_dispatch' && needs.check.result == 'success' && " +
		"(needs.e2e.result == 'success' || (needs.e2e.result == 'skipped' && !" + release + ")) }}"
	if image.If != when {
		t.Errorf("image runs if\n  %s\nwant\n  %s", image.If, when)
	}
	// The chart waits for the image, as before; said in full, because a job
	// skipped further up would otherwise skip it.
	if chart := jobs["chart"]; chart.If != "${{ !cancelled() && needs.image.result == 'success' }}" {
		t.Errorf("chart runs if %q", chart.If)
	}
}

// Spec: DEP-8, DEP-11 — a script that refuses must stop the job. Inside
// echo "$(...)" its failure would be lost, and the job would go on.
func TestWorkflowStopsWhenAScriptRefuses(t *testing.T) {
	_, jobs := workflow(t)
	hidden := regexp.MustCompile(`\S.*\$\(hack/ci/`)
	assigned := regexp.MustCompile(`(?m)^\w+=\$\(hack/ci/[\w.-]+( \S+)*\)$`)
	var found int
	for name, j := range jobs {
		for _, s := range j.Steps {
			if !strings.Contains(s.Run, "hack/ci/") {
				continue
			}
			found++
			for _, line := range strings.Split(s.Run, "\n") {
				if hidden.MatchString(line) && !assigned.MatchString(line) {
					t.Errorf("job %s: the result of the script is not checked: %s", name, line)
				}
			}
		}
	}
	if found != 4 {
		t.Errorf("%d steps run a script from hack/ci, want 4", found)
	}
}

// Spec: DEP-11 — a release publishes the chart next to the image, after it,
// and every run proves the chart installs from a registry.
func TestWorkflowPublishesChart(t *testing.T) {
	const release = "startsWith(github.ref, 'refs/tags/')"
	_, jobs := workflow(t)
	chart := jobs["chart"]
	if !slices.Equal(chart.Needs, needs{"image"}) {
		t.Errorf("chart job needs %q: the chart must not be published before its image", chart.Needs)
	}
	if chart.Permissions["packages"] != "write" || chart.Permissions["contents"] != "read" {
		t.Errorf("chart job permissions = %v", chart.Permissions)
	}
	if chart.Env["CHART_REPOSITORY"] != "ghcr.io/${{ github.repository }}/chart" {
		t.Errorf("chart is published to %q", chart.Env["CHART_REPOSITORY"])
	}
	registry := chart.Services["registry"]
	if len(registry.Ports) != 1 || registry.Ports[0] != "5000:5000" {
		t.Fatalf("throwaway registry = %+v", registry)
	}

	login := chart.Steps[chart.find(t, "logs in to the registry", uses("docker/login-action"))]
	if login.If != release {
		t.Errorf("login runs if %q: only a release may log in", login.If)
	}
	run := chart.Steps[chart.find(t, "runs hack/ci/chart.sh", func(s step) bool {
		return strings.Contains(s.Run, "hack/ci/chart.sh localhost:5000")
	})]
	if run.If != "" {
		t.Errorf("the chart is tested only if %q: every run must test it", run.If)
	}
	if run.Env["PUBLISH"] != "${{ "+release+" && '1' || '0' }}" {
		t.Errorf("PUBLISH = %q: only a release may push the chart", run.Env["PUBLISH"])
	}

	b, err := os.ReadFile("chart.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	for what, want := range map[string]string{
		"its default name":                  "${CHART_REPOSITORY:-ghcr.io/kingdonb/flux-retro/chart}",
		"a pull by the published name":      `helm pull "oci://$local_repository"`,
		"a render of what was pulled":       `helm template flux-retro "$work"/pulled/*.tgz`,
		"a copy that keeps the digest":      "--preserve-digests",
		"a refusal to replace a version":    `skopeo inspect --raw --tls-verify="$tls" "docker://$repository:$version"`,
		"publishing only when asked":        `if [[ ${PUBLISH:-} != 1 ]]; then`,
		"stopping at the first failure":     "set -euo pipefail",
		"the chart's version as the tag":    `"docker://$repository:$version"`,
		"the chart from this repository":    "charts/flux-retro",
		"plain HTTP only for the throwaway": "--src-tls-verify=false",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("chart.sh lacks %s: %s", what, want)
		}
	}
	// Publishing comes after the pull and the render.
	if i, j := strings.Index(script, "helm template"), strings.Index(script, `"docker://$repository:$version"`); i < 0 || j < i {
		t.Error("chart.sh publishes before it has installed the chart")
	}
	if info, err := os.Stat("chart.sh"); err != nil || info.Mode()&0o111 == 0 {
		t.Errorf("chart.sh is not executable: %v", err)
	}
}
