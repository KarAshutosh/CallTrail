// Package graph is the call graph that calltrail writes, and questions about it.
package graph

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

const (
	Format  = "calltrail/1"
	Version = "0.2.0"
)

type Graph struct {
	Format    string     `json:"format"`
	Tool      string     `json:"tool"`
	Languages []Language `json:"languages"`
	Summary   Summary    `json:"summary"`
	Functions []Function `json:"functions"`
	Calls     []Call     `json:"calls"`
	Entries   []Entry    `json:"entries"`
	Rules     Rules      `json:"rules"`
	Problems  []Problem  `json:"problems"`
}

type Language struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Files   int    `json:"files"`
}

type Summary struct {
	Files      int            `json:"files"`
	Functions  int            `json:"functions"`
	Calls      int            `json:"calls"`
	Resolved   int            `json:"resolved"`
	External   int            `json:"external"`
	Unresolved int            `json:"unresolved"`
	Links      map[string]int `json:"linksByConfidence"`
}

type Function struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // module, function, method, constructor, macro or declaration
	Language string `json:"language"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	EndLine  int    `json:"endLine"`
}

// Call is one place in the code that calls something.
type Call struct {
	From       string    `json:"from"`
	File       string    `json:"file"`
	Line       int       `json:"line"`
	Column     int       `json:"column"`
	Text       string    `json:"text"`
	Implicit   string    `json:"implicit,omitempty"` // method that the syntax calls, such as __enter__ for with
	Status     string    `json:"status"`             // resolved, external or unresolved
	Targets    []Target  `json:"targets"`
	External   []string  `json:"external,omitempty"`
	Constructs []string  `json:"constructs,omitempty"`
	Incomplete bool      `json:"incomplete,omitempty"` // more values came here than were followed
	Why        string    `json:"why,omitempty"`
	Removed    []Removed `json:"removed,omitempty"`
	When       []string  `json:"when,omitempty"`    // conditions and loops around the call, outermost first
	Request    string    `json:"request,omitempty"` // the address it asks for, such as GET /users/*
}

// Entry is a place where the program starts to run code because of something
// outside the code: a request, a click, a page that opens.
type Entry struct {
	Kind string   `json:"kind"`         // route, middleware, page, event, render or lifecycle
	Name string   `json:"name"`         // GET /users/:id, /login, click, ngOnInit
	Of   string   `json:"of,omitempty"` // the class it belongs to
	File string   `json:"file"`
	Line int      `json:"line"`
	From string   `json:"from,omitempty"` // the function that sets it up
	To   []string `json:"to"`             // the functions that run. For a route, the last one answers
}

type Target struct {
	To         string `json:"to"`
	Confidence string `json:"confidence"` // rule, certain, likely or possible
	Reason     string `json:"reason"`
	Rule       string `json:"rule,omitempty"`
}

type Removed struct {
	To   string `json:"to"`
	Rule string `json:"rule"`
}

type Rules struct {
	Applied []RuleUse `json:"applied"`
	Unused  []string  `json:"unused"`
}

type RuleUse struct {
	ID    string `json:"id"`
	Count int    `json:"count"`
}

type Problem struct {
	File    string `json:"file,omitempty"`
	Message string `json:"message"`
}

// Rank orders confidence levels; higher is more certain.
var Rank = map[string]int{"possible": 1, "likely": 2, "certain": 3, "rule": 4}

func Encode(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.SetIndent("", " ")
	return e.Encode(v)
}

func Read(r io.Reader) (*Graph, error) {
	g := &Graph{}
	if err := json.NewDecoder(r).Decode(g); err != nil {
		return nil, err
	}
	if g.Format != Format {
		return nil, fmt.Errorf("format is %q, want %q", g.Format, Format)
	}
	return g, nil
}

// Find returns the ids that a person may mean by name: the exact id, else every
// function whose id ends with it.
func (g *Graph) Find(name string) []string {
	var out []string
	for _, f := range g.Functions {
		if f.ID == name {
			return []string{name}
		}
		if rest, ok := strings.CutSuffix(f.ID, name); ok && strings.ContainsAny(rest[len(rest)-1:], "#./") {
			out = append(out, f.ID)
		}
	}
	return out
}

// Step is one link of a query answer.
type Step struct {
	From       string `json:"from"`
	To         string `json:"to"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Text       string `json:"text"`
	Confidence string `json:"confidence"`
	Reason     string `json:"reason"`
	Depth      int    `json:"depth"`
}

func (g *Graph) steps(min int, reverse bool) map[string][]Step {
	out := map[string][]Step{}
	for _, c := range g.Calls {
		for _, t := range c.Targets {
			if Rank[t.Confidence] < min {
				continue
			}
			s := Step{c.From, t.To, c.File, c.Line, c.Text, t.Confidence, t.Reason, 0}
			key := s.From
			if reverse {
				key = s.To
			}
			out[key] = append(out[key], s)
		}
	}
	return out
}

// Walk lists links reachable from start, nearest first. With reverse it lists
// callers instead of callees.
func (g *Graph) Walk(start []string, depth, min int, reverse bool) []Step {
	next := g.steps(min, reverse)
	seen := map[string]bool{}
	for _, s := range start {
		seen[s] = true
	}
	out := []Step{}
	for d := 1; len(start) > 0 && (depth == 0 || d <= depth); d++ {
		sort.Strings(start)
		var more []string
		for _, id := range start {
			for _, s := range next[id] {
				s.Depth = d
				out = append(out, s)
				to := s.To
				if reverse {
					to = s.From
				}
				if !seen[to] {
					seen[to] = true
					more = append(more, to)
				}
			}
		}
		start = more
	}
	return out
}

// Path returns a shortest chain of calls, or nil.
func (g *Graph) Path(from, to []string, min int) []Step {
	goal := map[string]bool{}
	for _, t := range to {
		goal[t] = true
	}
	next := g.steps(min, false)
	via := map[string]*Step{}
	queue := append([]string(nil), from...)
	sort.Strings(queue)
	for _, s := range queue {
		via[s] = nil
	}
	for i := 0; i < len(queue); i++ {
		for _, s := range next[queue[i]] {
			_, seen := via[s.To]
			if goal[s.To] {
				path := []Step{s}
				for p := via[s.From]; p != nil; p = via[p.From] {
					path = append([]Step{*p}, path...)
				}
				for i := range path {
					path[i].Depth = i + 1
				}
				return path
			}
			if !seen {
				via[s.To] = &s
				queue = append(queue, s.To)
			}
		}
	}
	return nil
}
