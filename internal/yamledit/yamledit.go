// Package yamledit makes surgical, line-level edits to YAML files
// (docs/spec/03-git-writeback.md, YML-*).
//
// It parses a file only to find *where* something is; the change itself is a
// text edit of the affected line, so everything else in the file is preserved
// byte for byte. Every edit is then re-parsed and checked against the tree it
// was supposed to produce (YML-12).
package yamledit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	yaml "go.yaml.in/yaml/v3"
)

// Reasons carried by *Error.
const (
	ReasonUnsupported   = "UnsupportedYAML"
	ReasonForeignMarker = "ForeignMarker"
	ReasonNotFound      = "PathNotFound"
	ReasonInternal      = "InternalError"
)

// Error is a refusal to edit, with a machine-readable reason.
type Error struct {
	Reason  string
	Message string
}

func (e *Error) Error() string { return e.Reason + ": " + e.Message }

func errf(reason, format string, args ...any) *Error {
	return &Error{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// IsReason reports whether err is an *Error with the given reason.
func IsReason(err error, reason string) bool {
	var e *Error
	return errors.As(err, &e) && e.Reason == reason
}

// Step is one element of a Path.
type Step struct {
	kind       int
	key        string
	index      int
	matchKey   string
	matchValue string
}

const (
	stepKey = iota
	stepIndex
	stepMatch
)

// Key selects the value of a mapping key.
func Key(k string) Step { return Step{kind: stepKey, key: k} }

// Index selects a sequence element by position.
func Index(i int) Step { return Step{kind: stepIndex, index: i} }

// Match selects the sequence element that is a mapping with key == value,
// for example Match("name", "app") in a containers list.
func Match(key, value string) Step {
	return Step{kind: stepMatch, matchKey: key, matchValue: value}
}

// Path addresses a node inside one YAML document.
type Path []Step

func (p Path) String() string {
	var b strings.Builder
	for _, s := range p {
		switch s.kind {
		case stepKey:
			b.WriteString("." + s.key)
		case stepIndex:
			fmt.Fprintf(&b, "[%d]", s.index)
		case stepMatch:
			fmt.Fprintf(&b, "[%s=%s]", s.matchKey, s.matchValue)
		}
	}
	return b.String()
}

// Keys is shorthand for a path of mapping keys.
func Keys(keys ...string) Path {
	p := make(Path, len(keys))
	for i, k := range keys {
		p[i] = Key(k)
	}
	return p
}

// Parse decodes every document in data. Document indices used throughout this
// package are indices into the returned slice.
func Parse(data []byte) ([]*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var docs []*yaml.Node
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, err
		}
		docs = append(docs, &n)
	}
}

// Root returns the top-level node of a document, or nil for an empty one.
func Root(doc *yaml.Node) *yaml.Node {
	if doc == nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	return doc.Content[0]
}

// MapGet returns the value for key in a mapping node, or nil.
func MapGet(m *yaml.Node, key string) *yaml.Node {
	_, v := mapPair(m, key)
	return v
}

func mapPair(m *yaml.Node, key string) (k, v *yaml.Node) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Kind == yaml.ScalarNode && m.Content[i].Value == key {
			return m.Content[i], m.Content[i+1]
		}
	}
	return nil, nil
}

// MarkerComment renders the setter marker for a policy reference (FLX-12).
func MarkerComment(ref string) string {
	return `{"$imagepolicy": ` + jsonQuote(ref) + `}`
}

// ParseMarker extracts the policy reference from a comment's text.
func ParseMarker(comment string) (ref string, ok bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(strings.TrimSpace(comment)), &m) != nil {
		return "", false
	}
	raw, found := m["$imagepolicy"]
	if !found || json.Unmarshal(raw, &ref) != nil {
		return "", false
	}
	return ref, true
}

// Scalar describes a scalar value and the comment on its line.
type Scalar struct {
	Value   string
	Comment string // text after '#', trimmed; "" if none
	Marker  string // policy reference if Comment is a setter marker
}

