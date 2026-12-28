package engine

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"calltrail/internal/pack"
)

// The first pass creates every function and class and declares every name, so
// that the second pass can look names up regardless of the order of the code.

type place struct {
	sc    *scope
	fn    *function
	cls   *class // set directly inside a class body
	hint  string // name for an unnamed function here
	marks []string
	hoist bool
}

func (p place) plain() place { p.hint, p.marks, p.hoist = "", nil, false; return p }

func newScope(kind scopeKind, parent *scope) *scope {
	return &scope{kind: kind, parent: parent, vars: map[string]nodeID{}, classes: map[string]*class{}}
}

func (e *engine) declareFile(f *file) {
	f.top = e.newFunction(f, 0, "<module>", "<module>", "module")
	f.top.hasBody = true
	e.declareKids(f, 0, place{sc: f.scope, fn: f.top})
}

func (e *engine) newFunction(f *file, n int32, name, qual, kind string) *function {
	fn := &function{index: int32(len(e.fns)), f: f, node: n, name: name, qual: qual, kind: kind, typeAt: -1}
	fn.ret, fn.this = e.newShared(), e.newShared()
	e.fns = append(e.fns, fn)
	return fn
}

func (e *engine) newClass(f *file, name, qual string) *class {
	c := &class{index: int32(len(e.classes)), f: f, name: name, qual: qual, methods: map[string][]*function{},
		members: map[string]nodeID{}, declared: map[string]bool{}}
	e.classes = append(e.classes, c)
	return c
}

func (e *engine) assignIDs() {
	unique := func(id string) string {
		e.ids[id]++
		if n := e.ids[id]; n > 1 {
			return fmt.Sprintf("%s~%d", id, n)
		}
		return id
	}
	for _, fn := range e.fns {
		fn.id = unique(fn.f.path + "#" + fn.qual)
		e.fnByID[fn.id] = fn
	}
	e.ids = map[string]int{}
	for _, c := range e.classes {
		c.id = unique(c.f.path + "#" + c.qual)
		e.clsByID[c.id] = c
	}
}

// declareName creates the variable called name in sc. Top-level names belong to
// the whole module, not to the file.
func (e *engine) declareName(sc *scope, name string) nodeID {
	if sc.kind == fileScope {
		sc = sc.parent
	}
	return e.declareLocal(sc, name)
}

func (e *engine) declareLocal(sc *scope, name string) nodeID {
	if name == "" || name == "_" && !(sc.kind == moduleScope) {
		return 0
	}
	if sc.kind == classScope {
		if !sc.cls.declared[name] {
			sc.cls.declared[name] = true
			sc.cls.fields = append(sc.cls.fields, name)
		}
		return e.member(sc.cls, name)
	}
	if n, ok := sc.vars[name]; ok {
		return n
	}
	n := e.newNode()
	sc.vars[name] = n
	return n
}

func functionScopeOf(sc *scope) *scope {
	for sc.kind == blockScope && sc.parent != nil {
		sc = sc.parent
	}
	return sc
}

func (e *engine) declareKids(f *file, n int32, p place) {
	p = p.plain()
	f.t.Children(n, func(c int32) bool {
		if f.t.Nodes[c].Named {
			e.declare(f, c, p)
		}
		return true
	})
}

// declareKidsWith names the unnamed functions among the given children.
func (e *engine) declareKidsWith(f *file, n int32, p place, hinted []int32, hint string) {
	p = p.plain()
	f.t.Children(n, func(c int32) bool {
		if f.t.Nodes[c].Named {
			q := p
			if slices.Contains(hinted, c) {
				q.hint = hint
			}
			e.declare(f, c, q)
		}
		return true
	})
}

func (e *engine) enter(f *file, n int32, p place) place {
	sc := newScope(blockScope, p.sc)
	f.scopes[n] = sc
	p.sc, p.cls = sc, nil
	return p
}

