package yamledit

import (
	"strings"
	"testing"
)

const deployment = `# Top-of-file comment that must survive.
apiVersion: apps/v1
kind: Deployment
metadata:
  name: podinfo   # the name
  namespace: default
spec:
  replicas: 2

  template:
    spec:
      containers:
        # the main container
        - name: app
          image: ghcr.io/stefanprodan/podinfo:6.5.0
          args: ["--port=9898", "--level=info"]
        - name: sidecar
          image: "envoyproxy/envoy:v1.30.0"
      initContainers:
      - name: migrate
        image: 'example.com/migrate:1'
`

var (
	appImage     = Path{Key("spec"), Key("template"), Key("spec"), Key("containers"), Match("name", "app"), Key("image")}
	sidecarImage = Path{Key("spec"), Key("template"), Key("spec"), Key("containers"), Match("name", "sidecar"), Key("image")}
	migrateImage = Path{Key("spec"), Key("template"), Key("spec"), Key("initContainers"), Match("name", "migrate"), Key("image")}
	annotations  = Keys("metadata", "annotations")
)

// diffLines returns the lines that are in got but not in want and vice versa,
// so tests can assert that an edit touched exactly the intended lines.
func diffLines(want, got string) (removed, added []string) {
	count := map[string]int{}
	for _, l := range strings.SplitAfter(want, "\n") {
		count[l]++
	}
	for _, l := range strings.SplitAfter(got, "\n") {
		if count[l] > 0 {
			count[l]--
		} else {
			added = append(added, l)
		}
	}
	for _, l := range strings.SplitAfter(want, "\n") {
		if count[l] > 0 {
			count[l]--
			removed = append(removed, l)
		}
	}
	return removed, added
}

func expectDiff(t *testing.T, before, after string, wantRemoved, wantAdded []string) {
	t.Helper()
	removed, added := diffLines(before, after)
	if strings.Join(removed, "") != strings.Join(wantRemoved, "") || strings.Join(added, "") != strings.Join(wantAdded, "") {
		t.Fatalf("unexpected diff\nremoved: %q\nadded:   %q\nwant removed: %q\nwant added:   %q\n--- result ---\n%s",
			removed, added, wantRemoved, wantAdded, after)
	}
}

func must(t *testing.T) func([]byte, error) string {
	return func(b []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return string(b)
	}
}

