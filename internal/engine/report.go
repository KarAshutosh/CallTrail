package engine

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"calltrail/internal/graph"
	"calltrail/internal/rules"
)

// applyRules adds what the rules say before solving, so that a corrected call
// also passes its arguments and result on.
func (e *engine) applyRules() error {
	e.returnRules = map[string]nodeID{}
	var errs []error
	missing := func(r *rules.Rule, what, id string) {
		e.problem(rules.Path, fmt.Sprintf("rule %s: not used, because there is no %s %s%s", r.ID, what, id, e.suggest(what, id)))
	}
	classNode := func(r *rules.Rule, id string) nodeID {
		if name, ok := strings.CutPrefix(id, rules.External); ok {
			return e.extNode(name)
		}
		c := e.clsByID[id]
		if c == nil {
			missing(r, "class", id)
			return 0
		}
		return e.constant(e.value(value{k: vTyped, a: c.index}))
	}
	sites := e.sites // rules that add sites must not match them
	connect := func(r *rules.Rule, s *site, to string) bool {
		if name, ok := strings.CutPrefix(to, rules.External); ok {
			s.ext = append(s.ext, name)
			return true
		}
		fn := e.fnByID[to]
		if fn == nil {
			return false
		}
		for _, x := range e.opt.Rules.Rules {
			if x.Remove != nil && x.Remove.ToMatches(fn.id) && x.Remove.AtSite(s.fn.id, s.text, s.line) {
				errs = append(errs, fmt.Errorf("rules %s and %s contradict each other: the call %q in %s to %s", r.ID, x.ID, s.text, s.fn.id, to))
			}
		}
		self := 0
		if fn.f.lang.Meaning.SelfParameter && fn.cls != nil && !fn.static {
			self = 1
		}
		e.link(s, fn, self, "rule", r.ID)
		return true
	}
	for _, r := range e.opt.Rules.Rules {
		switch {
		case r.Set != nil:
			known := true
			for _, to := range r.Set.To {
				if !strings.HasPrefix(to, rules.External) && e.fnByID[to] == nil {
					missing(r, "function", to)
					known = false
				}
			}
			if !known {
				continue
			}
			for _, s := range sites {
				if !r.Set.AtSite(s.fn.id, s.text, s.line) {
					continue
				}
				if s.fixed != "" {
					errs = append(errs, fmt.Errorf("rules %s and %s both set the call %q in %s", s.fixed, r.ID, s.text, s.fn.id))
					continue
				}
				s.fixed = r.ID
				r.Used++
				for _, to := range r.Set.To {
					connect(r, s, to)
				}
			}
		case r.Add != nil:
			if !strings.HasPrefix(r.Add.To, rules.External) && e.fnByID[r.Add.To] == nil {
				missing(r, "function", r.Add.To)
				continue
			}
			if r.Add.Call != "" {
				for _, s := range sites {
					if r.Add.AtSite(s.fn.id, s.text, s.line) && connect(r, s, r.Add.To) {
						r.Used++
					}
				}
				continue
			}
			for _, fn := range e.fns {
				if r.Add.FromMatches(fn.id) && (fn.hasBody || fn.cls != nil) {
					s := e.newSite(fn.f, fn.node, fn, "(added by rule)")
					s.callee, s.result = e.newNode(), e.newNode()
					connect(r, s, r.Add.To)
					r.Used++
				}
			}
		case r.Type != nil:
			v := classNode(r, r.Type.Is)
			if v == 0 {
				continue
			}
			give := func(owner string, n nodeID) {
				if n != 0 && r.Type.InMatches(owner) {
					e.fix(n, v)
					r.Used++
				}
			}
			for _, l := range e.langs {
				for _, f := range l.files {
					give(f.path, f.scope.vars[r.Type.Name])
					give(f.path, f.mod.scope.vars[r.Type.Name])
					var at []int32
					for n := range f.scopes {
						at = append(at, n)
					}
					sortInts(at)
					for _, n := range at {
						if sc := f.scopes[n]; sc.kind != classScope {
							give(ownerOf(sc, f), sc.vars[r.Type.Name])
						}
					}
				}
			}
			for _, c := range e.classes {
				if r.Type.InMatches(c.id) {
					give(c.id, e.member(c, r.Type.Name))
				}
			}
		case r.Returns != nil:
			v := classNode(r, r.Returns.Is)
			if v == 0 {
				continue
			}
			if name, ok := strings.CutPrefix(r.Returns.Of, rules.External); ok {
				e.returnRules[name] = v
				r.Used++ // corrected in report if the name is never called
				continue
			}
			for _, fn := range e.fns {
				if r.Returns.OfMatches(fn.id) {
					e.fix(fn.ret, v)
					r.Used++
				}
			}
		}
	}
	return errors.Join(errs...)
}