func (e *engine) declare(f *file, n int32, p place) {
	r := f.rule(n)
	t := f.t
	switch r.Do {
	case "skip", "literal":
	case "function":
		e.declareFunction(f, n, r, p)
	case "macro":
		e.declareMacro(f, n, r, p)
	case "class", "namespace":
		e.declareClass(f, n, r, p)
	case "scope", "comprehension":
		e.declareKids(f, n, e.enter(f, n, p))
	case "var":
		e.declareVar(f, n, r, p)
	case "assign":
		to := r.To.One(t, n)
		if r.Declares && to >= 0 {
			e.declarePattern(f, to, p.sc, p)
		}
		hint := ""
		if to >= 0 {
			hint = e.lastName(f, to)
		}
		e.declareKidsWith(f, n, p, r.Value.All(t, n), hint)
	case "alias":
		hint := ""
		for _, to := range r.To.All(t, n) {
			if to, _ = e.unwrap(f, to); to >= 0 {
				hint = e.lastName(f, to)
				e.declarePattern(f, to, p.sc, p)
			}
		}
		e.declareKidsWith(f, n, p, append(r.Type.All(t, n), r.Value.All(t, n)...), hint)
	case "each":
		q := p
		if r.Text == "scope" {
			q = e.enter(f, n, p)
		}
		for _, to := range r.To.All(t, n) {
			e.declarePattern(f, to, q.sc, q)
		}
		e.declareKids(f, n, q)
	case "typeparam":
		if name := r.Name.One(t, n); name >= 0 {
			e.declareName(p.sc, t.Text(name))
		}
	case "import":
		e.declareImport(f, n, r, p)
	case "export":
		e.declareExport(f, n, r, p)
	case "global":
		for _, c := range r.Name.All(t, n) {
			if p.sc.outer == nil {
				p.sc.outer = map[string]bool{}
			}
			p.sc.outer[t.Text(c)] = true
		}
	case "decorated":
		for _, d := range r.Markers.All(t, n) {
			text := strings.TrimPrefix(t.Text(d), "@")
			text, _, _ = strings.Cut(text, "(")
			p.marks = append(p.marks, strings.TrimSpace(text))
		}
		def := r.Definition.One(t, n)
		t.Children(n, func(c int32) bool {
			if t.Nodes[c].Named {
				q := p.plain()
				if c == def {
					q = p
				}
				e.declare(f, c, q)
			}
			return true
		})
	case "pair", "keyword":
		hint := ""
		if k := r.Key.One(t, n); k >= 0 {
			hint, _ = e.literalKey(f, k)
			if strings.HasPrefix(hint, "#") {
				hint = ""
			}
		}
		e.declareKidsWith(f, n, p, r.Value.All(t, n), hint)
	case "call", "new", "element":
		if body := r.Body.One(t, n); body >= 0 && r.Do == "new" {
			e.declareAnonymousClass(f, n, r, p, body)
			return
		}
		args := r.Args.One(t, n)
		t.Children(n, func(c int32) bool {
			if t.Nodes[c].Named {
				if c == args {
					var all []int32
					t.Children(c, func(a int32) bool { all = append(all, a); return true })
					e.declareKidsWith(f, c, p, all, "<callback:"+shortCallee(withoutArguments(e.calleeText(f, n, r), ""))+">")
				} else {
					e.declare(f, c, p.plain())
				}
			}
			return true
		})
	case "value", "await", "spread":
		hint := p.hint
		var all []int32
		t.Children(n, func(a int32) bool { all = append(all, a); return true })
		e.declareKidsWith(f, n, p, all, hint)
	default:
		e.declareKids(f, n, p)
	}
}

var notName = regexp.MustCompile(`[^A-Za-z0-9_$.]+`)

// shortCallee turns a callee such as "this.app.get" into a stable part of an id.
func shortCallee(s string) string {
	parts := strings.Split(notName.ReplaceAllString(s, ""), ".")
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Trim(strings.Join(parts, "."), ".")
}

// lastName is the name that a target ends in: c for a.b.c.
func (e *engine) lastName(f *file, n int32) string {
	n, _ = e.unwrap(f, n)
	if n < 0 {
		return ""
	}
	switch r := f.rule(n); r.Do {
	case "name":
		return f.t.Text(n)
	case "member":
		if m := r.Name.One(f.t, n); m >= 0 {
			return cleanName(f.t.Text(m))
		}
	case "list":
		if r.Single {
			if k := e.kids(f, n); len(k) == 1 {
				return e.lastName(f, k[0])
			}
		}
	}
	return ""
}

func cleanName(s string) string {
	s = strings.Trim(s, "\"'`")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
}

