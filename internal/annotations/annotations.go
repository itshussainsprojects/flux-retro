// Package annotations implements the annotation contract of
// docs/spec/01-annotations.md: what a Deployment's annotations ask for, and
// which annotations flux-retro writes for a requested state.
package annotations

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	// DefaultPrefix is the annotation prefix P unless overridden.
	DefaultPrefix = "image-automation.fluxcd.io"
	// DefaultPolicy is used when no policy annotation applies (ANN-12).
	DefaultPolicy = "semver:*"

	legacyAutomated = "fluxcd.io/automated"
	legacyTagPrefix = "fluxcd.io/tag."
)

// Config selects the annotation vocabulary.
type Config struct {
	// Prefix is P, without a trailing slash.
	Prefix string
	// Legacy enables reading Flux v1 annotations (ANN-14).
	Legacy bool
}

// Key returns the full annotation key for a short name such as "automated".
func (c Config) Key(name string) string { return c.prefix() + "/" + name }

// Owns reports whether key belongs to the P/ vocabulary.
func (c Config) Owns(key string) bool { return strings.HasPrefix(key, c.prefix()+"/") }

func (c Config) prefix() string {
	if c.Prefix == "" {
		return DefaultPrefix
	}
	return c.Prefix
}

// Policy is a parsed policy expression plus tag filter, in the shape Flux's
// ImagePolicy wants. Exactly one of SemVer, Numerical, Alphabetical is set.
type Policy struct {
	SemVer       string // range
	Numerical    string // order
	Alphabetical string // order
	Filter       string // filterTags.pattern
	Extract      string // filterTags.extract
}

// Intent is what a workload's annotations ask for.
type Intent struct {
	Tracked   bool
	Automated bool
	// Locked means nothing may change the workload's images (ANN-16).
	Locked        bool
	LockedUser    string
	LockedMessage string

	containers []string // nil means "all regular containers"
	values     map[string]string
	legacyTags map[string]string
}

