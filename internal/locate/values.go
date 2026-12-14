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
	at      origin // where the scalar at the site is written
	where   string // dotted, for messages
	tagOnly bool
	value   string // the scalar at the site; "" when the place sets no tag
	tag     string
	digest  bool
	// over is where a value is that the site's scalar replaced, and
	// contested the two files that both set a list the place is in (DSC-18).
	over, contested string
}

type valuesSearch struct {
	live  imageref.Ref
	found []valuesMatch
	// l is what patches laid over the values, nil when there is nothing but
	// the document. base is the document's own file.
	l         *layers
	base      string
	contested string
}

// valuesSite finds the place in a HelmRelease's spec.values that decides the
// tag of a container running the given image (LOC-13 to LOC-16), in the
// document or in a patch an overlay lays over it (DSC-18).
func (w *walker) valuesSite(c candidate, container, running string) (Site, *Error) {
	live := imageref.Parse(running)
	if live.Name == "" {
		return Site{}, errf(ReasonContainerNotFound, "container %q is not running an image", container)
	}

	l, lerr := w.layers(c)
	if lerr != nil {
		return Site{}, lerr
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

	search := &valuesSearch{live: live, l: l, base: c.file}
	search.walk(l.root, l.at, "spec.values", 0)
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
	case m.contested != "":
		return Site{}, errf(ReasonUnsupportedPatch,
			"%s names image %s inside a list that %s both set. kustomize merges some lists element by element and replaces others, and which element is left is not worked out here",
			m.where, live.Name, m.contested)
	case m.value == "":
		return Site{}, errf(ReasonValuesTagUnset,
			"%s names image %s without a tag, so the chart's default decides it; write the running tag there to hand it over",
			m.where, live.Name)
	case strings.Contains(m.value, "${"):
		return Site{}, errf(ReasonSubstituted, "%s uses variable substitution: %q", m.where, m.value)
	case m.digest:
		return Site{}, errf(ReasonDigestPinned, "%s pins image %s by digest", m.where, live.Name)
	case m.at.file == "":
		return Site{}, errf(ReasonUnsupportedPatch,
			"the tag of image %s is set at %s, and an inline patch has no line of a file to mark; move the patch to a file of its own",
			live.Name, m.where)
	}
	return Site{File: m.at.file, Doc: m.at.doc, Path: m.at.path, TagOnly: m.tagOnly, Image: live.Name, Tag: m.tag, Over: m.over}, nil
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
	search.walk(doc.Content[0], origin{path: yamledit.Keys("spec", "values")}, "spec.values", 0)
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
// followed: the line an alias points at is found where it is written. o is
// where n is written.
func (v *valuesSearch) walk(n *yaml.Node, o origin, where string, depth int) {
	if n == nil || depth > maxDepth {
		return
	}
	if ct := v.l.contest(n); ct != nil {
		// Both lists are searched; a place in either is not one to write to.
		was := v.contested
		v.contested = ct.names
		v.walk(ct.lower, ct.lowerAt, where, depth+1)
		v.walk(ct.upper, ct.upperAt, where, depth+1)
		v.contested = was
		return
	}
	switch n.Kind {
	case yaml.MappingNode:
		v.split(n, o, where)
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, child := n.Content[i].Value, n.Content[i+1]
			co := v.l.origin(child, o, yamledit.Key(key))
			cw := where + "." + key
			if key == "image" && child.Kind == yaml.ScalarNode {
				v.whole(child, co, cw)
			}
			v.walk(child, co, cw, depth+1)
		}
	case yaml.SequenceNode:
		for i, child := range n.Content {
			v.walk(child, o.child(yamledit.Index(i)), fmt.Sprintf("%s[%d]", where, i), depth+1)
		}
	}
}

// place names a place for a message: its dotted path, and the file when
// that is not the HelmRelease's own.
func (v *valuesSearch) place(where string, at origin) string {
	if name := at.name(); name != "" && name != v.base {
		return where + " in " + name
	}
	return where
}

// split matches `repository` (with `registry`) and `tag` in one mapping.
func (v *valuesSearch) split(n *yaml.Node, o origin, where string) {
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
	m := valuesMatch{
		where:     where,
		tagOnly:   true,
		value:     tag,
		tag:       tag,
		digest:    text(n, "digest") != "" || strings.Contains(tag, "@"),
		contested: v.contested,
	}
	if node := yamledit.MapGet(n, "tag"); node != nil && tag != "" {
		m.at = v.l.origin(node, o, yamledit.Key("tag"))
		m.where = v.place(where+".tag", m.at)
		m.over = v.l.replaced(node)
	}
	v.found = append(v.found, m)
}

