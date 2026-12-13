// Command spec-coverage checks the traceability promise of docs/spec: every
// requirement ID is cited by at least one test, and no test cites an ID that
// the spec does not define.
//
//	go run ./hack/spec-coverage        # exit 1 on a gap
//	go run ./hack/spec-coverage -v     # also list where each ID is tested
package main

import (
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	defined = regexp.MustCompile(`\*\*([A-Z]+-\d+)\*\*`)
	cited   = regexp.MustCompile(`\b([A-Z]{2,5}-\d+)\b`)
)

func isTest(path string) bool {
	base := filepath.Base(path)
	return strings.HasSuffix(base, "_test.go") || strings.HasSuffix(base, ".test.mjs") ||
		strings.HasPrefix(filepath.ToSlash(path), "hack/e2e/")
}

func main() {
	verbose := flag.Bool("v", false, "list the tests citing each requirement")
	flag.Parse()

	spec := map[string]string{}                     // ID -> spec file
	docs, _ := filepath.Glob("docs/spec/[0-9]*.md") // the README only talks about IDs
	for _, doc := range docs {
		b, err := os.ReadFile(doc)
		if err != nil {
			fatal(err)
		}
		for _, m := range defined.FindAllStringSubmatch(string(b), -1) {
			if prev, dup := spec[m[1]]; dup && prev != doc {
				fatal(fmt.Errorf("%s is defined in both %s and %s", m[1], prev, doc))
			}
			spec[m[1]] = doc
		}
	}
	if len(spec) == 0 {
		fatal(fmt.Errorf("no requirements found under docs/spec (run from the repository root)"))
	}
	prefixes := map[string]bool{}
	for id := range spec {
		prefixes[strings.SplitN(id, "-", 2)[0]] = true
	}

	tests := map[string]map[string]bool{} // ID -> files
	unknown := map[string][]string{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n != "." && (strings.HasPrefix(n, ".") || n == "node_modules" || n == "bin") {
				return filepath.SkipDir
			}
			return nil
		}
		if !isTest(path) {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range cited.FindAllStringSubmatch(string(b), -1) {
			id := m[1]
			if !prefixes[strings.SplitN(id, "-", 2)[0]] {
				continue // UTF-8, SHA-1, ...
			}
			if _, ok := spec[id]; !ok {
				unknown[id] = append(unknown[id], path)
				continue
			}
			if tests[id] == nil {
				tests[id] = map[string]bool{}
			}
			tests[id][path] = true
		}
		return nil
	})
	if err != nil {
		fatal(err)
	}

	ids := make([]string, 0, len(spec))
	for id := range spec {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := strings.SplitN(ids[i], "-", 2), strings.SplitN(ids[j], "-", 2)
		if spec[ids[i]] != spec[ids[j]] {
			return spec[ids[i]] < spec[ids[j]]
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		x, _ := strconv.Atoi(a[1])
		y, _ := strconv.Atoi(b[1])
		return x < y
	})

	var missing []string
	for _, id := range ids {
		files := make([]string, 0, len(tests[id]))
		for f := range tests[id] {
			files = append(files, f)
		}
		sort.Strings(files)
		if len(files) == 0 {
			missing = append(missing, id)
		}
		if *verbose {
			fmt.Printf("%-8s %s\n", id, strings.Join(files, " "))
		}
	}

	fmt.Printf("spec-coverage: %d requirements, %d cited by tests\n", len(ids), len(ids)-len(missing))
	if len(missing) > 0 {
		fmt.Printf("not cited by any test: %s\n", strings.Join(missing, " "))
	}
	for id, files := range unknown {
		fmt.Printf("cited but not in the spec: %s (%s)\n", id, strings.Join(files, ", "))
	}
	if len(missing) > 0 || len(unknown) > 0 {
		os.Exit(1)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "spec-coverage:", err)
	os.Exit(2)
}