func (e *engine) kids(f *file, n int32) []int32 {
	var out []int32
	f.t.Children(n, func(c int32) bool {
		if f.t.Nodes[c].Named && f.rule(c).Do != "skip" {
			out = append(out, c)
		}
		return true
	})
	return out
}

// unwrap follows declarators such as "*f(int)" to the declared name. fnNode is
// the declarator that makes it a function, or -1.
func (e *engine) unwrap(f *file, n int32) (name, fnNode int32) {
	fnNode = -1
	for n >= 0 {
		r := f.rule(n)
		if r.Do != "declarator" {
			return n, fnNode
		}
		fnNode = -1
		if r.Calls {
			fnNode = n
		}
		n = r.Name.One(f.t, n)
	}
	return n, fnNode
}

// splitName divides a possibly qualified name into qualifiers and last part.
func (e *engine) splitName(f *file, n int32) (path []string, last string) {
	for f.rule(n).Do == "member" {
		r := f.rule(n)
		if o := r.Object.One(f.t, n); o >= 0 {
			_, name := e.splitName(f, o)
			path = append(path, name)
		}
		m := r.Name.One(f.t, n)
		if m < 0 {
			break
		}
		n = m
	}
	if r := f.rule(n); r.Do == "generic" {
		if m := r.Name.One(f.t, n); m >= 0 {
			n = m
		}
	}
	return path, cleanName(f.t.Text(n))
}

func qualify(p place, name string) string {
	var parts []string
	if p.cls != nil {
		parts = append(parts, p.cls.qual)
	} else if s := spaceOf(p.sc); s != nil && p.fn.kind == "module" {
		parts = append(parts, s.qual)
	} else if p.fn != nil && p.fn.kind != "module" {
		parts = append(parts, p.fn.qual)
	}
	return strings.Join(append(parts, name), ".")
}

func spaceOf(sc *scope) *class {
	for ; sc != nil; sc = sc.parent {
		if sc.cls != nil {
			return sc.cls
		}
	}
	return nil
}

func (e *engine) declareFunction(f *file, n int32, r *pack.Rule, p place) {
	name := r.Name.One(f.t, n)
	fnNode := int32(-1)
	if name >= 0 {
		name, fnNode = e.unwrap(f, name)
	}
	e.makeFunction(f, n, name, fnNode, r, p, r.Body.One(f.t, n) >= 0)
}