// ReadScalar returns the scalar at path and its line comment.
func ReadScalar(data []byte, doc int, path Path) (Scalar, error) {
	f, err := load(data)
	if err != nil {
		return Scalar{}, err
	}
	n, err := f.resolve(doc, path)
	if err != nil {
		return Scalar{}, err
	}
	sp, err := f.span(n.key, n.value)
	if err != nil {
		return Scalar{}, err
	}
	s := Scalar{Value: n.value.Value, Comment: sp.comment}
	s.Marker, _ = ParseMarker(sp.comment)
	return s, nil
}

// SetMarker puts the setter marker for ref on the scalar's line (YML-1..4).
func SetMarker(data []byte, doc int, path Path, ref string) ([]byte, error) {
	f, err := load(data)
	if err != nil {
		return nil, err
	}
	n, err := f.resolve(doc, path)
	if err != nil {
		return nil, err
	}
	sp, err := f.span(n.key, n.value)
	if err != nil {
		return nil, err
	}
	if existing, ok := ParseMarker(sp.comment); ok {
		if existing == ref {
			return data, nil
		}
		return nil, errf(ReasonForeignMarker, "%s already has a marker for policy %q", path, existing)
	}

	body, eol := splitEOL(f.lines[sp.line])
	replacement := []string{body[:sp.end] + " # " + MarkerComment(ref) + eol}
	if sp.comment != "" {
		indent := body[:len(body)-len(strings.TrimLeft(body, " \t"))]
		replacement = []string{indent + "# " + sp.comment + f.eol, replacement[0]}
	}
	out := f.replaceLines(sp.line, 1, replacement...)

	return f.verify(out, func(got *file) error {
		gn, err := got.resolve(doc, path)
		if err != nil {
			return err
		}
		gsp, err := got.span(gn.key, gn.value)
		if err != nil {
			return err
		}
		if m, _ := ParseMarker(gsp.comment); m != ref {
			return fmt.Errorf("marker not readable after edit")
		}
		return nil
	})
}

// RemoveMarker deletes the setter marker for ref from the scalar's line. It is
// a no-op when there is no marker or the marker is for another policy (YML-5).
func RemoveMarker(data []byte, doc int, path Path, ref string) ([]byte, error) {
	f, err := load(data)
	if err != nil {
		return nil, err
	}
	n, err := f.resolve(doc, path)
	if err != nil {
		return nil, err
	}
	sp, err := f.span(n.key, n.value)
	if err != nil {
		return nil, err
	}
	if existing, ok := ParseMarker(sp.comment); !ok || existing != ref {
		return data, nil
	}
	body, eol := splitEOL(f.lines[sp.line])
	out := f.replaceLines(sp.line, 1, body[:sp.end]+eol)
	return f.verify(out, nil)
}

// SetScalar replaces the scalar's text with value, keeping its quoting style
// and any line comment (YML-6).
func SetScalar(data []byte, doc int, path Path, value string) ([]byte, error) {
	f, err := load(data)
	if err != nil {
		return nil, err
	}
	n, err := f.resolve(doc, path)
	if err != nil {
		return nil, err
	}
	sp, err := f.span(n.key, n.value)
	if err != nil {
		return nil, err
	}
	if n.value.Value == value && n.value.ShortTag() == "!!str" {
		return data, nil
	}
	body, eol := splitEOL(f.lines[sp.line])
	out := f.replaceLines(sp.line, 1, body[:sp.start]+renderScalar(n.value.Style, value)+body[sp.end:]+eol)

	n.value.Value, n.value.Tag, n.value.Style = value, "!!str", 0
	return f.verify(out, nil)
}

