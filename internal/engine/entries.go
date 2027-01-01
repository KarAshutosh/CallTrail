package engine

import (
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"calltrail/internal/graph"
)

// A call graph alone does not say where a program starts, and it stops where
// two programs talk over an address. This pass adds both: entries, and links
// from a request to the functions that answer it. Nothing is guessed: an
// address has to fit exactly.

// view answers questions about the syntax tree that the other passes do not ask.
type view struct {
	up     []int32            // parent of every node
	values map[string][]int32 // what a name is set to, by name
	calls  map[int32]*site    // by call node
}

func (e *engine) view(f *file) *view {
	if f.view != nil {
		return f.view
	}
	t := f.t
	v := &view{up: make([]int32, len(t.Nodes)), values: map[string][]int32{}, calls: map[int32]*site{}}
	v.up[0] = -1
	for n := range t.Nodes {
		n := int32(n)
		t.Children(n, func(k int32) bool { v.up[k] = n; return true })
		if r := f.rule(n); r.Do == "var" && r.Name != nil && r.Value != nil {
			if x, y := r.Name.One(t, n), r.Value.One(t, n); x >= 0 && y >= 0 {
				v.values[t.Text(x)] = append(v.values[t.Text(x)], y)
			}
		}
	}
	f.view = v
	if e.sitesOf == nil {
		e.sitesOf = map[*file][]*site{}
		for _, s := range e.sites {
			if !s.inner && s.implicit == "" {
				e.sitesOf[s.f] = append(e.sitesOf[s.f], s)
			}
		}
	}
	for _, s := range e.sitesOf[f] {
		for n := s.n; n >= 0; n = v.up[n] {
			if do := f.rule(n).Do; do == "call" || do == "new" {
				if v.calls[n] == nil {
					v.calls[n] = s
				}
				break
			}
		}
	}
	return v
}

// nameless reports whether a function is only a value, such as x => x + 1.
func (fn *function) nameless() bool {
	return strings.HasPrefix(fn.name, "<") || strings.HasPrefix(fn.name, "func") && len(fn.name) > 4 && strings.Trim(fn.name[4:], "0123456789") == ""
}

// around lists what decides whether the call runs, outermost first. It goes up
// to the nearest function with a name, so callbacks belong to their function.
func (f *file) around(s *site) []string {
	if f.view == nil || s.fn.node < 0 || int(s.n) >= len(f.view.up) {
		return nil
	}
	end := s.fn
	for end.nameless() && end.parent != nil && end.parent.f == f {
		end = end.parent
	}
	var out []string
	t := f.t
	for k, n := s.n, f.view.up[s.n]; n >= 0 && k != end.node; k, n = n, f.view.up[n] {
		if int(t.Nodes[n].Kind) >= len(f.ps.When) || !t.Nodes[n].Named { // a syntax error has no kind
			continue
		}
		w := f.ps.When[t.Nodes[n].Kind]
		if w == nil {
			continue
		}
		field := t.FieldName(k)
		if w.Test != "" && field == w.Test || w.Body != "" && field != w.Body {
			continue
		}
		text := w.Word
		if w.Else != "" && field == w.Else {
			text = "else"
		}
		if w.Test != "" {
			t.Children(n, func(x int32) bool {
				if t.FieldName(x) != w.Test {
					return true
				}
				text += " " + short(t.Text(x))
				return false
			})
		}
		out = append(out, text)
	}
	slices.Reverse(out)
	return out
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 1 && s[0] == '(' && s[len(s)-1] == ')' {
		s = s[1 : len(s)-1]
	}
	if r := []rune(s); len(r) > 100 {
		s = string(r[:97]) + "..."
	}
	return s
}

const anything = "\x01" // a part of an address that is only known when the program runs

