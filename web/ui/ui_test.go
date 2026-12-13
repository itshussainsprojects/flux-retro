package ui

import (
	"io/fs"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// Spec: UI-1 UI-2 UI-3 UI-4 UI-5 UI-6 UI-7 UI-8 UI-9 UI-10 UI-11 UI-12 UI-13 — the page's decisions live in
// static/logic.js and are tested with Node's test runner.
func TestLogic(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; skipping the UI logic tests")
	}
	out, err := exec.Command(node, "--test", "logic.test.mjs").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test failed: %v\n%s", err, out)
	}
}

// The page must work under the server's Content-Security-Policy
// (default-src 'self') and make no third-party requests.
func TestPageIsSelfContained(t *testing.T) {
	files := map[string]string{}
	err := fs.WalkDir(FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(FS(), path)
		files[path] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"index.html", "app.js", "logic.js", "style.css", "icon.svg", "icons.svg"} {
		if files[want] == "" {
			t.Errorf("%s is not embedded", want)
		}
	}

	remote := regexp.MustCompile(`(?i)(https?:)?//[a-z0-9.-]+\.[a-z]{2,}`)
	for name, content := range files {
		content = strings.ReplaceAll(content, `xmlns="http://www.w3.org/2000/svg"`, "")
		for _, m := range remote.FindAllString(content, -1) {
			// Text shown to people (examples in messages) is fine; loading is not.
			if name == "icon.svg" || name == "icons.svg" || name == "index.html" || name == "style.css" {
				t.Errorf("%s refers to a remote resource: %s", name, m)
			}
		}
	}

	page := files["index.html"]
	if regexp.MustCompile(`(?is)<script(?:\s[^>]*)?>\s*[^<\s]`).MatchString(page) {
		t.Error("index.html has an inline script, which the CSP blocks")
	}
	for _, banned := range []string{"<style", " style=", " onclick=", " onload=", "javascript:"} {
		if strings.Contains(strings.ToLower(page), banned) {
			t.Errorf("index.html contains %q, which the CSP blocks", banned)
		}
	}
	for _, js := range []string{"app.js", "logic.js"} {
		for _, banned := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval("} {
			if strings.Contains(files[js], banned) {
				t.Errorf("%s uses %s; build DOM nodes instead", js, banned)
			}
		}
	}
}
