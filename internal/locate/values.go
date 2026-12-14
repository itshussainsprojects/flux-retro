package locate

import (
	"fmt"
	"strings"

	yaml "go.yaml.in/yaml/v3"

	"github.com/kingdonb/flux-retro/internal/imageref"
	"github.com/kingdonb/flux-retro/internal/yamledit"
)

// valuesMatch is a place in a HelmRelease's values that names an image.
type valuesMatch struct {
	path    yamledit.Path
	where   string // dotted, for messages
	tagOnly bool
	value   string // the scalar at the site; "" when the place sets no tag
	tag     string
	digest  bool
}

type valuesSearch struct {
	live  imageref.Ref
	found []valuesMatch
}

// valuesSite finds the place in a HelmRelease's spec.values that decides the
// tag of a container running the given image (LOC-13 to LOC-16).
func (w *walker) valuesSite(c candidate, container, running string) (Site, *Error) {
	live := imageref.Parse(running)
	if live.Name == "" {
		return Site{}, errf(ReasonContainerNotFound, "container %q is not running an image", container)
	}

	names := map[string]bool{c.name: true}
	cur := c.name
	for _, f := range c.chain {
		for _, pt := range f.patches() {
			if where := w.patchesValues(f, pt, names); where != "" {
				return Site{}, errf(ReasonUnsupportedPatch,
					"%s sets values of HelmRelease %s; only the values written in %s are read", where, c.name, c.file)
			}
		}
		cur = f.k.NamePrefix + cur + f.k.NameSuffix
		names[cur] = true
	}

	spec := yamledit.MapGet(c.root, "spec")
	for _, pr := range items(yamledit.MapGet(spec, "postRenderers")) {
		for _, img := range items(yamledit.MapGet(yamledit.MapGet(pr, "kustomize"), "images")) {
			if text(img, "name") == live.Name || text(img, "newName") == live.Name {
				return Site{}, errf(ReasonPostRendered,
					"a post-renderer of HelmRelease %s sets image %s after the values are rendered", c.name, live.Name)
			}
		}
	}

	search := &valuesSearch{live: live}
	if values := yamledit.MapGet(spec, "values"); values != nil {
		search.walk(values, yamledit.Keys("spec", "values"), "spec.values", 0)
	}
	switch len(search.found) {
	case 0:
		hint := valuesHint(live)
		if where := unread(yamledit.MapGet(spec, "values"), live, "spec.values", 0); where != "" {
			// Named, in a shape that is not read: the chart's defaults do
			// not decide it, and saying so would be untrue (WEB-27).
			return Site{}, errf(ReasonValuesImageNotFound,
				"%s of HelmRelease %s names image %s in a shape flux-retro does not read; to change that, %s",
				where, c.name, live.Name, hint)
		}
		if len(items(yamledit.MapGet(spec, "valuesFrom"))) > 0 {
			return Site{}, errf(ReasonValuesImageNotFound,
				"nothing in spec.values of HelmRelease %s names image %s; the chart's defaults or spec.valuesFrom decide it. Inline values win over both: %s",
				c.name, live.Name, hint)
		}
		return Site{}, errf(ReasonValuesImageNotFound,
			"nothing in spec.values of HelmRelease %s names image %s; the chart's defaults decide it. To change that, %s",
			c.name, live.Name, hint)
	case 1:
	default:
		var places []string
		for _, m := range search.found {
			places = append(places, m.where)
		}
		return Site{}, errf(ReasonAmbiguousValues, "image %s is named in more than one place in the values of HelmRelease %s: %s",
			live.Name, c.name, strings.Join(places, ", "))
	}

	m := search.found[0]
	switch {
	case m.value == "":
		return Site{}, errf(ReasonValuesTagUnset,
			"%s names image %s without a tag, so the chart's default decides it; write the running tag there to hand it over",
			m.where, live.Name)
	case strings.Contains(m.value, "${"):
		return Site{}, errf(ReasonSubstituted, "%s uses variable substitution: %q", m.where, m.value)
	case m.digest:
		return Site{}, errf(ReasonDigestPinned, "%s pins image %s by digest", m.where, live.Name)
	}
	return Site{File: c.file, Doc: c.doc, Path: m.path, TagOnly: m.tagOnly, Image: live.Name, Tag: m.tag}, nil
}

// How a HelmRelease's values decide the tag of an image (ValuesPin).
const (
	// PinTag: a `tag` of its own beside the `repository`. The line can be
	// taken out, and the chart's own tag then applies.
	PinTag = "tag"
	// PinImage: part of one `image: name:tag` string.
	PinImage = "image"
	// PinOther: a digest or a variable decides it (LOC-15).
	PinOther = "other"
)