func TestSetMarker(t *testing.T) {
	t.Run("YML-1 appends the marker and changes nothing else", func(t *testing.T) {
		out := must(t)(SetMarker([]byte(deployment), 0, appImage, "default:podinfo-app"))
		expectDiff(t, deployment, out,
			[]string{"          image: ghcr.io/stefanprodan/podinfo:6.5.0\n"},
			[]string{"          image: ghcr.io/stefanprodan/podinfo:6.5.0 # {\"$imagepolicy\": \"default:podinfo-app\"}\n"})
	})
	t.Run("YML-1 works on double- and single-quoted values", func(t *testing.T) {
		out := must(t)(SetMarker([]byte(deployment), 0, sidecarImage, "default:p"))
		if !strings.Contains(out, `image: "envoyproxy/envoy:v1.30.0" # {"$imagepolicy": "default:p"}`+"\n") {
			t.Fatalf("double-quoted:\n%s", out)
		}
		out = must(t)(SetMarker([]byte(deployment), 0, migrateImage, "default:p"))
		if !strings.Contains(out, `image: 'example.com/migrate:1' # {"$imagepolicy": "default:p"}`+"\n") {
			t.Fatalf("single-quoted:\n%s", out)
		}
	})
	t.Run("YML-2 same marker twice is a no-op", func(t *testing.T) {
		once := must(t)(SetMarker([]byte(deployment), 0, appImage, "default:podinfo-app"))
		twice := must(t)(SetMarker([]byte(once), 0, appImage, "default:podinfo-app"))
		if once != twice {
			t.Fatal("second SetMarker changed the file")
		}
	})
	t.Run("YML-3 a marker for another policy is refused", func(t *testing.T) {
		theirs := strings.Replace(deployment, "podinfo:6.5.0\n", "podinfo:6.5.0 # {\"$imagepolicy\": \"flux-system:handwritten\"}\n", 1)
		_, err := SetMarker([]byte(theirs), 0, appImage, "default:podinfo-app")
		if !IsReason(err, ReasonForeignMarker) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("YML-4 an ordinary comment moves to the line above", func(t *testing.T) {
		in := strings.Replace(deployment, "podinfo:6.5.0\n", "podinfo:6.5.0   # pinned until Q3\n", 1)
		out := must(t)(SetMarker([]byte(in), 0, appImage, "default:p"))
		expectDiff(t, in, out,
			[]string{"          image: ghcr.io/stefanprodan/podinfo:6.5.0   # pinned until Q3\n"},
			[]string{
				"          # pinned until Q3\n",
				"          image: ghcr.io/stefanprodan/podinfo:6.5.0 # {\"$imagepolicy\": \"default:p\"}\n",
			})
	})
	t.Run("YML-1 tag-only site in a kustomization", func(t *testing.T) {
		in := "images:\n  - name: podinfo\n    newTag: 6.5.0\n"
		out := must(t)(SetMarker([]byte(in), 0, Path{Key("images"), Index(0), Key("newTag")}, "default:p:tag"))
		want := "images:\n  - name: podinfo\n    newTag: 6.5.0 # {\"$imagepolicy\": \"default:p:tag\"}\n"
		if out != want {
			t.Fatalf("got:\n%s", out)
		}
	})
}

func TestRemoveMarker(t *testing.T) {
	marked := must(t)(SetMarker([]byte(deployment), 0, appImage, "default:podinfo-app"))

	t.Run("YML-5 removes our marker and restores the original bytes", func(t *testing.T) {
		out := must(t)(RemoveMarker([]byte(marked), 0, appImage, "default:podinfo-app"))
		if out != deployment {
			t.Fatalf("not restored:\n%s", out)
		}
	})
	t.Run("YML-5 no marker is a no-op", func(t *testing.T) {
		out := must(t)(RemoveMarker([]byte(deployment), 0, appImage, "default:podinfo-app"))
		if out != deployment {
			t.Fatal("file changed")
		}
	})
	t.Run("YML-5 a foreign marker is left alone", func(t *testing.T) {
		out := must(t)(RemoveMarker([]byte(marked), 0, appImage, "default:someone-else"))
		if out != marked {
			t.Fatal("foreign marker was removed")
		}
	})
	t.Run("YML-5 an ordinary comment is left alone", func(t *testing.T) {
		in := strings.Replace(deployment, "podinfo:6.5.0\n", "podinfo:6.5.0 # keep me\n", 1)
		out := must(t)(RemoveMarker([]byte(in), 0, appImage, "default:podinfo-app"))
		if out != in {
			t.Fatal("comment was removed")
		}
	})
}

func TestSetScalar(t *testing.T) {
	t.Run("YML-6 plain value, marker kept", func(t *testing.T) {
		marked := must(t)(SetMarker([]byte(deployment), 0, appImage, "default:p"))
		out := must(t)(SetScalar([]byte(marked), 0, appImage, "ghcr.io/stefanprodan/podinfo:6.7.1"))
		expectDiff(t, marked, out,
			[]string{"          image: ghcr.io/stefanprodan/podinfo:6.5.0 # {\"$imagepolicy\": \"default:p\"}\n"},
			[]string{"          image: ghcr.io/stefanprodan/podinfo:6.7.1 # {\"$imagepolicy\": \"default:p\"}\n"})
	})
	t.Run("YML-6 quoting style is kept", func(t *testing.T) {
		out := must(t)(SetScalar([]byte(deployment), 0, sidecarImage, "envoyproxy/envoy:v1.31.0"))
		if !strings.Contains(out, `image: "envoyproxy/envoy:v1.31.0"`+"\n") {
			t.Fatalf("double:\n%s", out)
		}
		out = must(t)(SetScalar([]byte(deployment), 0, migrateImage, "example.com/migrate:2"))
		if !strings.Contains(out, `image: 'example.com/migrate:2'`+"\n") {
			t.Fatalf("single:\n%s", out)
		}
	})
	t.Run("YML-6 a tag that YAML would read as a number is quoted", func(t *testing.T) {
		in := "images:\n  - name: app\n    newTag: v1\n"
		out := must(t)(SetScalar([]byte(in), 0, Path{Key("images"), Index(0), Key("newTag")}, "1.10"))
		if out != "images:\n  - name: app\n    newTag: \"1.10\"\n" {
			t.Fatalf("got:\n%s", out)
		}
	})
	t.Run("YML-6 same value is a no-op", func(t *testing.T) {
		out := must(t)(SetScalar([]byte(deployment), 0, appImage, "ghcr.io/stefanprodan/podinfo:6.5.0"))
		if out != deployment {
			t.Fatal("file changed")
		}
	})
}

func TestSetMapEntry(t *testing.T) {
	const key = "image-automation.fluxcd.io/automated"

	t.Run("YML-7 creates the mapping under its parent", func(t *testing.T) {
		out := must(t)(SetMapEntry([]byte(deployment), 0, annotations, key, "true"))
		expectDiff(t, deployment, out, nil, []string{
			"  annotations:\n",
			"    image-automation.fluxcd.io/automated: \"true\"\n",
		})
		// And it lands at the end of metadata, where a person would put it.
		if !strings.Contains(out, "  namespace: default\n  annotations:\n    "+key+": \"true\"\nspec:\n") {
			t.Fatalf("misplaced:\n%s", out)
		}
	})
	t.Run("YML-7 inserts into an existing mapping", func(t *testing.T) {
		in := strings.Replace(deployment, "  namespace: default\n", "  namespace: default\n  annotations:\n    team: web  # owner\n", 1)
		out := must(t)(SetMapEntry([]byte(in), 0, annotations, key, "true"))
		expectDiff(t, in, out, nil, []string{"    image-automation.fluxcd.io/automated: \"true\"\n"})
		if !strings.Contains(out, "    team: web  # owner\n    "+key+": \"true\"\nspec:\n") {
			t.Fatalf("misplaced:\n%s", out)
		}
	})
	t.Run("YML-7 appends after nested values, block scalars and before trailing comments", func(t *testing.T) {
		in := "metadata:\n  name: x\n  labels:\n    app: x\n  annotations:\n    note: |\n      # not a comment\n      text\n\n    list: >-\n      folded\n\n  # about spec\nspec: {}\n"
		out := must(t)(SetMapEntry([]byte(in), 0, annotations, key, "true"))
		want := strings.Replace(in, "      folded\n", "      folded\n    "+key+": \"true\"\n", 1)
		if out != want {
			t.Fatalf("got:\n%s", out)
		}
		// A new mapping goes after the parent's last entry, nested content included.
		in = "metadata:\n  name: x\n  labels:\n    app: x\n    tier: web\n\n# top-level comment\nspec: {}\n"
		out = must(t)(SetMapEntry([]byte(in), 0, annotations, key, "true"))
		want = strings.Replace(in, "    tier: web\n", "    tier: web\n  annotations:\n    "+key+": \"true\"\n", 1)
		if out != want {
			t.Fatalf("got:\n%s", out)
		}
	})
	t.Run("YML-7 YML-9 appends at the end of a file with and without a final newline", func(t *testing.T) {
		for _, tail := range []string{"\n", ""} {
			in := "kind: Deployment\nmetadata:\n  name: x" + tail
			out := must(t)(SetMapEntry([]byte(in), 0, annotations, key, "true"))
			want := "kind: Deployment\nmetadata:\n  name: x\n  annotations:\n    " + key + ": \"true\"" + tail
			if out != want {
				t.Fatalf("got %q", out)
			}
			if back := must(t)(RemoveMapEntry([]byte(out), 0, annotations, key)); back != in {
				t.Fatalf("round trip: %q", back)
			}
		}
	})
	t.Run("YML-7 replaces an existing value, whatever its quoting", func(t *testing.T) {
		for _, old := range []string{`"false"`, `'false'`, `false`} {
			in := strings.Replace(deployment, "  namespace: default\n",
				"  namespace: default\n  annotations:\n    "+key+": "+old+" # toggle\n", 1)
			out := must(t)(SetMapEntry([]byte(in), 0, annotations, key, "true"))
			expectDiff(t, in, out,
				[]string{"    " + key + ": " + old + " # toggle\n"},
				[]string{"    " + key + ": \"true\" # toggle\n"})
		}
	})
	t.Run("YML-7 same value is a no-op", func(t *testing.T) {
		once := must(t)(SetMapEntry([]byte(deployment), 0, annotations, key, "true"))
		twice := must(t)(SetMapEntry([]byte(once), 0, annotations, key, "true"))
		if once != twice {
			t.Fatal("file changed")
		}
	})
	t.Run("YML-7 fills an empty or null mapping", func(t *testing.T) {
		for _, empty := range []string{"annotations: {}", "annotations:", "annotations: null", "annotations: {} # none yet"} {
			in := strings.Replace(deployment, "  namespace: default\n", "  namespace: default\n  "+empty+"\n", 1)
			out := must(t)(SetMapEntry([]byte(in), 0, annotations, key, "true"))
			comment := ""
			if strings.Contains(empty, "#") {
				comment = " # none yet"
			}
			removed := []string{"  " + empty + "\n"}
			added := []string{"  annotations:" + comment + "\n", "    " + key + ": \"true\"\n"}
			if removed[0] == added[0] { // the key line was already bare
				removed, added = nil, added[1:]
			}
			expectDiff(t, in, out, removed, added)
		}
	})
	t.Run("YML-7 follows the document's indentation step", func(t *testing.T) {
		in := "kind: Deployment\nmetadata:\n    name: wide\nspec: {}\n"
		out := must(t)(SetMapEntry([]byte(in), 0, annotations, key, "true"))
		want := "kind: Deployment\nmetadata:\n    name: wide\n    annotations:\n        " + key + ": \"true\"\nspec: {}\n"
		if out != want {
			t.Fatalf("got:\n%s", out)
		}
	})
}

func TestRemoveMapEntry(t *testing.T) {
	const key = "image-automation.fluxcd.io/automated"

	t.Run("YML-8 set then remove restores the original bytes", func(t *testing.T) {
		with := must(t)(SetMapEntry([]byte(deployment), 0, annotations, key, "true"))
		out := must(t)(RemoveMapEntry([]byte(with), 0, annotations, key))
		if out != deployment {
			t.Fatalf("not restored:\n%s", out)
		}
	})
	t.Run("YML-8 other entries keep the mapping", func(t *testing.T) {
		in := strings.Replace(deployment, "  namespace: default\n",
			"  namespace: default\n  annotations:\n    team: web\n    "+key+": \"true\"\n", 1)
		out := must(t)(RemoveMapEntry([]byte(in), 0, annotations, key))
		expectDiff(t, in, out, []string{"    " + key + ": \"true\"\n"}, nil)
	})
	t.Run("YML-8 absent key or mapping is a no-op", func(t *testing.T) {
		if out := must(t)(RemoveMapEntry([]byte(deployment), 0, annotations, key)); out != deployment {
			t.Fatal("file changed (no mapping)")
		}
		in := strings.Replace(deployment, "  namespace: default\n", "  namespace: default\n  annotations:\n    team: web\n", 1)
		if out := must(t)(RemoveMapEntry([]byte(in), 0, annotations, key)); out != in {
			t.Fatal("file changed (no key)")
		}
	})
}

func TestFilePreservation(t *testing.T) {
	t.Run("YML-9 CRLF line endings", func(t *testing.T) {
		in := strings.ReplaceAll(deployment, "\n", "\r\n")
		out := must(t)(SetMarker([]byte(in), 0, appImage, "default:p"))
		if strings.Count(out, "\r\n") != strings.Count(in, "\r\n") || strings.Count(out, "\n") != strings.Count(out, "\r\n") {
			t.Fatal("line endings changed")
		}
		out = must(t)(SetMapEntry([]byte(in), 0, annotations, "k", "v"))
		if !strings.Contains(out, "  annotations:\r\n    k: \"v\"\r\n") {
			t.Fatalf("inserted lines are not CRLF: %q", out)
		}
		if back := must(t)(RemoveMapEntry([]byte(out), 0, annotations, "k")); back != in {
			t.Fatal("CRLF round trip failed")
		}
	})
	t.Run("YML-9 no final newline", func(t *testing.T) {
		in := "kind: Deployment\nmetadata:\n  name: x\nspec:\n  image: app:1"
		out := must(t)(SetMarker([]byte(in), 0, Keys("spec", "image"), "ns:p"))
		if out != in+` # {"$imagepolicy": "ns:p"}` {
			t.Fatalf("got %q", out)
		}
		if back := must(t)(RemoveMarker([]byte(out), 0, Keys("spec", "image"), "ns:p")); back != in {
			t.Fatalf("round trip: %q", back)
		}
		out = must(t)(SetScalar([]byte(in), 0, Keys("spec", "image"), "app:2"))
		if out != "kind: Deployment\nmetadata:\n  name: x\nspec:\n  image: app:2" {
			t.Fatalf("got %q", out)
		}
	})
	t.Run("YML-10 multi-document: only the addressed document changes", func(t *testing.T) {
		in := "# first\napiVersion: v1\nkind: Service\nmetadata:\n  name: a\n---\n" + deployment + "---\nkind: ConfigMap\nmetadata:\n  name: z\n"
		out := must(t)(SetMarker([]byte(in), 1, appImage, "default:p"))
		expectDiff(t, in, out,
			[]string{"          image: ghcr.io/stefanprodan/podinfo:6.5.0\n"},
			[]string{"          image: ghcr.io/stefanprodan/podinfo:6.5.0 # {\"$imagepolicy\": \"default:p\"}\n"})
		out = must(t)(SetMapEntry([]byte(in), 2, annotations, "k", "v"))
		if !strings.HasSuffix(out, "kind: ConfigMap\nmetadata:\n  name: z\n  annotations:\n    k: \"v\"\n") {
			t.Fatalf("got:\n%s", out)
		}
		out = must(t)(SetMapEntry([]byte(in), 0, annotations, "k", "v"))
		if !strings.HasPrefix(out, "# first\napiVersion: v1\nkind: Service\nmetadata:\n  name: a\n  annotations:\n    k: \"v\"\n---\n") {
			t.Fatalf("got:\n%s", out)
		}
		if _, err := SetMarker([]byte(in), 0, appImage, "default:p"); !IsReason(err, ReasonNotFound) {
			t.Fatalf("doc 0 has no containers; err = %v", err)
		}
	})
	t.Run("YML-9 non-ASCII before the value", func(t *testing.T) {
		in := "\"ключ\": {\"x\": 1}\nспек:\n  image: app:1 \n"
		out := must(t)(SetMarker([]byte(in), 0, Keys("спек", "image"), "ns:p"))
		if !strings.Contains(out, "  image: app:1 # {\"$imagepolicy\": \"ns:p\"}\n") {
			t.Fatalf("got %q", out)
		}
	})
}

func TestRefusals(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		path Path
	}{
		{"YML-11 flow-style container",
			"spec:\n  containers:\n    - {name: app, image: \"app:1\"}\n",
			Path{Key("spec"), Key("containers"), Match("name", "app"), Key("image")}},
		{"YML-11 block scalar",
			"spec:\n  image: >-\n    app:1\n", Keys("spec", "image")},
		{"YML-11 multi-line plain scalar",
			"spec:\n  image: app\n    continued\n", Keys("spec", "image")},
		{"YML-11 multi-line quoted scalar",
			"spec:\n  image: \"app\n    :1\"\n", Keys("spec", "image")},
		{"YML-11 alias",
			"base: &img app:1\nspec:\n  image: *img\n", Keys("spec", "image")},
		{"YML-11 anchored value",
			"spec:\n  image: &img app:1\nother: *img\n", Keys("spec", "image")},
		{"YML-11 value on the next line",
			"spec:\n  image:\n    app:1\n", Keys("spec", "image")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := SetMarker([]byte(c.yaml), 0, c.path, "ns:p"); !IsReason(err, ReasonUnsupported) {
				t.Errorf("SetMarker err = %v", err)
			}
			if _, err := SetScalar([]byte(c.yaml), 0, c.path, "app:2"); !IsReason(err, ReasonUnsupported) {
				t.Errorf("SetScalar err = %v", err)
			}
		})
	}
	t.Run("YML-11 entry sharing a line with a sequence dash", func(t *testing.T) {
		in := "items:\n  - name: a\n    v: 1\n"
		if _, err := SetMapEntry([]byte(in), 0, Path{Key("items"), Index(0)}, "k", "v"); !IsReason(err, ReasonUnsupported) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("YML-11 invalid YAML", func(t *testing.T) {
		if _, err := SetMarker([]byte("a: [unclosed\n"), 0, Keys("a"), "ns:p"); !IsReason(err, ReasonUnsupported) {
			t.Fatalf("err = %v", err)
		}
	})
}

// Spec: YML-12. The verifier is the last line of defence, so test it directly
// by handing it an edit that is not what the tree says it should be.
func TestVerifyCatchesUnintendedChanges(t *testing.T) {
	f, err := load([]byte("a: 1\nb: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.verify([]byte("a: 1\nb: 3\n"), nil); !IsReason(err, ReasonInternal) {
		t.Errorf("changed value: err = %v", err)
	}
	if _, err := f.verify([]byte("a: 1\n"), nil); !IsReason(err, ReasonInternal) {
		t.Errorf("dropped key: err = %v", err)
	}
	if _, err := f.verify([]byte("a: 1\nb: \"2\"\n"), nil); !IsReason(err, ReasonInternal) {
		t.Errorf("changed type: err = %v", err)
	}
	if _, err := f.verify([]byte("a: 1\n---\nb: 2\n"), nil); !IsReason(err, ReasonInternal) {
		t.Errorf("split document: err = %v", err)
	}
	if _, err := f.verify([]byte("a: 1 # c\nb: 2\n"), nil); err != nil {
		t.Errorf("comment-only change should verify: %v", err)
	}
}

func TestReadScalarAndMarkers(t *testing.T) {
	marked := must(t)(SetMarker([]byte(deployment), 0, appImage, "default:podinfo-app"))
	s, err := ReadScalar([]byte(marked), 0, appImage)
	if err != nil {
		t.Fatal(err)
	}
	if s.Value != "ghcr.io/stefanprodan/podinfo:6.5.0" || s.Marker != "default:podinfo-app" {
		t.Fatalf("got %+v", s)
	}
	// Flux's own documented spelling, and a compact one, both parse.
	for _, c := range []string{`{"$imagepolicy": "flux-system:podinfo"}`, `{"$imagepolicy":"flux-system:podinfo"}`} {
		if ref, ok := ParseMarker(c); !ok || ref != "flux-system:podinfo" {
			t.Errorf("ParseMarker(%q) = %q, %v", c, ref, ok)
		}
	}
	for _, c := range []string{"", "pinned", `{"other": "x"}`, `{"$imagepolicy": 3}`} {
		if _, ok := ParseMarker(c); ok {
			t.Errorf("ParseMarker(%q) accepted", c)
		}
	}
}