// address reads an expression as text. Parts that cannot be known become
// anything; ok is false if nothing at all is known.
func (e *engine) address(f *file, n int32, depth int) (string, bool) {
	t, r := f.t, f.rule(n)
	if depth > 8 {
		return anything, false
	}
	same := func(name string) (string, bool) {
		if v := e.view(f).values[name]; len(v) == 1 && v[0] != n {
			return e.address(f, v[0], depth+1)
		}
		return anything, false
	}
	switch r.Do {
	case "literal":
		if r.Text == "number" {
			return t.Text(n), true
		}
		var parts []int32 // code inside the text, as in `/users/${id}`
		t.Children(n, func(k int32) bool {
			if t.Nodes[k].Named && len(e.kids(f, k)) > 0 {
				parts = append(parts, k)
			}
			return true
		})
		if len(parts) == 0 {
			return strings.Trim(strings.TrimLeft(t.Text(n), "rRfFbBuU"), "\"'`"), true
		}
		var b strings.Builder
		at := t.Nodes[n].Start + 1
		if s := t.Text(n); len(s) > 1 && (s[0] == 'f' || s[0] == 'F') && (s[1] == '"' || s[1] == '\'') {
			at++
		}
		for _, k := range parts {
			b.Write(t.Src[at:t.Nodes[k].Start])
			s := anything
			if in := e.kids(f, k); len(in) == 1 {
				s, _ = e.address(f, in[0], depth+1)
			}
			b.WriteString(s)
			at = t.Nodes[k].End
		}
		b.Write(t.Src[at:max(at, t.Nodes[n].End-1)])
		return b.String(), true
	case "name":
		return same(t.Text(n))
	case "member":
		if x, o := r.Name.One(t, n), r.Object.One(t, n); x >= 0 && (o < 0 || f.rule(o).Do == "this" || t.Text(o) == "self") {
			return same(t.Text(x))
		}
	case "value":
		in := e.kids(f, n)
		if len(in) == 1 {
			return e.address(f, in[0], depth+1)
		}
		plus := false
		t.Children(n, func(k int32) bool { plus = plus || t.Text(k) == "+"; return !plus })
		if plus && len(in) == 2 {
			a, ok1 := e.address(f, in[0], depth+1)
			b, ok2 := e.address(f, in[1], depth+1)
			return a + b, ok1 || ok2
		}
	}
	return anything, false
}

var (
	server      = regexp.MustCompile(`^(?:(?:https?|wss?)://[^/]*|` + anything + `+)(/|$)`)
	placeholder = regexp.MustCompile(`^[:<{*]|` + anything)
)

// words splits an address. "*" stands for a part that can be anything.
func words(s string) []string {
	s = server.ReplaceAllString(s, "$1")
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if !strings.HasPrefix(s, "/") {
		return nil
	}
	// '/whoami' + query: what follows the last word is most likely a query.
	if i := strings.LastIndex(s, "/"); strings.HasSuffix(s, anything) && !strings.HasPrefix(s[i+1:], anything) {
		s = strings.TrimRight(s, anything)
	}
	out := []string{}
	for _, w := range strings.Split(s, "/") {
		switch {
		case w == "":
		case placeholder.MatchString(w):
			out = append(out, "*")
		default:
			out = append(out, w)
		}
	}
	return out
}

// sameAddress reports how many words of a route and a request are the same, or -1.
func sameAddress(route, request []string) int {
	if len(route) != len(request) {
		return -1
	}
	n := 0
	for i, w := range route {
		switch {
		case w == "*":
		case request[i] == "*" || !strings.EqualFold(w, request[i]):
			return -1
		default:
			n++
		}
	}
	return n
}

func group(re *regexp.Regexp, m []string, name string) string {
	if i := re.SubexpIndex(name); i >= 0 && m != nil {
		return m[i]
	}
	return ""
}