// SetMapEntry sets key to the string value in the mapping at mapPath,
// creating the entry — and, one level deep, the mapping — if needed (YML-7).
func SetMapEntry(data []byte, doc int, mapPath Path, key, value string) ([]byte, error) {
	out, err := setMapEntry(data, doc, mapPath, key, value, true)
	if IsReason(err, ReasonInternal) {
		// Finding the end of a block is text analysis and can be defeated by
		// unusual layouts; the top of a block is always unambiguous.
		return setMapEntry(data, doc, mapPath, key, value, false)
	}
	return out, err
}

func setMapEntry(data []byte, doc int, mapPath Path, key, value string, atEnd bool) ([]byte, error) {
	f, err := load(data)
	if err != nil {
		return nil, err
	}
	entry := func(indent int) string {
		return strings.Repeat(" ", indent) + renderKey(key) + ": " + jsonQuote(value) + f.eol
	}
	newPair := func() []*yaml.Node {
		return []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: value},
		}
	}

	n, err := f.resolve(doc, mapPath)
	switch {
	case err == nil && n.value.Kind == yaml.MappingNode && len(n.value.Content) > 0:
		m := n.value
		if kn, vn := mapPair(m, key); kn != nil {
			// Replace an existing value.
			if vn.Kind == yaml.ScalarNode && vn.Value == value && vn.ShortTag() == "!!str" {
				return data, nil
			}
			sp, err := f.span(kn, vn)
			if err != nil {
				return nil, err
			}
			body, eol := splitEOL(f.lines[sp.line])
			out := f.replaceLines(sp.line, 1, body[:sp.start]+jsonQuote(value)+body[sp.end:]+eol)
			vn.Value, vn.Tag, vn.Style = value, "!!str", 0
			return f.verify(out, nil)
		}
		// Insert as the last entry.
		indent, err := f.ownLineIndent(m.Content[0])
		if err != nil {
			return nil, err
		}
		out := f.insertInto(m, atEnd, entry(indent))
		if atEnd {
			m.Content = append(m.Content, newPair()...)
		} else {
			m.Content = append(newPair(), m.Content...)
		}
		return f.verify(out, nil)

	case err == nil && isEmptyValue(n.value):
		// `annotations:`, `annotations: {}` or `annotations: null`.
		if n.key == nil {
			return nil, errf(ReasonUnsupported, "%s is empty and has no key to attach entries to", mapPath)
		}
		line := n.key.Line - 1
		body, eol := splitEOL(f.lines[line])
		keyEnd, tail, err := emptyValueTail(body, n.key)
		if err != nil {
			return nil, err
		}
		head := body[:keyEnd] + ":"
		if tail != "" {
			head += " " + tail
		}
		if eol == "" {
			eol = f.eol
		}
		indent := n.key.Column - 1 + f.indentStep(n.parentKey, n.key)
		child := entry(indent)
		out := f.replaceLines(line, 1, head+eol, child)
		if line == len(f.lines)-1 && !f.finalNewline {
			out = bytes.TrimSuffix(out, []byte(f.eol))
		}
		*n.value = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: newPair()}
		return f.verify(out, nil)

	case IsReason(err, ReasonNotFound) && len(mapPath) > 0 && mapPath[len(mapPath)-1].kind == stepKey:
		// The mapping itself is absent: create it under its parent.
		parent, perr := f.resolve(doc, mapPath[:len(mapPath)-1])
		if perr != nil {
			return nil, perr
		}
		pm := parent.value
		if pm.Kind != yaml.MappingNode || len(pm.Content) == 0 {
			return nil, errf(ReasonUnsupported, "cannot create %s: its parent is not a block mapping", mapPath)
		}
		indent, err := f.ownLineIndent(pm.Content[0])
		if err != nil {
			return nil, err
		}
		mapKey := mapPath[len(mapPath)-1].key
		step := f.indentStep(parent.key, pm.Content[0])
		out := f.insertInto(pm, atEnd,
			strings.Repeat(" ", indent)+renderKey(mapKey)+":"+f.eol,
			entry(indent+step))
		created := []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: mapKey},
			{Kind: yaml.MappingNode, Tag: "!!map", Content: newPair()},
		}
		if atEnd {
			pm.Content = append(pm.Content, created...)
		} else {
			pm.Content = append(created, pm.Content...)
		}
		return f.verify(out, nil)

	case err != nil:
		return nil, err
	default:
		return nil, errf(ReasonUnsupported, "%s is not a mapping", mapPath)
	}
}

