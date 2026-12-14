package locate

import (
	"strings"
	"testing"
)

// Spec: WEB-27 — values that name an image in a shape that is not read are
// told apart from values that say nothing about it.
func TestValuesUnread(t *testing.T) {
	const running = podinfoImage + ":6.5.0"
	for name, c := range map[string]struct {
		values string
		where  string
	}{
		// Named, and not read.
		"a tag alone":                        {`{"image":{"tag":"6.5.0"}}`, "spec.values.image.tag"},
		"a tag beside a name under its key":  {`{"image":{"name":"ghcr.io/stefanprodan/podinfo","tag":"6.5.0"}}`, "spec.values.image.name"},
		"a tag beside a key that is not it":  {`{"image":{"repo":"stefanprodan/podinfo","tag":"6.5.0"}}`, "spec.values.image.tag"},
		"the whole reference, another key":   {`{"podinfoImage":"ghcr.io/stefanprodan/podinfo:6.5.0"}`, "spec.values.podinfoImage"},
		"the name with another tag":          {`{"app":{"ref":"ghcr.io/stefanprodan/podinfo:6.4.0"}}`, "spec.values.app.ref"},
		"the name alone":                     {`{"app":{"imageName":"ghcr.io/stefanprodan/podinfo"}}`, "spec.values.app.imageName"},
		"in a sequence":                      {`{"images":["redis:7","ghcr.io/stefanprodan/podinfo:6.5.0"]}`, "spec.values.images[1]"},
		"YAML, as a file holds it":           {"image:\n  tag: 6.5.0\n", "spec.values.image.tag"},
		"the first place, in the order read": {`{"a":{"tag":"6.5.0"},"b":{"tag":"6.5.0"}}`, "spec.values.a.tag"},

		// Read: there is a site, so nothing is unread.
		"repository and tag":       {`{"image":{"repository":"ghcr.io/stefanprodan/podinfo","tag":"6.5.0"}}`, ""},
		"one image string":         {`{"image":"ghcr.io/stefanprodan/podinfo:6.5.0"}`, ""},
		"a repository with no tag": {`{"image":{"repository":"ghcr.io/stefanprodan/podinfo"}}`, ""},

		// Says nothing about this image.
		"nothing":                              {``, ""},
		"other settings":                       {`{"replicaCount":2,"service":{"port":"6.5.0"}}`, ""},
		"the running tag under another key":    {`{"image":{"version":"6.5.0"}}`, ""},
		"another tag alone":                    {`{"image":{"tag":"6.4.0"}}`, ""},
		"the tag of another image":             {`{"proxy":{"repository":"ghcr.io/acme/proxy","tag":"6.5.0"}}`, ""},
		"another image as one string":          {`{"proxy":{"image":"ghcr.io/acme/proxy:6.5.0"}}`, ""},
		"a name that only ends like this one":  {`{"x":"example.com/ghcr.io/stefanprodan/podinfo:6.5.0"}`, ""},
		"a name this one only starts with":     {`{"x":"ghcr.io/stefanprodan/podinfo-extra:6.5.0"}`, ""},
		"the reference inside a longer string": {`{"args":["--image=ghcr.io/stefanprodan/podinfo:6.5.0"]}`, ""},
		"not a document":                       {`{`, ""},
	} {
		where, hint := ValuesUnread([]byte(c.values), running)
		if where != c.where {
			t.Errorf("%s: where = %q, want %q", name, where, c.where)
		}
		if (hint != "") != (where != "") {
			t.Errorf("%s: where = %q with hint %q", name, where, hint)
		}
		if hint != "" && (!strings.Contains(hint, "`repository: "+podinfoImage+"`") || !strings.Contains(hint, "`tag: 6.5.0`")) {
			t.Errorf("%s: hint = %q", name, hint)
		}
	}
	// A name of one word: with a tag it is a reference, alone it is a word.
	for values, want := range map[string]string{
		`{"ingress":{"className":"nginx"}}`:                                       "",
		`{"cache":{"kind":"nginx"},"replicaCount":2}`:                             "",
		`{"proxy":{"ref":"nginx:1.27"}}`:                                          "spec.values.proxy.ref",
		`{"proxy":{"ref":"nginx@sha256:abc"}}`:                                    "spec.values.proxy.ref",
		`{"ingress":{"className":"nginx"},"proxy":{"name":"nginx","tag":"1.27"}}`: "spec.values.proxy.tag",
	} {
		if where, _ := ValuesUnread([]byte(values), "nginx:1.27"); where != want {
			t.Errorf("%s: where = %q, want %q", values, where, want)
		}
	}
	if where, _ := ValuesUnread([]byte(`{"image":{"tag":"6.5.0"}}`), ""); where != "" {
		t.Errorf("a container that runs no image: %q", where)
	}
	// With no running tag, a tag cannot be the running one.
	if where, _ := ValuesUnread([]byte(`{"image":{"tag":""}}`), podinfoImage); where != "" {
		t.Errorf("no running tag: %q", where)
	}
}

// Spec: WEB-27 — the refusal of a change does not say the chart decides an
// image that the values name.
func TestValuesUnreadIsRefusedInItsOwnWords(t *testing.T) {
	one := func(values string) map[string]string {
		return map[string]string{"apps/release.yaml": release("podinfo", "apps", values)}
	}
	err := valuesErr(t, one("  values:\n    image:\n      tag: 6.5.0\n"), podinfoChart, "podinfod")
	wantReason(t, err, ReasonValuesImageNotFound)
	for _, want := range []string{"spec.values.image.tag", "in a shape flux-retro does not read", "`repository: " + podinfoImage + "`", "`tag: 6.5.0`"} {
		if !strings.Contains(err.Message, want) {
			t.Errorf("message lacks %q: %s", want, err.Message)
		}
	}
	if strings.Contains(err.Message, "defaults decide") {
		t.Errorf("message = %s", err.Message)
	}
	// Values that say nothing about it keep theirs.
	err = valuesErr(t, one("  values:\n    replicaCount: 2\n"), podinfoChart, "podinfod")
	if !strings.Contains(err.Message, "the chart's defaults decide it") {
		t.Errorf("message = %s", err.Message)
	}
}