// ValuesPin reports how a HelmRelease's values decide the tag of the image
// a container runs, found the way valuesSite finds it (LOC-13). values is
// the document as the cluster holds it, JSON or YAML. It is "" when the
// values set no tag for the image: the chart's own values decide it then.
func ValuesPin(values []byte, running string) string {
	live := imageref.Parse(running)
	if live.Name == "" || len(values) == 0 {
		return ""
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(values, &doc); err != nil || len(doc.Content) == 0 {
		return ""
	}
	search := &valuesSearch{live: live}
	search.walk(doc.Content[0], yamledit.Keys("spec", "values"), "spec.values", 0)
	pin := ""
	for _, m := range search.found {
		switch {
		case m.digest || strings.Contains(m.value, "${"):
			return PinOther
		case m.value == "":
		case !m.tagOnly:
			pin = PinImage
		case pin == "":
			pin = PinTag
		}
	}
	return pin
}

func orLatest(tag string) string {
	if tag == "" {
		return "<the running tag>"
	}
	return tag
}

// walk searches mappings and sequences at any depth. Aliases are not
// followed: the line an alias points at is found where it is written.
func (v *valuesSearch) walk(n *yaml.Node, p yamledit.Path, where string, depth int) {
	if n == nil || depth > maxDepth {
		return
	}
	switch n.Kind {
	case yaml.MappingNode:
		v.split(n, p, where)
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, child := n.Content[i].Value, n.Content[i+1]
			cp := append(append(yamledit.Path{}, p...), yamledit.Key(key))
			cw := where + "." + key
			if key == "image" && child.Kind == yaml.ScalarNode {
				v.whole(child, cp, cw)
			}
			v.walk(child, cp, cw, depth+1)
		}
	case yaml.SequenceNode:
		for i, child := range n.Content {
			cp := append(append(yamledit.Path{}, p...), yamledit.Index(i))
			v.walk(child, cp, fmt.Sprintf("%s[%d]", where, i), depth+1)
		}
	}
}

// split matches `repository` (with `registry`) and `tag` in one mapping.
func (v *valuesSearch) split(n *yaml.Node, p yamledit.Path, where string) {
	repo := text(n, "repository")
	if repo == "" {
		return
	}
	registry := strings.TrimSuffix(text(n, "registry"), "/")
	switch {
	case registry != "":
		if registry+"/"+repo != v.live.Name {
			return
		}
	case repo != v.live.Name && !strings.HasSuffix(v.live.Name, "/"+repo):
		return
	}
	tag := text(n, "tag")
	v.found = append(v.found, valuesMatch{
		path:    append(append(yamledit.Path{}, p...), yamledit.Key("tag")),
		where:   where + ".tag",
		tagOnly: true,
		value:   tag,
		tag:     tag,
		digest:  text(n, "digest") != "" || strings.Contains(tag, "@"),
	})
	if tag == "" {
		v.found[len(v.found)-1].where = where
	}
}

// whole matches a single `image: name:tag` string.
func (v *valuesSearch) whole(n *yaml.Node, p yamledit.Path, where string) {
	ref := imageref.Parse(n.Value)
	if ref.Name != v.live.Name {
		return
	}
	m := valuesMatch{path: p, where: where, value: n.Value, tag: ref.Tag, digest: ref.Digest != ""}
	if ref.Tag == "" && ref.Digest == "" {
		m.value = ""
	}
	v.found = append(v.found, m)
}

// patchesValues reports, by naming it, a patch that sets something under the
// spec.values of the HelmRelease (LOC-15).
func (w *walker) patchesValues(f *frame, pt patchSource, names map[string]bool) string {
	docs, _, where := w.patchDocs(f, pt)
	for _, doc := range docs {
		root := yamledit.Root(doc)
		if root == nil {
			continue
		}
		if root.Kind == yaml.SequenceNode { // JSON6902 operations
			if !targetMatches(pt.target, KindHelmRelease, names, false) {
				continue
			}
			for _, op := range root.Content {
				if p := scalar(op, "path"); p == "/spec" || p == "/spec/values" || strings.HasPrefix(p, "/spec/values/") {
					return where
				}
			}
			continue
		}
		if pt.json || root.Kind != yaml.MappingNode {
			continue
		}
		if pt.target != nil {
			if !targetMatches(pt.target, KindHelmRelease, names, true) {
				continue
			}
		} else if scalar(root, "kind") != KindHelmRelease || !names[scalar(yamledit.MapGet(root, "metadata"), "name")] {
			continue
		}
		if yamledit.MapGet(yamledit.MapGet(root, "spec"), "values") != nil {
			return where
		}
	}
	return ""
}

// text is a mapping's scalar value for a key; a null counts as empty.
func text(m *yaml.Node, key string) string {
	if v := yamledit.MapGet(m, key); v != nil && v.Kind == yaml.ScalarNode && v.Tag != "!!null" {
		return v.Value
	}
	return ""
}

func items(seq *yaml.Node) []*yaml.Node {
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil
	}
	return seq.Content
}