// RemoveMapEntry deletes key from the mapping at mapPath. Removing the last
// entry removes the mapping's own key as well (YML-8).
func RemoveMapEntry(data []byte, doc int, mapPath Path, key string) ([]byte, error) {
	f, err := load(data)
	if err != nil {
		return nil, err
	}
	n, err := f.resolve(doc, mapPath)
	if IsReason(err, ReasonNotFound) {
		return data, nil
	}
	if err != nil {
		return nil, err
	}
	m := n.value
	kn, vn := mapPair(m, key)
	if kn == nil {
		return data, nil
	}
	sp, err := f.span(kn, vn)
	if err != nil {
		return nil, err
	}
	if _, err := f.ownLineIndent(kn); err != nil {
		return nil, err
	}

	if len(m.Content) > 2 {
		out := f.deleteLines(sp.line)
		removePair(m, key)
		return f.verify(out, nil)
	}

	// Last entry: drop the mapping's key too.
	if n.key == nil || len(mapPath) == 0 || mapPath[len(mapPath)-1].kind != stepKey {
		return nil, errf(ReasonUnsupported, "cannot remove the only entry of %s", mapPath)
	}
	if n.key.Line == kn.Line {
		return nil, errf(ReasonUnsupported, "%s shares a line with its only entry", mapPath)
	}
	if _, err := f.ownLineIndent(n.key); err != nil {
		return nil, err
	}
	parent, err := f.resolve(doc, mapPath[:len(mapPath)-1])
	if err != nil {
		return nil, err
	}
	out := f.deleteLines(n.key.Line-1, sp.line)
	removePair(parent.value, mapPath[len(mapPath)-1].key)
	return f.verify(out, nil)
}

// --- internals ---------------------------------------------------------

type file struct {
	data         []byte
	lines        []string // each with its terminator
	docs         []*yaml.Node
	eol          string
	finalNewline bool
}

func load(data []byte) (*file, error) {
	docs, err := Parse(data)
	if err != nil {
		return nil, errf(ReasonUnsupported, "not valid YAML: %v", err)
	}
	f := &file{data: data, docs: docs, eol: "\n"}
	f.lines = strings.SplitAfter(string(data), "\n")
	if last := len(f.lines) - 1; f.lines[last] == "" {
		f.lines = f.lines[:last]
		f.finalNewline = true
	}
	if len(f.lines) > 0 && strings.HasSuffix(f.lines[0], "\r\n") {
		f.eol = "\r\n"
	}
	return f, nil
}

type resolved struct {
	key       *yaml.Node // key node when the last step was a Key
	value     *yaml.Node
	parentKey *yaml.Node // key of the mapping that holds key, if any
}