func ownerOf(sc *scope, f *file) string {
	for ; sc != nil; sc = sc.parent {
		if sc.fn != nil {
			return sc.fn.id
		}
	}
	return f.path
}

// suggest helps with a mistyped or outdated id.
func (e *engine) suggest(what, id string) string {
	name := id[strings.LastIndexAny(id, "#.")+1:]
	var near []string
	if what == "class" {
		for _, c := range e.classes {
			if c.name == name {
				near = append(near, c.id)
			}
		}
	} else {
		for _, fn := range e.fns {
			if fn.name == name {
				near = append(near, fn.id)
			}
		}
	}
	if len(near) == 0 {
		return ""
	}
	if len(near) > 3 {
		near = near[:3]
	}
	return "; did you mean " + strings.Join(near, " or ") + "?"
}

// certain reports whether a variable can only ever be one function or class,
// judging by names alone.
func (e *engine) certain(n nodeID) bool {
	for i := 0; n != 0 && i < 50; i++ {
		f := &e.flows[n]
		if f.writes != 1 {
			return false
		}
		if f.decl {
			return true
		}
		n = f.alias
	}
	return false
}

func (e *engine) certainSite(s *site) bool {
	if s.recv != 0 {
		m := e.moduleOf(s.recv)
		return m != nil && e.certain(e.declaredIn(m, s.prop, nil))
	}
	return e.certain(s.callee)
}

func (e *engine) moduleOf(n nodeID) *module {
	f := &e.flows[n]
	if f.writes == 1 {
		return f.module
	}
	return nil
}

