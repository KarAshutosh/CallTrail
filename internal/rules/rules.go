// Package rules reads calltrail/rules.yaml: corrections that a person has made
// to the call graph.
package rules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Path is where the rules file lives inside a project.
const Path = "calltrail/rules.yaml"

// External marks a function outside the project in a rule, as in
// "external:stripe.charge".
const External = "external:"

type File struct {
	Version int
	Ignore  []string
	Rules   []*Rule
}

// Rule has an id, a reason and exactly one action.
type Rule struct {
	ID  string
	Why string

	Remove  *Edge
	Add     *Edge
	Set     *Set
	Type    *Type
	Returns *Returns

	Used int `yaml:"-"`
}

// Edge names calls from one function to another. Call and Line narrow it to
// particular call sites.
type Edge struct {
	From, To, Call string
	Line           int

	from, to, call *regexp.Regexp
}

// Set gives the complete list of functions a call reaches.
type Set struct {
	From, Call string
	Line       int
	To         []string

	from, call *regexp.Regexp
}

// Type says which class a variable, parameter or field holds.
type Type struct {
	In, Name, Is string

	in *regexp.Regexp
}

// Returns says which class a function returns.
type Returns struct {
	Of, Is string

	of *regexp.Regexp
}

// Glob matches * within one path segment or name and ** across anything.
func Glob(p string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString(`^(?s:`)
	for i := 0; i < len(p); i++ {
		switch {
		case strings.HasPrefix(p[i:], "**/"):
			b.WriteString(`(?:.*/)?`)
			i += 2
		case strings.HasPrefix(p[i:], "**"):
			b.WriteString(`.*`)
			i++
		case p[i] == '*':
			b.WriteString(`[^/#]*`)
		default:
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		}
	}
	b.WriteString(`)$`)
	return regexp.Compile(b.String())
}

// Load returns an empty file if path does not exist and required is false.
func Load(path string, required bool) (*File, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !required {
		return &File{Version: 1}, nil
	}
	if err != nil {
		return nil, err
	}
	f, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

func Parse(b []byte) (*File, error) {
	f := &File{}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(f); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if f.Version != 1 {
		return nil, fmt.Errorf(`"version: 1" is required`)
	}
	seen := map[string]bool{}
	var errs []error
	for i, r := range f.Rules {
		if r == nil || r.ID == "" {
			errs = append(errs, fmt.Errorf("rule %d has no id", i+1))
			continue
		}
		if seen[r.ID] {
			errs = append(errs, fmt.Errorf("rule %s: id is used twice", r.ID))
		}
		seen[r.ID] = true
		if err := r.compile(); err != nil {
			errs = append(errs, fmt.Errorf("rule %s: %w", r.ID, err))
		}
	}
	return f, errors.Join(errs...)
}

func (r *Rule) compile() error {
	var errs []error
	need := func(name, v string) *regexp.Regexp {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
			return nil
		}
		re, err := Glob(v)
		if err != nil {
			errs = append(errs, err)
		}
		return re
	}
	plain := func(name, v string) {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		} else if strings.Contains(v, "*") {
			errs = append(errs, fmt.Errorf("%s must name one thing, without *", name))
		}
	}
	text := func(v string) *regexp.Regexp {
		if v == "" {
			return nil
		}
		return need("call", v)
	}
	actions := 0
	if e := r.Remove; e != nil {
		actions++
		if e.From == "" {
			e.From = "**"
		}
		e.from, e.to, e.call = need("from", e.From), need("to", e.To), text(e.Call)
	}
	if e := r.Add; e != nil {
		actions++
		plain("to", e.To)
		e.from, e.call = need("from", e.From), text(e.Call)
		if e.Line != 0 && e.Call == "" {
			errs = append(errs, errors.New("line needs call"))
		}
	}
	if s := r.Set; s != nil {
		actions++
		s.from, s.call = need("from", s.From), need("call", s.Call)
		for _, t := range s.To {
			plain("to", t)
		}
	}
	if t := r.Type; t != nil {
		actions++
		t.in = need("in", t.In)
		plain("name", t.Name)
		plain("is", t.Is)
	}
	if t := r.Returns; t != nil {
		actions++
		t.of = need("of", t.Of)
		plain("is", t.Is)
	}
	if actions != 1 {
		errs = append(errs, errors.New("needs exactly one of remove, add, set, type, returns"))
	}
	return errors.Join(errs...)
}

func site(from, call *regexp.Regexp, wantLine int, fn, text string, line int) bool {
	return from.MatchString(fn) && (call == nil || call.MatchString(text)) && (wantLine == 0 || wantLine == line)
}

// AtSite reports whether the edge rule is about this call site.
func (e *Edge) AtSite(fn, text string, line int) bool {
	return site(e.from, e.call, e.Line, fn, text, line)
}
func (e *Edge) FromMatches(fn string) bool { return e.from.MatchString(fn) }
func (e *Edge) ToMatches(fn string) bool   { return e.to.MatchString(fn) }
func (s *Set) AtSite(fn, text string, line int) bool {
	return site(s.from, s.call, s.Line, fn, text, line)
}
func (t *Type) InMatches(id string) bool    { return t.in.MatchString(id) }
func (t *Returns) OfMatches(id string) bool { return t.of.MatchString(id) }