func (f *file) resolve(doc int, path Path) (resolved, error) {
	if doc < 0 || doc >= len(f.docs) {
		return resolved{}, errf(ReasonNotFound, "document %d does not exist", doc)
	}
	cur := Root(f.docs[doc])
	if cur == nil {
		return resolved{}, errf(ReasonNotFound, "document %d is empty", doc)
	}
	var r resolved
	r.value = cur
	for i, s := range path {
		if cur.Kind == yaml.AliasNode {
			return resolved{}, errf(ReasonUnsupported, "%s passes through an alias", path[:i])
		}
		if cur.Style&yaml.FlowStyle != 0 && len(cur.Content) > 0 {
			return resolved{}, errf(ReasonUnsupported, "%s is a flow-style collection", path[:i])
		}
		var next, key *yaml.Node
		switch s.kind {
		case stepKey:
			if cur.Kind == yaml.MappingNode {
				key, next = mapPair(cur, s.key)
			}
		case stepIndex:
			if cur.Kind == yaml.SequenceNode && s.index >= 0 && s.index < len(cur.Content) {
				next = cur.Content[s.index]
			}
		case stepMatch:
			if cur.Kind == yaml.SequenceNode {
				for _, el := range cur.Content {
					if v := MapGet(el, s.matchKey); v != nil && v.Kind == yaml.ScalarNode && v.Value == s.matchValue {
						next = el
						break
					}
				}
			}
		}
		if next == nil {
			return resolved{}, errf(ReasonNotFound, "%s not found", path[:i+1])
		}
		r.parentKey, r.key, r.value = r.key, key, next
		cur = next
	}
	if r.value.Kind == yaml.AliasNode {
		return resolved{}, errf(ReasonUnsupported, "%s is an alias", path)
	}
	if r.value.Style&yaml.FlowStyle != 0 && len(r.value.Content) > 0 {
		return resolved{}, errf(ReasonUnsupported, "%s is a flow-style collection", path)
	}
	return r, nil
}

type span struct {
	line       int // index into file.lines
	start, end int // byte offsets of the scalar's text, quotes included
	comment    string
}

// span finds the text of a single-line scalar and the comment after it.
func (f *file) span(key, val *yaml.Node) (span, error) {
	unsupported := func(why string) (span, error) {
		return span{}, errf(ReasonUnsupported, "line %d: %s", val.Line, why)
	}
	switch {
	case val.Kind != yaml.ScalarNode:
		return unsupported("value is not a scalar")
	case val.Anchor != "" || val.Style&yaml.TaggedStyle != 0:
		return unsupported("value has an anchor or explicit tag")
	case val.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		return unsupported("value is a block scalar")
	case key != nil && key.Line != val.Line:
		return unsupported("value is not on the same line as its key")
	case val.Line < 1 || val.Line > len(f.lines):
		return unsupported("value position is out of range")
	}
	sp := span{line: val.Line - 1}
	body, _ := splitEOL(f.lines[sp.line])
	off, ok := byteOffset(body, val.Column-1)
	if !ok {
		return unsupported("value position is out of range")
	}
	sp.start = off

	switch {
	case val.Style&yaml.DoubleQuotedStyle != 0:
		end := -1
		for i := off + 1; i < len(body); i++ {
			if body[i] == '\\' {
				i++
			} else if body[i] == '"' {
				end = i + 1
				break
			}
		}
		if end < 0 || off >= len(body) || body[off] != '"' {
			return unsupported("quoted value spans several lines")
		}
		sp.end = end
	case val.Style&yaml.SingleQuotedStyle != 0:
		end := -1
		for i := off + 1; i < len(body); i++ {
			if body[i] == '\'' {
				if i+1 < len(body) && body[i+1] == '\'' {
					i++
					continue
				}
				end = i + 1
				break
			}
		}
		if end < 0 || off >= len(body) || body[off] != '\'' {
			return unsupported("quoted value spans several lines")
		}
		sp.end = end
	default:
		if val.Value == "" || !strings.HasPrefix(body[off:], val.Value) {
			return unsupported("value is empty or spans several lines")
		}
		sp.end = off + len(val.Value)
	}

	rest := body[sp.end:]
	trimmed := strings.TrimLeft(rest, " \t")
	switch {
	case trimmed == "":
	case trimmed[0] == '#' && len(trimmed) < len(rest):
		sp.comment = strings.TrimSpace(trimmed[1:])
	default:
		return unsupported("unexpected text after the value")
	}
	return sp, nil
}

