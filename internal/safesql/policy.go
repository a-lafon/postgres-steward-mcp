package safesql

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
)

// pattern is a parsed function-name pattern: name or schema.name, both parts
// lowercase path.Match patterns. An empty schema matches any schema.
type pattern struct{ raw, schema, name string }

// Policy decides which function calls are allowed. Build it with NewPolicy.
type Policy struct{ allow, deny, builtin []pattern }

// NewPolicy builds a Policy from the user's allow and deny patterns
// (--allow-function, --deny-function). A pattern is name or schema.name with
// path.Match wildcards. The first matching rule decides: user deny, user
// allow, built-in denylist, otherwise allowed.
func NewPolicy(allow, deny []string) (*Policy, error) {
	a, errAllow := parsePatterns("allow-function", allow)
	d, errDeny := parsePatterns("deny-function", deny)
	b, errBuiltin := parsePatterns("built-in denylist", builtinDeny)
	if err := cmp.Or(errAllow, errDeny, errBuiltin); err != nil {
		return nil, err
	}
	return &Policy{allow: a, deny: d, builtin: b}, nil
}

// Warnings returns one line per allow pattern that overlaps the built-in
// denylist.
func (p *Policy) Warnings() []string {
	var out []string
	for _, a := range p.allow {
		// A pattern can be probed with the other's text, in both directions.
		if !slices.ContainsFunc(p.builtin, func(b pattern) bool { return match(a.name, b.name) || match(b.name, a.name) }) {
			continue
		}
		w := fmt.Sprintf("WARNING: restricted mode: --allow-function=%s re-enables functions denied by default", a.raw)
		if match(a.name, "set_config") {
			w += " (callers can then change statement_timeout)"
		}
		out = append(out, w)
	}
	return out
}

// parsePatterns reads the patterns of the list that the option names.
func parsePatterns(option string, raw []string) ([]pattern, error) {
	var out []pattern
	for _, r := range raw {
		parts := strings.Split(strings.ToLower(r), ".")
		if len(parts) > 2 {
			return nil, fmt.Errorf("%s: invalid pattern %q: at most one '.' (schema.name)", option, r)
		}
		for _, part := range parts {
			if part == "" {
				return nil, fmt.Errorf("%s: invalid pattern %q: empty name part", option, r)
			}
			if _, err := path.Match(sanitize(part), ""); err != nil {
				return nil, fmt.Errorf("%s: invalid pattern %q: %w", option, r, err)
			}
		}
		pt := pattern{raw: r, name: parts[len(parts)-1]}
		if len(parts) == 2 {
			pt.schema = parts[0]
		}
		out = append(out, pt)
	}
	return out, nil
}

// sanitize makes '/' an ordinary character for path.Match, so that a quoted
// name containing '/' cannot slip past a '*'.
func sanitize(s string) string { return strings.ReplaceAll(s, "/", "\x00") }

func match(pat, s string) bool {
	ok, _ := path.Match(sanitize(pat), sanitize(s))
	return ok
}

// matches reports whether the pattern covers the call. A qualified pattern
// meets an unqualified call as a deny rule only: the call may resolve to that
// schema through search_path, so denial fails closed and allowance never
// applies.
func (pt pattern) matches(schema, name string, deny bool) bool {
	if !match(pt.name, name) {
		return false
	}
	if pt.schema == "" {
		return true
	}
	if schema == "" {
		return deny
	}
	return match(pt.schema, schema)
}

// verdict is what the name rules say about a call.
type verdict int

const (
	// undecided means no rule named the call: the volatility gate decides.
	undecided verdict = iota
	denied
	allowed
)

// decide applies the name rules in order: user deny, user allow, built-in
// denylist. A call no rule names is undecided.
func (p *Policy) decide(c FuncRef) verdict {
	schema, name := strings.ToLower(c.Schema), strings.ToLower(c.Name)
	covers := func(patterns []pattern, deny bool) bool {
		return slices.ContainsFunc(patterns, func(pt pattern) bool { return pt.matches(schema, name, deny) })
	}
	switch {
	case covers(p.deny, true):
		return denied
	case covers(p.allow, false):
		return allowed
	case covers(p.builtin, true):
		return denied
	}
	return undecided
}
