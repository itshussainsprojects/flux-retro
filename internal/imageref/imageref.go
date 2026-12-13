// Package imageref splits container image references without normalising them.
//
// Flux writes `<ImageRepository.spec.image>:<tag>` back at a setter marker, so
// the name must stay byte-for-byte what the manifest author wrote: `nginx`
// must not become `index.docker.io/library/nginx`.
package imageref

import (
	"regexp"
	"strings"
)

// Ref is an image reference split into its parts. Tag and Digest may be empty.
type Ref struct {
	Name   string
	Tag    string
	Digest string
}

// Parse splits an image reference into name, tag and digest.
func Parse(s string) Ref {
	var r Ref
	r.Name = strings.TrimSpace(s)
	if i := strings.Index(r.Name, "@"); i >= 0 {
		r.Digest = r.Name[i+1:]
		r.Name = r.Name[:i]
	}
	// A colon is a tag separator only if no path separator follows it;
	// otherwise it is a registry port (localhost:5000/app).
	if i := strings.LastIndex(r.Name, ":"); i >= 0 && !strings.Contains(r.Name[i+1:], "/") {
		r.Tag = r.Name[i+1:]
		r.Name = r.Name[:i]
	}
	return r
}

// String reassembles the reference.
func (r Ref) String() string {
	s := r.Name
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

var tagRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// ValidTag reports whether tag is a syntactically valid image tag (GIT-11).
func ValidTag(tag string) bool { return tagRE.MatchString(tag) }