// ownLineIndent returns the indentation of a node that starts its own line,
// refusing nodes that share a line with something before them (`- name: x`).
func (f *file) ownLineIndent(n *yaml.Node) (int, error) {
	if n.Line < 1 || n.Line > len(f.lines) {
		return 0, errf(ReasonUnsupported, "node position is out of range")
	}
	body, _ := splitEOL(f.lines[n.Line-1])
	off, ok := byteOffset(body, n.Column-1)
	if !ok || strings.TrimLeft(body[:off], " ") != "" {
		return 0, errf(ReasonUnsupported, "line %d: entry does not start its own line", n.Line)
	}
	return off, nil
}

// insertInto adds whole lines to a block mapping: after its last entry, or
// before its first.
func (f *file) insertInto(m *yaml.Node, atEnd bool, lines ...string) []byte {
	at := m.Content[0].Line - 1
	if atEnd {
		at = f.blockEnd(m)
	}
	if at == len(f.lines) && !f.finalNewline && at > 0 {
		// Appending to a file with no final newline: keep it that way.
		head := append([]string{}, f.lines[:at-1]...)
		head = append(head, f.lines[at-1]+f.eol)
		last := len(lines) - 1
		lines[last], _ = splitEOL(lines[last])
		return []byte(strings.Join(append(head, lines...), ""))
	}
	return f.replaceLines(at, 0, lines...)
}

// blockEnd returns the index of the line just after a block mapping's last
// line of content. The block runs until the first line that is indented less
// than its entries; blank lines and comments never end a block, and trailing
// ones at or left of the entries' indentation are left to whatever follows.
func (f *file) blockEnd(m *yaml.Node) int {
	indent := m.Content[0].Column - 1
	lastKey := m.Content[len(m.Content)-2]
	measure := func(i int) (trimmed string, ind int) {
		body, _ := splitEOL(f.lines[i])
		trimmed = strings.TrimLeft(body, " ")
		return trimmed, len(body) - len(trimmed)
	}
	end := lastKey.Line // index of the line after the last key's line
	for ; end < len(f.lines); end++ {
		trimmed, ind := measure(end)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if ind < indent || (ind == 0 && (strings.HasPrefix(trimmed, "---") || strings.HasPrefix(trimmed, "..."))) {
			break
		}
	}
	for end > lastKey.Line {
		trimmed, ind := measure(end - 1)
		if trimmed == "" || (strings.HasPrefix(trimmed, "#") && ind <= indent) {
			end--
			continue
		}
		break
	}
	return end
}

// indentStep is the indentation between a mapping key and its children.
func (f *file) indentStep(outer, inner *yaml.Node) int {
	if outer != nil && inner != nil && inner.Line != outer.Line && inner.Column > outer.Column {
		return inner.Column - outer.Column
	}
	return 2
}

func (f *file) replaceLines(at, remove int, with ...string) []byte {
	var b strings.Builder
	for _, l := range f.lines[:at] {
		b.WriteString(l)
	}
	for _, l := range with {
		b.WriteString(l)
	}
	for _, l := range f.lines[at+remove:] {
		b.WriteString(l)
	}
	return []byte(b.String())
}

func (f *file) deleteLines(idx ...int) []byte {
	drop := map[int]bool{}
	for _, i := range idx {
		drop[i] = true
	}
	var kept []string
	for i, l := range f.lines {
		if !drop[i] {
			kept = append(kept, l)
		}
	}
	// Keep the "no final newline" property if the last line went away.
	if !f.finalNewline && drop[len(f.lines)-1] && len(kept) > 0 {
		kept[len(kept)-1], _ = splitEOL(kept[len(kept)-1])
	}
	return []byte(strings.Join(kept, ""))
}