// makeFunction creates the function at n. fnNode is the declarator that holds
// the parameters when n itself does not.
func (e *engine) makeFunction(f *file, n, nameNode, fnNode int32, r *pack.Rule, p place, hasBody bool) *function {
	t := f.t
	m := f.lang.Meaning
	var quals []string
	name := ""
	if nameNode >= 0 {
		quals, name = e.splitName(f, nameNode)
	}
	if r.Expression && name == "" {
		name = p.hint
	}
	if name == "" {
		name = "<anonymous>"
	}
	recv := ""
	recvNode := r.Receiver.One(t, n)
	if recvNode >= 0 {
		recv = e.typeName(f, recvNode)
		quals = []string{recv}
	}
	hidden := ""
	for _, mark := range p.marks {
		for _, h := range m.HiddenMarkers {
			if strings.HasSuffix(mark, h) {
				hidden = strings.TrimPrefix(h, ".")
			}
		}
	}
	qualName := name
	if hidden != "" {
		qualName += "." + hidden
	}
	kind := "function"
	if p.cls != nil {
		kind = "method"
	}
	fn := e.newFunction(f, n, name, qualify(p, strings.Join(append(slices.Clone(quals), qualName), ".")), kind)
	f.fns[n] = fn
	fn.parent = p.fn
	fn.hasBody = hasBody
	fn.lexicalThis = r.LexicalThis
	fn.typeAt = r.Type.One(t, n)
	fn.static = r.Static.One(t, n) >= 0
	fn.getter = r.Getter.One(t, n) >= 0
	fn.setter = r.Setter.One(t, n) >= 0
	for _, l := range r.Local.All(t, n) {
		fn.local = fn.local || t.Text(l) == "static"
	}
	for _, mark := range p.marks {
		fn.static = fn.static || slices.Contains(m.StaticMarkers, mark)
		for _, x := range m.SetterMarkers {
			fn.setter = fn.setter || strings.HasSuffix(mark, x)
		}
		fn.classMethod = fn.classMethod || slices.Contains(m.ClassMarkers, mark)
		fn.getter = fn.getter || slices.Contains(m.PropertyMarkers, mark)
	}
	fn.scope = newScope(functionScope, p.sc)
	fn.scope.fn = fn
	f.scopes[n] = fn.scope
	if recvNode >= 0 {
		for _, c := range e.kids(f, recvNode) {
			if x := f.rule(c).Name.One(t, c); x >= 0 && f.rule(c).Do == "param" {
				fn.recv = e.declareName(fn.scope, t.Text(x))
			}
		}
	}

	params := r.Params.All(t, n)
	if len(params) == 0 && fnNode >= 0 {
		params = f.rule(fnNode).Params.All(t, fnNode)
	}
	for _, x := range params {
		if d := f.rule(x).Do; d == "param" || d == "name" {
			e.declareParam(f, fn, x)
			continue
		}
		for _, c := range e.kids(f, x) {
			e.declareParam(f, fn, c)
		}
	}
	for _, p := range fn.params {
		e.flows[p.node].shared = true
	}
	if fn.typeAt >= 0 { // named results are variables
		for _, c := range e.kids(f, fn.typeAt) {
			if pr := f.rule(c); pr.Do == "param" {
				for _, x := range pr.Name.All(t, c) {
					e.declarePattern(f, x, fn.scope, place{})
				}
			}
		}
	}

	switch {
	case p.cls != nil && len(quals) == 0 && fn.setter:
		fn.cls = p.cls
		if p.cls.setters == nil {
			p.cls.setters = map[string]*function{}
		}
		p.cls.setters[name] = fn
	case hidden != "":
	case p.cls != nil && len(quals) == 0:
		fn.cls = p.cls
		key := name
		if r.Constructor || slices.Contains(m.Constructors, name) || slices.Contains(m.Constructors, "<class>") && name == p.cls.name {
			key, fn.kind = initName, "constructor"
		}
		p.cls.methods[key] = append(p.cls.methods[key], fn)
		f.lang.methods[key] = append(f.lang.methods[key], fn)
	case len(quals) > 0:
		e.attach = append(e.attach, attachment{fn, quals, p.sc, recv != ""})
	case r.Expression:
		if nameNode >= 0 { // visible to itself
			e.bindFunction(e.declareName(fn.scope, name), fn)
		}
	default:
		e.bindFunction(e.declareName(p.sc, name), fn)
	}

	q := place{sc: fn.scope, fn: fn}
	t.Children(n, func(c int32) bool {
		if t.Nodes[c].Named && c != nameNode {
			e.declare(f, c, q)
		}
		return true
	})
	return fn
}

func (e *engine) bindFunction(n nodeID, fn *function) {
	if n == 0 {
		return
	}
	e.add(n, e.value(value{k: vFunc, a: fn.index}))
	if fn.hasBody || e.flows[n].writes == 0 {
		e.flows[n].writes++
		e.flows[n].decl = true
	}
}

func (e *engine) declareParam(f *file, fn *function, n int32) {
	r := f.rule(n)
	t := f.t
	if r.Do == "name" {
		fn.params = append(fn.params, param{name: t.Text(n), node: e.declareName(fn.scope, t.Text(n)), at: n, pat: -1})
		return
	}
	if r.Do != "param" {
		e.declarePattern(f, n, fn.scope, place{})
		node := e.newShared()
		fn.params = append(fn.params, param{node: node, at: n, pat: n, rest: r.Do == "spread"})
		return
	}
	names := r.Name.All(t, n)
	rest := r.Rest.One(t, n) >= 0
	if len(names) == 0 {
		if r.Type != nil && t.Text(n) == "void" {
			return
		}
		fn.params = append(fn.params, param{node: e.newShared(), at: n, pat: -1, rest: rest})
		return
	}
	for _, x := range names {
		x, _ = e.unwrap(f, x)
		if x < 0 {
			fn.params = append(fn.params, param{node: e.newShared(), at: n, pat: -1, rest: rest})
			continue
		}
		xr := f.rule(x)
		switch {
		case xr.Do == "this":
		case xr.Do == "name":
			node := e.declareName(fn.scope, t.Text(x))
			if node == 0 {
				node = e.newNode()
			}
			fn.params = append(fn.params, param{name: t.Text(x), node: node, at: n, pat: -1, rest: rest})
			if r.Member != nil && r.Member.One(t, n) >= 0 && fn.cls != nil {
				fn.cls.declared[t.Text(x)] = true
			}
		default:
			e.declarePattern(f, x, fn.scope, place{})
			name := ""
			if xr.Do == "spread" {
				name = e.spreadName(f, x)
			}
			pr := param{name: name, node: e.newShared(), at: n, pat: x, rest: rest || xr.Do == "spread"}
			fn.params = append(fn.params, pr)
		}
	}
}

