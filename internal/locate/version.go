package locate

import (
	"strings"

	"github.com/Masterminds/semver/v3"
	yaml "go.yaml.in/yaml/v3"

	"github.com/kingdonb/flux-retro/internal/yamledit"
)

// versionLine describes the one line of a kind that decides its version.
type versionLine struct {
	line string   // the name the line goes by
	top  []string // the mapping the line is in; a patch that sets it is refused
	key  string
}

var versionLines = map[string]versionLine{
	KindOCIRepository: {line: LineChart, top: []string{"spec", "ref"}, key: "tag"},
	KindFluxInstance:  {line: LineFlux, top: []string{"spec", "distribution"}, key: "version"},
}

// FluxManifests is the name of the artifact whose tags are Flux's releases,
// in the registry a FluxInstance installs from.
const FluxManifests = "flux-manifests"

// ExactVersion reports whether a FluxInstance version names one release, as
// opposed to a range the operator follows by itself.
func ExactVersion(v string) bool {
	_, err := semver.StrictNewVersion(strings.TrimPrefix(strings.TrimSpace(v), "v"))
	return err == nil
}

// versionSite finds the line that decides the version of a chart's
// OCIRepository (LOC-17) or of a FluxInstance (LOC-18).
func (w *walker) versionSite(c candidate, kind, line string) (Site, *Error) {
	vl := versionLines[kind]
	if line != vl.line {
		return Site{}, errf(ReasonContainerNotFound, "%s %s has no version line named %q; its line is %q", kind, c.name, line, vl.line)
	}

	names := map[string]bool{c.name: true}
	cur := c.name
	for _, f := range c.chain {
		for _, pt := range f.patches() {
			if where := w.patchesMapping(f, pt, kind, names, vl.top); where != "" {
				return Site{}, errf(ReasonUnsupportedPatch,
					"%s sets %s of %s %s; only what is written in %s is read",
					where, strings.Join(vl.top, "."), kind, c.name, c.file)
			}
		}
		cur = f.k.NamePrefix + cur + f.k.NameSuffix
		names[cur] = true
	}

	spec := yamledit.MapGet(c.root, "spec")
	at := yamledit.MapGet(spec, vl.top[1])
	where := strings.Join(vl.top, ".") + "." + vl.key
	value := text(at, vl.key)
	site := Site{
		File: c.file, Doc: c.doc, TagOnly: true, Tag: value,
		Path: append(yamledit.Keys(vl.top...), yamledit.Key(vl.key)),
	}

	switch kind {
	case KindOCIRepository:
		site.Image = strings.TrimPrefix(text(spec, "url"), "oci://")
		switch {
		case text(at, "digest") != "":
			return Site{}, errf(ReasonDigestPinned, "OCIRepository %s is pinned by spec.ref.digest", c.name)
		case text(at, "semver") != "":
			return Site{}, errf(ReasonFollowsRange,
				"OCIRepository %s follows the range %q by itself (spec.ref.semver); there is no pinned version to change", c.name, text(at, "semver"))
		case value == "":
			return Site{}, errf(ReasonVersionUnset, "OCIRepository %s has no spec.ref.tag, so it pulls `latest`; write the running version there to hand it over", c.name)
		}
	case KindFluxInstance:
		site.Image = strings.TrimSuffix(text(at, "registry"), "/") + "/" + FluxManifests
		switch {
		case value == "":
			return Site{}, errf(ReasonVersionUnset, "FluxInstance %s has no %s", c.name, where)
		case !strings.Contains(value, "${") && !ExactVersion(value):
			return Site{}, errf(ReasonFollowsRange,
				"FluxInstance %s follows the range %q by itself; there is no pinned version to change", c.name, value)
		}
	}
	if strings.Contains(value, "${") {
		return Site{}, errf(ReasonSubstituted, "%s uses variable substitution: %q", where, value)
	}
	return site, nil
}

// patchesMapping reports, by naming it, a patch that sets something in or
// above the mapping at top of an object of the given kind.
func (w *walker) patchesMapping(f *frame, pt patchSource, kind string, names map[string]bool, top []string) string {
	docs, _, where := w.patchDocs(f, pt)
	pointer := "/" + strings.Join(top, "/")
	for _, doc := range docs {
		root := yamledit.Root(doc)
		if root == nil {
			continue
		}
		if root.Kind == yaml.SequenceNode { // JSON6902 operations
			if !targetMatches(pt.target, kind, names, false) {
				continue
			}
			for _, op := range root.Content {
				// The mapping itself, something in it, or something it is in.
				if p := scalar(op, "path"); p == pointer || strings.HasPrefix(p, pointer+"/") || (p != "" && strings.HasPrefix(pointer, p+"/")) {
					return where
				}
			}
			continue
		}
		if pt.json || root.Kind != yaml.MappingNode {
			continue
		}
		if pt.target != nil {
			if !targetMatches(pt.target, kind, names, true) {
				continue
			}
		} else if scalar(root, "kind") != kind || !names[scalar(yamledit.MapGet(root, "metadata"), "name")] {
			continue
		}
		at := root
		for _, key := range top {
			at = yamledit.MapGet(at, key)
		}
		if at != nil {
			return where
		}
	}
	return ""
}