// verify re-parses out and requires it to equal f's (possibly mutated) trees.
func (f *file) verify(out []byte, extra func(*file) error) ([]byte, error) {
	got, err := load(out)
	if err != nil {
		return nil, errf(ReasonInternal, "edit produced invalid YAML: %v", err)
	}
	if len(got.docs) != len(f.docs) {
		return nil, errf(ReasonInternal, "edit changed the number of documents")
	}
	for i := range f.docs {
		if !treeEqual(f.docs[i], got.docs[i]) {
			return nil, errf(ReasonInternal, "edit changed document %d in an unintended way", i)
		}
	}
	if extra != nil {
		if err := extra(got); err != nil {
			return nil, errf(ReasonInternal, "%v", err)
		}
	}
	return out, nil
}

func treeEqual(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || len(a.Content) != len(b.Content) || a.Anchor != b.Anchor {
		return false
	}
	if a.Kind == yaml.ScalarNode || a.Kind == yaml.AliasNode {
		if a.Value != b.Value || a.ShortTag() != b.ShortTag() {
			return false
		}
	}
	for i := range a.Content {
		if !treeEqual(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}

func removePair(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}

func isEmptyValue(n *yaml.Node) bool {
	switch n.Kind {
	case yaml.MappingNode:
		return len(n.Content) == 0
	case yaml.ScalarNode:
		return n.ShortTag() == "!!null"
	}
	return false
}

// emptyValueTail checks that a key's line is `key:` followed by an empty
// value, and returns where the key ends and any trailing comment.
func emptyValueTail(body string, key *yaml.Node) (keyEnd int, comment string, err error) {
	bad := errf(ReasonUnsupported, "line %d: cannot add entries to this value", key.Line)
	off, ok := byteOffset(body, key.Column-1)
	if !ok || key.Style != 0 || !strings.HasPrefix(body[off:], key.Value+":") {
		return 0, "", bad
	}
	keyEnd = off + len(key.Value)
	rest := strings.TrimLeft(body[keyEnd+1:], " \t")
	for _, tok := range []string{"{}", "null", "~", ""} {
		if !strings.HasPrefix(rest, tok) {
			continue
		}
		tail := strings.TrimLeft(rest[len(tok):], " \t")
		if tail == "" || tail[0] == '#' {
			return keyEnd, tail, nil
		}
	}
	return 0, "", bad
}

func splitEOL(line string) (body, eol string) {
	switch {
	case strings.HasSuffix(line, "\r\n"):
		return line[:len(line)-2], "\r\n"
	case strings.HasSuffix(line, "\n"):
		return line[:len(line)-1], "\n"
	}
	return line, ""
}

// byteOffset converts a zero-based character column to a byte offset.
func byteOffset(s string, col int) (int, bool) {
	off := 0
	for i := 0; i < col; i++ {
		if off >= len(s) {
			return 0, false
		}
		_, size := utf8.DecodeRuneInString(s[off:])
		off += size
	}
	return off, true
}

func jsonQuote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

func renderScalar(style yaml.Style, value string) string {
	switch {
	case style&yaml.DoubleQuotedStyle != 0:
		return jsonQuote(value)
	case style&yaml.SingleQuotedStyle != 0:
		if strings.ContainsAny(value, "\n\r\t") {
			return jsonQuote(value)
		}
		return "'" + strings.ReplaceAll(value, "'", "''") + "'"
	case plainSafe(value):
		return value
	}
	return jsonQuote(value)
}

func renderKey(key string) string {
	if plainSafe(key) {
		return key
	}
	return jsonQuote(key)
}

// plainSafe reports whether value can be written as a plain scalar and still
// be read back as the same string.
func plainSafe(value string) bool {
	if value == "" || strings.HasSuffix(value, ":") {
		return false
	}
	for i, r := range value {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		switch {
		case alnum || r == '_' || r == '.' || r == '/':
		case i > 0 && strings.ContainsRune("-:@+", r):
		default:
			return false
		}
	}
	var n yaml.Node
	if yaml.Unmarshal([]byte(value), &n) != nil {
		return false
	}
	root := Root(&n)
	return root != nil && root.Kind == yaml.ScalarNode && root.ShortTag() == "!!str" && root.Value == value
}