func (e *engine) spreadName(f *file, n int32) string {
	if k := e.kids(f, n); len(k) == 1 && f.rule(k[0]).Do == "name" {
		return f.t.Text(k[0])
	}
	return ""
}

func (e *engine) declarePattern(f *file, n int32, sc *scope, p place) {
	n, _ = e.unwrap(f, n)
	if n < 0 {
		return
	}
	r := f.rule(n)
	switch r.Do {
	case "name":
		name := f.t.Text(n)
		if !sc.outer[name] {
			e.declareName(sc, name)
		}
	case "assign":
		if to := r.To.One(f.t, n); to >= 0 {
			e.declarePattern(f, to, sc, p)
		}
	case "pair":
		if v := r.Value.One(f.t, n); v >= 0 {
			e.declarePattern(f, v, sc, p)
		}
	case "member", "index", "literal", "call", "this", "function":
	default:
		for _, c := range e.kids(f, n) {
			e.declarePattern(f, c, sc, p)
		}
	}
}

// varItem is one declared thing: "b = 2" in "int a, b = 2".
type varItem struct {
	node   int32
	names  []int32
	values []int32
	typ    int32
}

func (e *engine) varItems(f *file, n int32, r *pack.Rule) []varItem {
	t := f.t
	typ := r.Type.One(t, n)
	if r.Items == nil {
		return []varItem{{n, r.Name.All(t, n), r.Value.All(t, n), typ}}
	}
	var out []varItem
	for _, i := range r.Items.All(t, n) {
		ir := f.rule(i)
		it := varItem{node: i, names: []int32{i}, typ: typ}
		if ir.Do == "var" {
			it.names, it.values = ir.Name.All(t, i), ir.Value.All(t, i)
			if x := ir.Type.One(t, i); x >= 0 {
				it.typ = x
			}
		}
		out = append(out, it)
	}
	if len(out) == 0 && typ >= 0 {
		out = append(out, varItem{node: n, typ: typ})
	}
	return out
}

func (e *engine) declareVar(f *file, n int32, r *pack.Rule, p place) {
	t := f.t
	sc := p.sc
	if r.Hoist || p.hoist {
		sc = functionScopeOf(sc)
	}
	items := e.varItems(f, n, r)
	own := map[int32]bool{}
	for _, it := range items {
		hint := ""
		for _, x := range it.names {
			name, fnNode := e.unwrap(f, x)
			if name < 0 {
				continue
			}
			if fnNode >= 0 { // a function without its body
				if p.cls != nil {
					fn := e.makeFunction(f, x, name, fnNode, &pack.Rule{Do: "function"}, p, false)
					fn.typeAt = it.typ
					for _, l := range r.Local.All(t, n) {
						fn.static = fn.static || t.Text(l) == "static"
					}
				}
				continue
			}
			hint = e.lastName(f, name)
			e.declarePattern(f, name, sc, p)
			if f.rule(name).Do != "name" && f.rule(name).Do != "list" && p.cls != nil && len(it.names) == 1 {
				// A field name such as "#secret" or 'quoted' that is not an identifier.
				if key, ok := e.literalKey(f, name); ok && !strings.HasPrefix(key, "#") {
					hint = key
					e.declareName(sc, key)
				}
			}
		}
		if it.node != n {
			own[it.node] = true
			e.declareKidsWith(f, it.node, p, it.values, hint)
		} else {
			e.declareKidsWith(f, n, p, it.values, hint)
			return
		}
	}
	p = p.plain()
	t.Children(n, func(c int32) bool {
		if t.Nodes[c].Named && !own[c] {
			e.declare(f, c, p)
		}
		return true
	})
}