// Parse reads a workload's annotations. An error means the annotations are
// invalid and the workload must be left exactly as it is (ANN-2).
func (c Config) Parse(ann map[string]string) (Intent, error) {
	in := Intent{values: map[string]string{}, legacyTags: map[string]string{}}
	for k, v := range ann {
		if c.Owns(k) {
			in.values[strings.TrimPrefix(k, c.prefix()+"/")] = v
		}
		if c.Legacy && strings.HasPrefix(k, legacyTagPrefix) {
			in.legacyTags[strings.TrimPrefix(k, legacyTagPrefix)] = v
		}
	}

	automated, present := in.values["automated"]
	if !present && c.Legacy {
		automated, present = ann[legacyAutomated]
	}
	if present {
		switch automated {
		case "true":
			in.Tracked, in.Automated = true, true
		case "false":
			in.Tracked = true
		default:
			return Intent{}, fmt.Errorf("%s must be \"true\" or \"false\", got %q", c.Key("automated"), automated)
		}
	}

	if locked, ok := in.values["locked"]; ok {
		switch locked {
		case "true":
			in.Locked = true
			in.LockedUser, in.LockedMessage = in.values["locked_user"], in.values["locked_msg"]
		case "false":
		default:
			return Intent{}, fmt.Errorf("%s must be \"true\" or \"false\", got %q", c.Key("locked"), locked)
		}
	}

	if raw, ok := in.values["containers"]; ok {
		for _, name := range strings.Split(raw, ",") {
			if name = strings.TrimSpace(name); name != "" {
				in.containers = append(in.containers, name)
			}
		}
		if len(in.containers) == 0 {
			return Intent{}, fmt.Errorf("%s is empty", c.Key("containers"))
		}
	}

	// Validate every expression that is spelled out, so a typo in a
	// per-container key is reported even before that container is resolved.
	names := map[string]bool{"": true}
	for k := range in.values {
		for _, p := range []string{"policy.", "filter.", "extract."} {
			if strings.HasPrefix(k, p) {
				names[strings.TrimPrefix(k, p)] = true
			}
		}
	}
	for name := range in.legacyTags {
		names[name] = true
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	for _, name := range sorted {
		if _, err := in.PolicyFor(name); err != nil {
			return Intent{}, err
		}
	}
	return in, nil
}

// Select returns the containers the intent applies to, given the pod's
// regular and init container names (ANN-4, ANN-5, ANN-6).
func (in Intent) Select(regular, init []string) ([]string, error) {
	if in.containers == nil {
		return append([]string(nil), regular...), nil
	}
	known := map[string]bool{}
	for _, n := range regular {
		known[n] = true
	}
	for _, n := range init {
		known[n] = true
	}
	for _, n := range in.containers {
		if !known[n] {
			return nil, fmt.Errorf("container %q is not in the pod spec", n)
		}
	}
	return append([]string(nil), in.containers...), nil
}

// PolicyExpr returns the policy expression that applies to a container, and
// whether it was defaulted. Pass "" for the workload-wide expression.
func (in Intent) PolicyExpr(container string) (expr string, defaulted bool) {
	if container != "" {
		if v, ok := in.values["policy."+container]; ok {
			return v, false
		}
	}
	if v, ok := in.values["policy"]; ok {
		return v, false
	}
	if container != "" {
		if v, ok := in.legacyTags[container]; ok {
			return v, false
		}
	}
	return DefaultPolicy, true
}

// PolicyFor resolves the policy for a container (ANN-11).
func (in Intent) PolicyFor(container string) (Policy, error) {
	expr, _ := in.PolicyExpr(container)
	p, err := ParsePolicy(expr, in.lookup("filter", container), in.lookup("extract", container))
	if err != nil && container != "" {
		return Policy{}, fmt.Errorf("container %q: %w", container, err)
	}
	return p, err
}

func (in Intent) lookup(name, container string) string {
	if container != "" {
		if v, ok := in.values[name+"."+container]; ok {
			return v
		}
	}
	return in.values[name]
}

// ParsePolicy parses a policy expression with an optional tag filter.
func ParsePolicy(expr, filter, extract string) (Policy, error) {
	kind, arg, _ := strings.Cut(strings.TrimSpace(expr), ":")
	arg = strings.TrimSpace(arg)
	var p Policy
	filterFromPolicy := false

	order := func() (string, error) {
		switch arg {
		case "":
			return "asc", nil
		case "asc", "desc":
			return arg, nil
		}
		return "", fmt.Errorf("policy %q: order must be asc or desc", expr)
	}

	switch kind {
	case "semver":
		if arg == "" {
			return Policy{}, fmt.Errorf("policy %q: semver needs a range, for example semver:^1.0.0", expr)
		}
		p.SemVer = arg
	case "numerical":
		o, err := order()
		if err != nil {
			return Policy{}, err
		}
		p.Numerical = o
	case "alphabetical":
		o, err := order()
		if err != nil {
			return Policy{}, err
		}
		p.Alphabetical = o
	case "glob":
		if arg == "" {
			return Policy{}, fmt.Errorf("policy %q: glob needs a pattern", expr)
		}
		p.Alphabetical, p.Filter, filterFromPolicy = "asc", globToRegexp(arg), true
	case "regexp", "regex":
		if arg == "" {
			return Policy{}, fmt.Errorf("policy %q: regexp needs a pattern", expr)
		}
		p.Alphabetical, p.Filter, filterFromPolicy = "asc", arg, true
	default:
		return Policy{}, fmt.Errorf("policy %q: unknown kind %q (want semver, numerical, alphabetical, glob or regexp)", expr, kind)
	}

	if filter != "" {
		if filterFromPolicy {
			return Policy{}, fmt.Errorf("policy %q already defines the tag filter; remove the filter annotation", expr)
		}
		p.Filter = filter
	}
	if extract != "" {
		if p.Filter == "" {
			return Policy{}, fmt.Errorf("extract %q needs a filter", extract)
		}
		p.Extract = extract
	}
	if p.Filter != "" {
		if _, err := regexp.Compile(p.Filter); err != nil {
			return Policy{}, fmt.Errorf("tag filter %q is not a valid regular expression: %v", p.Filter, err)
		}
	}
	return p, nil
}

// globToRegexp anchors a glob where * matches any run of characters (ANN-9).
func globToRegexp(glob string) string {
	parts := strings.Split(glob, "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	return "^" + strings.Join(parts, ".*") + "$"
}

// Change describes edits to a manifest's annotations.
type Change struct {
	Set    map[string]string
	Remove []string
}

// Render returns the annotation edits for a requested state (ANN-15).
// policy nil leaves any existing policy annotation alone; a non-nil default
// policy removes the annotation rather than spelling out the default.
func (c Config) Render(automated bool, policy *string) Change {
	ch := Change{Set: map[string]string{c.Key("automated"): fmt.Sprint(automated)}}
	if policy != nil {
		if p := strings.TrimSpace(*policy); p == "" || p == DefaultPolicy {
			ch.Remove = append(ch.Remove, c.Key("policy"))
		} else {
			ch.Set[c.Key("policy")] = p
		}
	}
	return ch
}

// RenderLock returns the annotation edits that lock or unlock a workload
// (ANN-17).
func (c Config) RenderLock(locked bool, user, message string) Change {
	if !locked {
		return Change{Remove: []string{c.Key("locked"), c.Key("locked_msg"), c.Key("locked_user")}}
	}
	ch := Change{Set: map[string]string{c.Key("locked"): "true"}}
	if user = strings.TrimSpace(user); user != "" {
		ch.Set[c.Key("locked_user")] = user
	} else {
		ch.Remove = append(ch.Remove, c.Key("locked_user"))
	}
	if message = strings.TrimSpace(message); message != "" {
		ch.Set[c.Key("locked_msg")] = message
	} else {
		ch.Remove = append(ch.Remove, c.Key("locked_msg"))
	}
	return ch
}

// RenderUntrack returns the edit that removes every P/ annotation present.
func (c Config) RenderUntrack(existing map[string]string) Change {
	var ch Change
	for k := range existing {
		if c.Owns(k) {
			ch.Remove = append(ch.Remove, k)
		}
	}
	sort.Strings(ch.Remove)
	return ch
}