// functionsIn lists the functions of this project that an argument can be. A
// wrapper such as retry(save) stands for what it is given.
func (e *engine) functionsIn(f *file, n int32, node nodeID) []*function {
	if s := e.view(f).calls[n]; s != nil {
		var inner []*function
		if list := f.rule(n).Args.One(f.t, n); list >= 0 {
			for i, k := range e.kids(f, list) {
				if i < len(s.args) {
					inner = append(inner, e.functionsIn(f, k, s.args[i].node)...)
				}
			}
		}
		if len(inner) > 0 {
			return inner
		}
	}
	var out []*function
	for _, v := range e.flows[node].vals {
		if x := e.values[v]; x.k == vFunc || x.k == vBound {
			if fn := e.fns[x.a]; fn.hasBody && !slices.Contains(out, fn) {
				out = append(out, fn)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

type route struct {
	verb  string
	words []string
	to    []*function
}

func (e *engine) findEntries() []graph.Entry {
	out := []graph.Entry{}
	var routes []route
	ids := func(fns []*function) []string {
		l := []string{}
		for _, fn := range fns {
			if !slices.Contains(l, fn.id) {
				l = append(l, fn.id)
			}
		}
		return l
	}
	add := func(verb, address string, f *file, line int, from string, to []*function) {
		kind := "route"
		if verb == "USE" {
			kind = "middleware"
		} else if len(to) > 0 {
			routes = append(routes, route{verb, words(address), to})
		}
		out = append(out, graph.Entry{Kind: kind, Name: verb + " " + strings.ReplaceAll(address, anything, "*"), File: f.path, Line: line, From: from, To: ids(to)})
	}
	type request struct {
		s     *site
		verb  string
		words []string
	}
	var requests []request
	for _, l := range e.langs {
		for _, f := range l.files {
			e.view(f)
		}
	}
	for _, s := range slices.Clone(e.sites) {
		find := s.f.lang.Find
		if s.inner || s.implicit != "" || find.Routes == nil && find.Requests == nil {
			continue
		}
		f, v := s.f, e.view(s.f)
		n := s.n
		for n >= 0 && v.calls[n] != s {
			n = v.up[n]
		}
		if n < 0 {
			continue
		}
		list := f.rule(n).Args.One(f.t, n)
		if list < 0 {
			continue
		}
		args := e.kids(f, list)
		if len(args) == 0 {
			continue
		}
		if find.Routes != nil {
			if m := find.Routes.FindStringSubmatch(s.text); m != nil {
				a, ok := e.address(f, args[0], 0)
				verb := strings.ToUpper(group(find.Routes, m, "verb"))
				if first, rest, two := strings.Cut(a, " "); two && strings.HasPrefix(rest, "/") { // Go: "GET /users"
					verb, a = first, rest
				}
				if verb == "" || strings.HasPrefix(verb, "HANDLE") {
					verb = "ALL"
				}
				if ok && strings.HasPrefix(a, "/") && !strings.Contains(a, "\n") {
					var to []*function
					for i, k := range args {
						if i > 0 && i < len(s.args) {
							to = append(to, e.functionsIn(f, k, s.args[i].node)...)
						}
					}
					add(verb, a, f, s.line, s.fn.id, to)
					continue
				}
			}
		}
		if find.Requests != nil {
			if m := find.Requests.FindStringSubmatch(s.text); m != nil {
				verb := group(find.Requests, m, "verb")
				if verb == "" && find.Verb != nil {
					verb = group(find.Verb, find.Verb.FindStringSubmatch(f.t.Text(list)), "verb")
				}
				if verb == "" {
					verb = "get"
				}
				if a, ok := e.address(f, args[0], 0); ok {
					if w := words(a); slices.ContainsFunc(w, func(x string) bool { return x != "*" }) {
						requests = append(requests, request{s, strings.ToUpper(verb), w})
					}
				}
			}
		}
	}
	for _, l := range e.langs {
		if l.Find.Marks != nil {
			e.markedRoutes(l, add)
		}
		if l.Find.Pages != nil || l.Find.File != nil {
			out = append(out, e.pages(l)...)
		}
	}
	for _, r := range requests {
		r.s.request = r.verb + " /" + strings.Join(r.words, "/")
		best := -1
		var to []*function
		shape := map[string]bool{}
		for _, x := range routes {
			if x.verb != r.verb && x.verb != "ALL" {
				continue
			}
			n := sameAddress(x.words, r.words)
			if n < 0 || n < best {
				continue
			}
			if n > best {
				best, to, shape = n, nil, map[string]bool{}
			}
			shape[strings.Join(x.words, "/")] = true
			for _, fn := range x.to {
				if !slices.Contains(to, fn) {
					to = append(to, fn)
				}
			}
		}
		if len(shape) != 1 { // none, or two that fit equally well
			continue
		}
		for _, fn := range to {
			if r.s.byFn[fn] != nil {
				continue
			}
			k := &link{fn: fn, confidence: "likely", reason: "address"}
			r.s.links = append(r.s.links, k)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := &out[i], &out[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Kind+a.Name < b.Kind+b.Name
	})
	return out
}

// heading is the source text in front of a function or class: decorators and
// annotations, wherever the grammar puts them.
func (e *engine) heading(f *file, n int32) string {
	t, v := f.t, e.view(f)
	start := t.Nodes[n].Start
	for p := v.up[n]; p >= 0; p = v.up[p] {
		if do := f.rule(p).Do; do != "decorated" && do != "export" {
			break
		}
		n = p
		start = t.Nodes[p].Start
	}
	if p := v.up[n]; p >= 0 {
		var kids []int32
		t.Children(p, func(k int32) bool { kids = append(kids, k); return k != n })
		for i := len(kids) - 2; i >= 0; i-- {
			k := t.KindName(kids[i])
			if !strings.Contains(k, "decorator") && !strings.Contains(k, "comment") && !strings.Contains(k, "annotation") {
				break
			}
			start = t.Nodes[kids[i]].Start
		}
	}
	end := t.Nodes[n].End
	if b := f.rule(n).Body.One(t, n); b >= 0 && t.Nodes[b].Start > start {
		end = t.Nodes[b].Start
	}
	return string(t.Src[start:end])
}

func (e *engine) markedRoutes(l *lang, add func(verb, address string, f *file, line int, from string, to []*function)) {
	prefix := map[*class]string{}
	if l.Find.Prefix != nil {
		for _, c := range e.classes {
			if c.f != nil && c.f.lang == l && !c.space {
				if n, ok := nodeOfClass(c); ok {
					prefix[c] = group(l.Find.Prefix, l.Find.Prefix.FindStringSubmatch(e.heading(c.f, n)), "path")
				}
			}
		}
	}
	for _, fn := range e.fns {
		if fn.f.lang != l || fn.kind == "module" || !fn.hasBody {
			continue
		}
		for _, m := range l.Find.Marks.FindAllStringSubmatch(e.heading(fn.f, fn.node), -1) {
			a := group(l.Find.Marks, m, "path")
			if fn.cls != nil && prefix[fn.cls] != "" {
				a = strings.TrimSuffix(prefix[fn.cls], "/") + "/" + strings.TrimPrefix(a, "/")
			}
			if !strings.HasPrefix(a, "/") {
				a = "/" + a
			}
			line, _ := fn.f.t.Position(fn.f.t.Nodes[fn.node].Start)
			verbs := regexp.MustCompile(`\w+`).FindAllString(group(l.Find.Marks, m, "verbs"), -1)
			if len(verbs) == 0 {
				verbs = []string{group(l.Find.Marks, m, "verb")}
			}
			for _, verb := range verbs {
				verb = strings.ToUpper(verb)
				if verb == "ROUTE" {
					verb = "GET"
				}
				if verb == "REQUEST" {
					verb = "ALL"
				}
				add(verb, a, fn.f, line, "", []*function{fn})
			}
		}
	}
}

func nodeOfClass(c *class) (int32, bool) {
	best, ok := int32(0), false
	for n, x := range c.f.classes {
		if x == c && (!ok || n < best) {
			best, ok = n, true
		}
	}
	return best, ok
}

var (
	binding = regexp.MustCompile(`(?s)(\(|\[\(?|\*|\bon-|@|v-on:|:)([A-Za-z][\w.:-]*)\)?\]?\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	braces  = regexp.MustCompile(`(?s)\{\{(.*?)\}\}|@(?:if|else if|for|switch|case|let)\b([^{;]*)`)
	called  = regexp.MustCompile(`(^|[^.\w$])(?:this\.)?([A-Za-z_$][\w$]*)\s*\(`)
)

// pages finds the page for an address, and what HTML templates call.
func (e *engine) pages(l *lang) []graph.Entry {
	var out []graph.Entry
	byName := map[string][]*class{}
	for _, c := range e.classes {
		if c.f != nil && c.f.lang == l && !c.space && !c.iface {
			byName[c.name] = append(byName[c.name], c)
		}
	}
	if re := l.Find.Pages; re != nil {
		for _, f := range l.files {
			src := string(f.t.Src)
			for _, at := range re.FindAllStringSubmatchIndex(src, -1) {
				m := make([]string, len(at)/2)
				for i := range m {
					if at[2*i] >= 0 {
						m[i] = src[at[2*i]:at[2*i+1]]
					}
				}
				if c := byName[group(re, m, "class")]; len(c) == 1 {
					line, _ := f.t.Position(uint32(at[0]))
					out = append(out, graph.Entry{Kind: "page", Name: "/" + strings.TrimPrefix(group(re, m, "path"), "/"), Of: c[0].id, File: f.path, Line: line, To: []string{}})
				}
			}
		}
	}
	if l.Find.File == nil {
		return out
	}
	life := l.Web.Templates.Lifecycle
	for _, c := range e.classes {
		if c.f == nil || c.f.lang != l || c.space || c.iface {
			continue
		}
		n, ok := nodeOfClass(c)
		if !ok {
			continue
		}
		own := func(name string) *function {
			for _, x := range append([]*class{c}, c.bases...) {
				for _, fn := range x.methods[name] {
					if fn.hasBody {
						return fn
					}
				}
			}
			return nil
		}
		head := e.heading(c.f, n)
		html, name, first := "", "", 1
		if m := l.Find.File.FindStringSubmatch(head); m != nil {
			name = path.Join(path.Dir(c.f.path), group(l.Find.File, m, "file"))
			b, err := e.readSource(name)
			if err != nil {
				e.problem(name, "skipped: "+err.Error())
				continue
			}
			html = string(b)
		} else if m := l.Find.Text.FindStringSubmatch(head); m != nil {
			html, name = group(l.Find.Text, m, "text"), c.f.path
			line, _ := c.f.t.Position(c.f.t.Nodes[n].Start)
			first = max(1, line)
		}
		lineOf := func(at int) int { return first + strings.Count(html[:at], "\n") }
		calls := func(kind, event, code string, at int) {
			var to []string
			for _, m := range called.FindAllStringSubmatch(code, -1) {
				if fn := own(m[2]); fn != nil && !slices.Contains(to, fn.id) {
					to = append(to, fn.id)
				}
			}
			if len(to) > 0 {
				out = append(out, graph.Entry{Kind: kind, Name: event, Of: c.id, File: name, Line: lineOf(at), To: to})
			}
		}
		for _, at := range binding.FindAllStringSubmatchIndex(html, -1) {
			kind := "render"
			if s := html[at[2]:at[3]]; s == "(" || s == "on-" || s == "@" || s == "v-on:" {
				kind = "event"
			}
			i := 6
			if at[6] < 0 {
				i = 8
			}
			calls(kind, html[at[4]:at[5]], html[at[i]:at[i+1]], at[0])
		}
		for _, at := range braces.FindAllStringSubmatchIndex(html, -1) {
			i := 2
			if at[2] < 0 {
				i = 4
			}
			calls("render", "text", html[at[i]:at[i+1]], at[0])
		}
		if html == "" && !strings.Contains(head, "@") {
			continue
		}
		for _, name := range life {
			for _, fn := range c.methods[name] {
				if fn.hasBody {
					line, _ := c.f.t.Position(c.f.t.Nodes[fn.node].Start)
					out = append(out, graph.Entry{Kind: "lifecycle", Name: name, Of: c.id, File: c.f.path, Line: line, To: []string{fn.id}})
				}
			}
		}
	}
	return out
}
