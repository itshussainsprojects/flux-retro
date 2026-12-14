package ui

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Spec: UI-29 — the label that says what flux-retro is has its place in the
// top bar, which every view shares, and the guide it links to is in this
// repository at the path the link names.
func TestAboutLabel(t *testing.T) {
	read := func(name string) string {
		b, err := fs.ReadFile(FS(), name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	top := regexp.MustCompile(`(?s)<header class="top">.*?</header>`).FindString(read("index.html"))
	brand, label := strings.Index(top, `class="brand"`), strings.Index(top, `id="about"`)
	if brand < 0 || label < brand {
		t.Error("the top bar has no place for the label beside the name")
	}
	// The page fills it in from logic.js, and asks the API for nothing first.
	app := read("app.js")
	fill, ask := strings.Index(app, "L.ABOUT"), strings.Index(app, "\nasync function start() {")
	if fill < 0 || ask < fill {
		t.Error("app.js does not show the label before it starts asking the API")
	}

	link := regexp.MustCompile(`https://github\.com/kingdonb/flux-retro/blob/main/(docs/[a-z0-9-]+\.md)`).FindStringSubmatch(read("logic.js"))
	if link == nil {
		t.Fatal("logic.js links to no guide in this repository")
	}
	guide, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(link[1])))
	if err != nil {
		t.Fatalf("the label links to %s, which is not in the repository: %v", link[1], err)
	}
	if !strings.HasPrefix(string(guide), "# Doing it without flux-retro\n") {
		t.Errorf("%s is not the guide the label promises", link[1])
	}
}
