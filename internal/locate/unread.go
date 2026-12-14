package locate

import (
	"fmt"
	"strings"

	yaml "go.yaml.in/yaml/v3"

	"github.com/kingdonb/flux-retro/internal/imageref"
	"github.com/kingdonb/flux-retro/internal/yamledit"
)

// ValuesUnread reports that a HelmRelease's values name the image a
// container runs in a shape that is not read (WEB-27): no site is found for
// it (LOC-13), and yet the values hold a string that is the image's name,
// with or without a tag, or a `tag` that is the running tag in a mapping
// with no `repository`. A name of one word with no tag is not evidence:
// `nginx` is also the class of an ingress. where is the place, dotted; hint is the way out, as
// the refusal of a change gives it. Both are "" when the values name the
// image in a shape that is read, or say nothing about it. values is the
// document as the cluster holds it, JSON or YAML.
func ValuesUnread(values []byte, running string) (where, hint string) {
	live := imageref.Parse(running)
	if live.Name == "" || len(values) == 0 {
		return "", ""
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(values, &doc); err != nil || len(doc.Content) == 0 {
		return "", ""
	}
	search := &valuesSearch{live: live}
	search.walk(doc.Content[0], origin{path: yamledit.Keys("spec", "values")}, "spec.values", 0)
	if len(search.found) > 0 {
		return "", ""
	}
	if where = unread(doc.Content[0], live, "spec.values", 0); where == "" {
		return "", ""
	}
	return where, valuesHint(live)
}

// valuesHint is how an image is handed over to flux-retro in the values.
func valuesHint(live imageref.Ref) string {
	return fmt.Sprintf("write `repository: %s` and `tag: %s` into the values to hand it over", live.Name, orLatest(live.Tag))
}

// unread returns the first place under n, in the order written, that names
// the image without being a site valuesSearch finds. It is only asked when
// that search found nothing.
func unread(n *yaml.Node, live imageref.Ref, where string, depth int) string {
	if n == nil || depth > maxDepth {
		return ""
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return ""
		}
		// A name of one word and no tag is a word like any other: `nginx`
		// is the class of an ingress, `redis` a kind of cache.
		ref := imageref.Parse(n.Value)
		if ref.Name == live.Name && (ref.Tag != "" || ref.Digest != "" || strings.Contains(ref.Name, "/")) {
			return where
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, child := n.Content[i].Value, n.Content[i+1]
			if key == "tag" && live.Tag != "" && child.Kind == yaml.ScalarNode && child.Value == live.Tag && text(n, "repository") == "" {
				return where + ".tag"
			}
			if at := unread(child, live, where+"."+key, depth+1); at != "" {
				return at
			}
		}
	case yaml.SequenceNode:
		for i, child := range n.Content {
			if at := unread(child, live, fmt.Sprintf("%s[%d]", where, i), depth+1); at != "" {
				return at
			}
		}
	}
	return ""
}