// typeName is the plain name of a type written as T, *T, T[X] or (r *T).
func (e *engine) typeName(f *file, n int32) string {
	r := f.rule(n)
	switch r.Do {
	case "name":
		return f.t.Text(n)
	case "member", "generic":
		_, last := e.splitName(f, n)
		return last
	case "param":
		if x := r.Type.One(f.t, n); x >= 0 {
			return e.typeName(f, x)
		}
		return ""
	}
	for _, c := range e.kids(f, n) {
		if s := e.typeName(f, c); s != "" {
			return s
		}
	}
	return ""
}

func (e *engine) declareClass(f *file, n int32, r *pack.Rule, p place) {
	t := f.t
	if r.Body.One(t, n) < 0 { // only a mention of the type
		e.declareKids(f, n, p)
		return
	}
	var quals []string
	name := p.hint
	if x := r.Name.One(t, n); x >= 0 {
		quals, name = e.splitName(f, x)
	}
	if name == "" && r.Do == "namespace" {
		e.declareKids(f, n, p)
		return
	}
	if name == "" {
		name = "<anonymous>"
	}
	qual := qualify(p, strings.Join(append(quals, name), "."))
	var c *class
	if r.Do == "namespace" {
		if c = f.lang.spaces[qual]; c == nil {
			c = e.newClass(f, name, qual)
			c.space = true
			f.lang.spaces[qual] = c
		}
	} else {
		c = e.newClass(f, name, qual)
	}
	c.iface = r.Interface || r.Abstract.One(t, n) >= 0
	f.classes[n] = c
	sc := newScope(classScope, p.sc)
	sc.cls = c
	if c.scope == nil {
		c.scope = sc
	}
	f.scopes[n] = sc
	if r.Name != nil || p.hint != "" {
		e.nameClass(f, p.sc, name, c, r.Text)
	}
	f.lang.classes[name] = append(f.lang.classes[name], c)
	q := place{sc: sc, fn: p.fn, cls: c}
	if c.space {
		// Names in a namespace behave like top-level names, except that they
		// are reached through it.
		q.cls = nil
	}
	e.declareKids(f, n, q)
}

func (e *engine) nameClass(f *file, sc *scope, name string, c *class, tag string) {
	key := name
	if tag != "" {
		key = tag + " " + name
	}
	n := e.declareName(sc, key)
	e.add(n, e.value(value{k: vClass, a: c.index}))
	if sc.kind == fileScope && e.mods != nil && c.f.lang.Modules.Unit == "package" {
		// Several folders can hold a class of this name, as tests often do.
		// Inside this file the name means this one.
		own := e.declareLocal(sc, key)
		e.add(own, e.value(value{k: vClass, a: c.index}))
		e.flows[own].writes, e.flows[own].decl = 1, true
	}
	e.flows[n].writes++
	e.flows[n].decl = true
	if sc.kind == fileScope {
		sc = sc.parent
	}
	if sc.classes[name] == nil {
		sc.classes[name] = c
	}
}

func (e *engine) declareAnonymousClass(f *file, n int32, r *pack.Rule, p place, body int32) {
	t := f.t
	base := ""
	if x := r.Type.One(t, n); x >= 0 {
		base = e.typeName(f, x)
	}
	name := "<anonymous:" + base + ">"
	c := e.newClass(f, name, qualify(p, name))
	f.classes[n] = c
	sc := newScope(classScope, p.sc)
	sc.cls, c.scope = c, sc
	f.scopes[n] = sc
	t.Children(n, func(k int32) bool {
		if t.Nodes[k].Named {
			if k == body {
				e.declareKids(f, k, place{sc: sc, fn: p.fn, cls: c})
			} else {
				e.declare(f, k, p.plain())
			}
		}
		return true
	})
}

func (e *engine) declareMacro(f *file, n int32, r *pack.Rule, p place) {
	x := r.Name.One(f.t, n)
	if x < 0 {
		return
	}
	name := f.t.Text(x)
	fn := e.newFunction(f, n, name, name, "macro")
	fn.hasBody, fn.parent = true, f.top
	fn.scope = newScope(functionScope, f.scope)
	fn.scope.fn = fn
	f.fns[n], f.scopes[n] = fn, fn.scope
	for _, c := range r.Params.All(f.t, n) {
		for _, k := range e.kids(f, c) {
			s := f.t.Text(k)
			fn.params = append(fn.params, param{name: s, node: e.declareName(fn.scope, s), at: k, pat: -1})
		}
	}
	e.bindFunction(e.declareName(f.scope, name), fn)
	if sub := f.subs[n]; sub != nil {
		sub.top = fn
		if b := macroBody(sub); b >= 0 {
			e.declareKids(sub, b, place{sc: fn.scope, fn: fn})
		}
	}
}