// whole matches a single `image: name:tag` string.
func (v *valuesSearch) whole(n *yaml.Node, o origin, where string) {
	ref := imageref.Parse(n.Value)
	if ref.Name != v.live.Name {
		return
	}
	m := valuesMatch{
		at: o, where: v.place(where, o), value: n.Value, tag: ref.Tag, digest: ref.Digest != "",
		over: v.l.replaced(n), contested: v.contested,
	}
	if ref.Tag == "" && ref.Digest == "" {
		m.value = ""
	}
	v.found = append(v.found, m)
}

// origin is where a value of a HelmRelease's values is written: in the
// HelmRelease's own document, or in a patch laid over it (DSC-18).
type origin struct {
	file   string // "" for an inline patch
	inline string // how to name an inline patch
	doc    int
	path   yamledit.Path
}

func (o origin) child(step yamledit.Step) origin {
	o.path = append(append(yamledit.Path{}, o.path...), step)
	return o
}

// name says which file the origin is in, for a message.
func (o origin) name() string {
	if o.file != "" {
		return o.file
	}
	return o.inline
}

// layers is a HelmRelease's values as kustomize leaves them: its own, with
// those of the patches on the way out laid over them (DSC-18). A mapping
// that several documents contribute to is built anew; every other node is
// the one that was parsed.
type layers struct {
	release string // the HelmRelease's name, for messages
	root    *yaml.Node
	at      origin // where root is written
	// origins says where each value of a mapping built anew is written.
	origins map[*yaml.Node]origin
	// over says, for a value that replaced another, where that one is.
	over map[*yaml.Node]string
	// contested holds the lists a patch and what is under it both set, by
	// the node that stands for them.
	contested map[*yaml.Node]*contest
}

// contest is a list that a patch and what is under it both set. kustomize
// merges such lists by an inferred key or replaces them, depending on what
// is in them, so neither side is known to be what is left.
type contest struct {
	lower, upper     *yaml.Node
	lowerAt, upperAt origin
	names            string
}

// origin is where the child of a node is written: recorded, for a mapping
// built anew, and otherwise one step below its parent.
func (l *layers) origin(child *yaml.Node, parent origin, step yamledit.Step) origin {
	if l != nil {
		if o, ok := l.origins[child]; ok {
			return o
		}
	}
	return parent.child(step)
}

func (l *layers) contest(n *yaml.Node) *contest {
	if l == nil {
		return nil
	}
	return l.contested[n]
}

func (l *layers) replaced(n *yaml.Node) string {
	if l == nil {
		return ""
	}
	return l.over[n]
}