func (e *engine) report() *graph.Graph {
	g := &graph.Graph{Format: graph.Format, Tool: e.opt.Tool, Languages: []graph.Language{}, Functions: []graph.Function{},
		Calls: []graph.Call{}, Rules: graph.Rules{Applied: []graph.RuleUse{}, Unused: []string{}}, Problems: []graph.Problem{}}
	g.Summary.Links = map[string]int{"rule": 0, "certain": 0, "likely": 0, "possible": 0}
	for _, l := range e.langs {
		g.Languages = append(g.Languages, graph.Language{Name: l.Name, Version: l.Version, SHA256: l.SHA256, Files: len(l.files)})
		g.Summary.Files += len(l.files)
	}
	if e.step > 0 {
		e.problem("", fmt.Sprintf("this project is large, so at most %d values per variable were followed instead of %d; scanning parts of it separately finds more", e.limit, maxValues))
	}
	used := map[*function]bool{}
	for _, s := range e.sites {
		if c, ok := e.reportCall(s); ok {
			c.When, c.Request = s.f.around(s), s.request
			g.Calls = append(g.Calls, c)
			used[s.fn] = true
			for _, t := range c.Targets {
				used[e.fnByID[t.To]] = true
				g.Summary.Links[t.Confidence]++
			}
			switch c.Status {
			case "resolved":
				g.Summary.Resolved++
			case "external":
				g.Summary.External++
			default:
				g.Summary.Unresolved++
			}
		}
	}
	sort.SliceStable(g.Calls, func(i, j int) bool {
		a, b := &g.Calls[i], &g.Calls[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		if a.From != b.From {
			return a.From < b.From
		}
		return a.Text < b.Text
	})
	for _, fn := range e.fns {
		if (fn.kind == "module" || !fn.hasBody) && !used[fn] {
			continue
		}
		nd := fn.f.t.Nodes[fn.node]
		line, _ := fn.f.t.Position(nd.Start)
		end, _ := fn.f.t.Position(max(nd.End, 1) - 1)
		if fn.kind == "module" {
			line = 1
		}
		kind := fn.kind
		if !fn.hasBody {
			kind = "declaration"
		}
		g.Functions = append(g.Functions, graph.Function{ID: fn.id, Name: fn.name, Kind: kind, Language: fn.f.lang.Name,
			File: fn.f.path, Line: line, EndLine: max(end, line)})
	}
	sort.SliceStable(g.Functions, func(i, j int) bool { return g.Functions[i].ID < g.Functions[j].ID })
	g.Summary.Functions, g.Summary.Calls = len(g.Functions), len(g.Calls)

	called := map[string]bool{}
	for _, s := range e.sites {
		for _, x := range s.ext {
			called[x] = true
		}
	}
	for _, r := range e.opt.Rules.Rules {
		if r.Returns != nil && r.Used > 0 {
			if name, ok := strings.CutPrefix(r.Returns.Of, rules.External); ok && !called[name] {
				r.Used = 0
			}
		}
		if r.Used > 0 {
			g.Rules.Applied = append(g.Rules.Applied, graph.RuleUse{ID: r.ID, Count: r.Used})
		} else {
			g.Rules.Unused = append(g.Rules.Unused, r.ID)
		}
	}
	sort.Slice(g.Rules.Applied, func(i, j int) bool { return g.Rules.Applied[i].ID < g.Rules.Applied[j].ID })
	sort.Strings(g.Rules.Unused)
	g.Problems = append(g.Problems, e.problems...)
	sort.SliceStable(g.Problems, func(i, j int) bool { return g.Problems[i].File < g.Problems[j].File })
	return g
}

func (e *engine) reportCall(s *site) (graph.Call, bool) {
	c := graph.Call{From: s.fn.id, File: s.f.path, Line: s.line, Column: s.col, Text: s.text, Implicit: s.implicit, Targets: []graph.Target{}}
	c.Incomplete = s.fixed == "" && (e.flows[s.callee].wide || e.flows[s.recv].wide)
	links := s.links
	if slices.ContainsFunc(links, func(l *link) bool { return l.fn.hasBody }) {
		links = nil
		for _, l := range s.links { // a declaration adds nothing next to an implementation
			if l.fn.hasBody || l.rule != "" {
				links = append(links, l)
			}
		}
	}
	links = slices.DeleteFunc(slices.Clone(links), func(l *link) bool { return l.rule == "" && e.replaced(l.fn, s) })
	direct := 0
	for _, l := range links {
		if l.reason != "callback" && l.reason != "address" {
			direct++
		}
	}
	for _, x := range s.ext { // names such as "?.get" are guesses about results
		if !strings.ContainsAny(x, "?(") {
			direct++
		}
	}
	for _, l := range links {
		t := graph.Target{To: l.fn.id, Reason: l.reason, Rule: l.rule}
		switch {
		case l.rule != "":
			t.Confidence = "rule"
		case l.reason == "callback" || l.reason == "address":
			t.Confidence = l.confidence
		case l.reason == "name match" || direct > 1:
			t.Confidence = "possible"
		case e.certainSite(s):
			t.Confidence = "certain"
			if t.Reason == "value" {
				t.Reason = "name"
			}
		default:
			t.Confidence = "likely"
		}
		c.Targets = append(c.Targets, t)
	}
	sort.Slice(c.Targets, func(i, j int) bool { return c.Targets[i].To < c.Targets[j].To })
	c.External = slices.Clone(s.ext)
	sort.Strings(c.External)
	c.External = slices.Compact(c.External)
	if len(links) == 0 && len(c.External) == 0 && s.recv != 0 {
		// The project can add to a library's namespace, such as std.
		for _, v := range e.flows[s.recv].vals {
			x := e.values[v]
			if x.k == vClass && e.classes[x.a].space {
				c.External = []string{e.classes[x.a].name + "." + s.prop}
				break
			}
			if x.k == vObj || x.k == vFunc || x.k == vBound { // a built-in method, such as [].join
				c.External = []string{unknown + "." + s.prop}
			}
		}
	}
	for _, k := range s.builds {
		if !slices.Contains(c.Constructs, k.id) {
			c.Constructs = append(c.Constructs, k.id)
		}
	}
	sort.Strings(c.Constructs)
	for _, r := range s.removed {
		c.Removed = append(c.Removed, graph.Removed{To: r.fn.id, Rule: r.rule})
	}
	sort.Slice(c.Removed, func(i, j int) bool { return c.Removed[i].To < c.Removed[j].To })
	if s.quiet && len(c.Targets) == 0 && len(c.Removed) == 0 {
		return c, false
	}
	switch {
	case len(c.Targets) > 0 || len(c.Constructs) > 0 || s.fixed != "" && len(c.External) == 0:
		c.Status = "resolved"
	case len(c.External) > 0:
		c.Status = "external"
	default:
		c.Status = "unresolved"
		c.Why = e.why(s)
	}
	return c, true
}

// replaced reports whether the call reaches a decorator's wrapper instead of fn.
func (e *engine) replaced(fn *function, s *site) bool {
	for _, n := range fn.wrapped {
		for _, v := range e.flows[n].vals {
			if x := e.values[v]; (x.k == vFunc || x.k == vBound) && e.fns[x.a] != fn && s.byFn[e.fns[x.a]] != nil {
				return true
			}
		}
	}
	return false
}

func (e *engine) why(s *site) string {
	switch {
	case len(s.removed) > 0:
		return "rules removed every target"
	case s.tooMany > 0:
		return fmt.Sprintf("nothing is known about the receiver, and %d methods are named %s", s.tooMany, s.prop)
	case s.prop != "" && len(e.flows[s.recv].vals) == 0:
		return "nothing is known about the receiver"
	case s.prop != "":
		for _, v := range e.flows[s.recv].vals {
			if x := e.values[v]; x.k == vInst || x.k == vTyped || x.k == vClass {
				return fmt.Sprintf("%s has no method %s", e.classes[x.a].id, s.prop)
			}
		}
		return "the receiver has no known field " + s.prop
	}
	return "no function was found that reaches this name"
}