// macroBody finds the statements inside the wrapper function that made a macro
// body parseable.
func macroBody(sub *file) int32 {
	for n := range sub.t.Nodes {
		if r := sub.rule(int32(n)); r.Do == "function" {
			return r.Body.One(sub.t, int32(n))
		}
	}
	return -1
}

// attachMethods connects functions written outside their class to it.
func (e *engine) attachMethods() {
	for _, a := range e.attach {
		f := a.fn.f
		c := e.findClass(f, a.sc, a.path)
		if c == nil {
			// The class is not in the project. Keep the function reachable by name.
			f.lang.methods[a.fn.name] = append(f.lang.methods[a.fn.name], a.fn)
			a.fn.kind = "method"
			continue
		}
		if c.space {
			e.bindFunction(e.declareName(c.scope, a.fn.name), a.fn)
			a.fn.scope.attached = c
			continue
		}
		if a.fn.qual != c.qual+"."+a.fn.name {
			old := a.fn.qual
			a.fn.qual = c.qual + "." + a.fn.name
			e.renameInside(a.fn, old)
		}
		key := a.fn.name
		a.fn.cls, a.fn.kind = c, "method"
		if slices.Contains(f.lang.Meaning.Constructors, "<class>") && key == c.name {
			key, a.fn.kind = initName, "constructor"
		}
		if !a.method {
			a.fn.scope.attached = c
		}
		// The definition takes the place of its declaration in the class.
		ms := c.methods[key]
		at := slices.IndexFunc(ms, func(m *function) bool { return !m.hasBody && len(m.params) == len(a.fn.params) })
		if at >= 0 {
			a.fn.static = a.fn.static || ms[at].static
			ms[at] = a.fn
		} else {
			c.methods[key] = append(ms, a.fn)
		}
		f.lang.methods[key] = append(f.lang.methods[key], a.fn)
	}
}

// renameInside updates the functions nested in fn after its own name changed.
func (e *engine) renameInside(fn *function, old string) {
	for _, in := range e.fns[fn.index+1:] {
		for p := in.parent; p != nil; p = p.parent {
			if p == fn {
				in.qual = fn.qual + strings.TrimPrefix(in.qual, old)
				break
			}
		}
		if in.f != fn.f {
			break
		}
	}
}

func (e *engine) findClass(f *file, sc *scope, path []string) *class {
	l := f.lang
	descend := func(c *class) *class {
		for _, name := range path[1:] {
			if c.scope == nil || c.scope.classes[name] == nil {
				next := l.spaces[c.qual+"."+name]
				if next == nil {
					return nil
				}
				c = next
				continue
			}
			c = c.scope.classes[name]
		}
		return c
	}
	for s := sc; s != nil; s = s.parent {
		if c := s.classes[path[0]]; c != nil {
			if d := descend(c); d != nil {
				return d
			}
		}
	}
	// Declared in a header: prefer the candidate nearest to this file.
	var best *class
	bestShared := -1
	for _, c := range l.classes[path[len(path)-1]] {
		if l.Modules.Unit == "directory" && c.f.mod != f.mod {
			continue
		}
		if len(path) > 1 && !strings.HasSuffix("."+c.qual, "."+strings.Join(path, ".")) {
			continue
		}
		if n := shared(c.f.path, f.path); n > bestShared {
			best, bestShared = c, n
		}
	}
	return best
}

// linkGlobals collects names that other files can use without importing them.
func (e *engine) linkGlobals() {
	for _, l := range e.langs {
		if !l.Meaning.GlobalLinkage {
			continue
		}
		local := map[nodeID]bool{}
		for _, fn := range e.fns {
			if fn.local && fn.f.lang == l && fn.cls == nil {
				local[fn.f.scope.vars[fn.name]] = true
			}
		}
		for _, m := range l.order {
			for _, name := range sortedKeys(m.scope.vars) {
				if n := m.scope.vars[name]; !local[n] {
					l.globals[name] = append(l.globals[name], n)
				}
			}
		}
	}
}