func isNull(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// layers reads the HelmRelease's values and lays over them the values of
// every strategic-merge patch on the way out that is addressed to it. A
// patch that changes the values in a way that is not followed is refused,
// with what it is and why (DSC-18).
func (w *walker) layers(c candidate) (*layers, *Error) {
	l := &layers{
		release:   c.name,
		root:      yamledit.MapGet(yamledit.MapGet(c.root, "spec"), "values"),
		at:        origin{file: c.file, doc: c.doc, path: yamledit.Keys("spec", "values")},
		origins:   map[*yaml.Node]origin{},
		over:      map[*yaml.Node]string{},
		contested: map[*yaml.Node]*contest{},
	}
	if isNull(l.root) {
		l.root = nil
	}

	names := map[string]bool{c.name: true}
	// spaces are the namespaces the HelmRelease has had on the way out. A
	// patch that names another one is for another HelmRelease of the same
	// name. To kustomize no namespace and "default" are one.
	spaces := map[string]bool{c.namespace: true}
	elsewhere := func(ns string) bool {
		return ns != "" && !spaces[ns] && !(ns == "default" && spaces[""])
	}
	cur := c.name
	for _, f := range c.chain {
		for _, pt := range f.patches() {
			docs, file, where := w.patchDocs(f, pt)
			for i, doc := range docs {
				root := yamledit.Root(doc)
				if root == nil {
					continue
				}
				if root.Kind == yaml.SequenceNode { // JSON6902 operations
					if !targetMatches(pt.target, KindHelmRelease, names, false) || elsewhere(pt.target.Namespace) {
						continue
					}
					for _, op := range root.Content {
						if p := scalar(op, "path"); p == "/spec" || p == "/spec/values" || strings.HasPrefix(p, "/spec/values/") {
							return nil, errf(ReasonUnsupportedPatch,
								"%s changes the values of HelmRelease %s with a JSON patch, at %s. A JSON patch addresses values by path and list index, and what it leaves in force is not worked out here; set them in the HelmRelease or in a strategic-merge patch file",
								where, c.name, p)
						}
					}
					continue
				}
				if pt.json || root.Kind != yaml.MappingNode {
					continue
				}
				if pt.target != nil {
					if !targetMatches(pt.target, KindHelmRelease, names, true) || elsewhere(pt.target.Namespace) {
						continue
					}
				} else if meta := yamledit.MapGet(root, "metadata"); scalar(root, "kind") != KindHelmRelease ||
					!names[scalar(meta, "name")] || elsewhere(scalar(meta, "namespace")) {
					continue
				}
				values := yamledit.MapGet(yamledit.MapGet(root, "spec"), "values")
				if values == nil {
					continue
				}
				if pt.target != nil && (pt.target.LabelSelector != "" || pt.target.AnnotationSelector != "") {
					return nil, errf(ReasonUnsupportedPatch,
						"%s sets values of the HelmReleases a label or annotation selector picks. Whether it applies to %s is not worked out here, so more than one file could decide a tag; address the patch by kind and name",
						where, c.name)
				}
				at := origin{file: file, doc: i, path: yamledit.Keys("spec", "values")}
				if file == "" {
					at.inline = where
				}
				left, leftAt, err := l.lay(l.root, l.at, values, at)
				if err != nil {
					return nil, err
				}
				l.root, l.at = left, leftAt
			}
		}
		cur = f.k.NamePrefix + cur + f.k.NameSuffix
		names[cur] = true
		if f.k.Namespace != "" {
			spaces[f.k.Namespace] = true
		}
	}
	return l, nil
}

// lay lays the value p of a patch over the value b under it, nil where
// there is none, and returns what is left and where that is written. A
// mapping is merged into a mapping key by key, a null takes the value
// away, and anything else replaces what is under it.
func (l *layers) lay(b *yaml.Node, bAt origin, p *yaml.Node, pAt origin) (*yaml.Node, origin, *Error) {
	switch {
	case isNull(p):
		return nil, origin{}, nil
	case b != nil && b.Kind == yaml.SequenceNode && p.Kind == yaml.SequenceNode:
		stand := &yaml.Node{Kind: yaml.SequenceNode}
		l.contested[stand] = &contest{
			lower: b, upper: p, lowerAt: bAt, upperAt: pAt,
			names: orElse(bAt.name(), "a patch under it") + " and " + pAt.name(),
		}
		return stand, origin{}, nil
	case b == nil || b.Kind != yaml.MappingNode || p.Kind != yaml.MappingNode:
		if b != nil && !isNull(b) {
			l.over[p] = orElse(bAt.name(), "a patch under it")
		}
		return p, pAt, nil
	}

	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for i := 0; i+1 < len(b.Content); i += 2 {
		key, value := b.Content[i], b.Content[i+1]
		out.Content = append(out.Content, key, value)
		if _, ok := l.origins[value]; !ok {
			l.origins[value] = bAt.child(yamledit.Key(key.Value))
		}
	}
	for i := 0; i+1 < len(p.Content); i += 2 {
		key, value := p.Content[i], p.Content[i+1]
		if strings.HasPrefix(key.Value, "$") {
			return nil, origin{}, errf(ReasonUnsupportedPatch,
				"%s uses the directive %s in the values it sets for HelmRelease %s, and directives are not followed here; write the values out",
				pAt.name(), key.Value, l.release)
		}
		at := -1
		for j := 0; j+1 < len(out.Content); j += 2 {
			if out.Content[j].Value == key.Value {
				at = j
			}
		}
		var under *yaml.Node
		var underAt origin
		if at >= 0 {
			under = out.Content[at+1]
			underAt = l.origins[under]
		}
		left, leftAt, err := l.lay(under, underAt, value, pAt.child(yamledit.Key(key.Value)))
		switch {
		case err != nil:
			return nil, origin{}, err
		case left == nil && at >= 0:
			out.Content = append(out.Content[:at], out.Content[at+2:]...)
		case left == nil:
		case at >= 0:
			out.Content[at+1] = left
			l.origins[left] = leftAt
		default:
			out.Content = append(out.Content, key, left)
			l.origins[left] = leftAt
		}
	}
	return out, origin{}, nil
}

func orElse(s, otherwise string) string {
	if s == "" {
		return otherwise
	}
	return s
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
