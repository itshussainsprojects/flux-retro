package ci

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A run of the workflow, as the API lists it.
type run struct {
	HeadSHA    string  `json:"head_sha"`
	HeadBranch string  `json:"head_branch"`
	Event      string  `json:"event"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	URL        string  `json:"html_url"`
}

func conclusion(c string) *string { return &c }

// fromMain runs tag-from-main.sh for commit with runs as the API's answer.
func fromMain(t *testing.T, sha string, runs ...run) (stdout, stderr string, err error) {
	t.Helper()
	bash, lookErr := exec.LookPath("bash")
	if lookErr != nil {
		t.Skip("bash is not installed")
	}
	if _, lookErr := exec.LookPath("jq"); lookErr != nil {
		t.Skip("jq is not installed")
	}
	if runs == nil {
		runs = []run{}
	}
	b, _ := json.Marshal(map[string]any{"total_count": len(runs), "workflow_runs": runs})
	file := filepath.Join(t.TempDir(), "runs.json")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "tag-from-main.sh")
	cmd.Env = append(os.Environ(), "GITHUB_SHA="+sha, "RUNS="+file, "GITHUB_REPOSITORY=")
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// Spec: DEP-17 — a release is tagged only on a commit that main built and
// passed, after that run finished.
func TestTagFromMain(t *testing.T) {
	onMain := func(status string, c *string) run {
		return run{HeadSHA: commit, HeadBranch: "main", Event: "push", Status: status, Conclusion: c, URL: "https://example.test/runs/" + status}
	}
	for _, tc := range []struct {
		name string
		runs []run
		ok   bool
		says string
	}{
		{"main passed it", []run{onMain("completed", conclusion("success"))}, true, "main passed 1a2b3c4d"},
		{"passed after a cancelled run", []run{onMain("completed", conclusion("cancelled")), onMain("completed", conclusion("success"))}, true, "main passed"},
		{"main never built it", nil, false, "main never built 1a2b3c4d"},
		{"main is still building it", []run{onMain("in_progress", nil)}, false, "still building"},
		{"main is waiting to build it", []run{onMain("queued", nil)}, false, "still building"},
		{"main failed it", []run{onMain("completed", conclusion("failure"))}, false, "did not pass"},
		{"main cancelled it for a newer push", []run{onMain("completed", conclusion("cancelled"))}, false, "tag the newer commit"},
		{"main cancelled one run and failed another", []run{onMain("completed", conclusion("cancelled")), onMain("completed", conclusion("failure"))}, false, "did not pass"},
		// The API is asked for main's pushes; anything else it returns does not count.
		{"a pull request passed it", []run{{HeadSHA: commit, HeadBranch: "fix", Event: "pull_request", Status: "completed", Conclusion: conclusion("success")}}, false, "never built"},
		{"the tag's own run", []run{{HeadSHA: commit, HeadBranch: "v1.2.3", Event: "push", Status: "in_progress"}}, false, "never built"},
		{"another commit passed", []run{{HeadSHA: strings.Repeat("f", 40), HeadBranch: "main", Event: "push", Status: "completed", Conclusion: conclusion("success")}}, false, "never built"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := fromMain(t, commit, tc.runs...)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v; stdout %q, stderr %q", err, tc.ok, stdout, stderr)
			}
			if !strings.Contains(stdout+stderr, tc.says) {
				t.Errorf("output %q does not say %q", stdout+stderr, tc.says)
			}
		})
	}

	if _, _, err := fromMain(t, "not-a-commit"); err == nil {
		t.Error("a commit id that is not one was accepted")
	}
}

// Spec: DEP-17 — the tag build checks main before the end-to-end run, and
// may read Actions runs to do it.
func TestWorkflowTagsFromMain(t *testing.T) {
	_, jobs := workflow(t)
	e2e := jobs["e2e"]
	if e2e.Permissions["actions"] != "read" || e2e.Permissions["contents"] != "read" {
		t.Errorf("e2e job permissions = %v, want contents and actions read", e2e.Permissions)
	}
	check := e2e.find(t, "runs hack/ci/tag-from-main.sh", func(s step) bool {
		return strings.Contains(s.Run, "hack/ci/tag-from-main.sh")
	})
	if s := e2e.Steps[check]; s.If != "startsWith(github.ref, 'refs/tags/')" || s.Env["GH_TOKEN"] == "" {
		t.Errorf("the check runs if %q with GH_TOKEN %q; want it on tags, with a token", s.If, s.Env["GH_TOKEN"])
	}
	run := e2e.find(t, "runs hack/e2e/run.sh", func(s step) bool { return strings.Contains(s.Run, "hack/e2e/run.sh") })
	if check > run {
		t.Error("the check runs after the end-to-end run, not before it")
	}
	// The image waits for the end-to-end job on a tag, so a refused tag publishes nothing.
	if img := jobs["image"]; !strings.Contains(img.If, "needs.e2e.result == 'success'") {
		t.Errorf("image job runs if %q, without the end-to-end job's success", img.If)
	}
}
