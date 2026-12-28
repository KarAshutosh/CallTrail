package engine

import (
	"slices"
	"strconv"
	"strings"

	"calltrail/internal/pack"
)

// The second pass turns code into flow edges and call sites.

type ctx struct {
	f    *file
	sc   *scope
	fn   *function
	this nodeID
}

func (e *engine) evalFile(f *file) {
	e.evalKids(ctx{f: f, sc: f.scope, fn: f.top}, 0)
}

func (e *engine) evalKids(c ctx, n int32) {
	c.f.t.Children(n, func(k int32) bool {
		if c.f.t.Nodes[k].Named {
			e.eval(c, k)
		}
		return true
	})
}

func (e *engine) evalAllBut(c ctx, n int32, done ...int32) {
	c.f.t.Children(n, func(k int32) bool {
		if c.f.t.Nodes[k].Named {
			for _, d := range done {
				if d == k {
					return true
				}
			}
			e.eval(c, k)
		}
		return true
	})
}

func (e *engine) load(from nodeID, name string, a *access) nodeID {
	to := e.newNode()
	e.on(from, constraint{op: opLoad, s: name, to: to, at: a})
	return to
}

func (e *engine) store(base nodeID, name string, from nodeID, a *access) {
	if from == 0 && a != nil {
		from = e.newNode() // a setter runs whatever the value is
	}
	if from != 0 {
		e.on(base, constraint{op: opStore, s: name, to: from, at: a})
	}
}

func (e *engine) union(ns ...nodeID) nodeID {
	var used []nodeID
	for _, n := range ns {
		if n != 0 {
			used = append(used, n)
		}
	}
	switch len(used) {
	case 0:
		return 0
	case 1:
		return used[0]
	}
	to := e.newNode()
	for _, n := range used {
		e.copy(n, to)
	}
	return to
}

func (e *engine) extNode(name string) nodeID { return e.constant(e.external(name)) }

// withoutArguments replaces what is in parentheses, as in f(a, b).then.
func withoutArguments(s, by string) string {
	var b strings.Builder
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '(':
			if depth == 0 {
				b.WriteString(s[start:i])
				start = i
			}
			depth++
		case ')':
			if depth--; depth == 0 {
				if i == start+1 {
					b.WriteString("()")
				} else {
					b.WriteString(by)
				}
				start = i + 1
			}
			if depth < 0 {
				return s // the text holds a string with a parenthesis
			}
		}
	}
	if depth != 0 {
		return s
	}
	return b.String() + s[start:]
}

func (e *engine) newSite(f *file, n int32, fn *function, text string) *site {
	line, col := f.t.Position(f.t.Nodes[n].Start)
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 60 { // the end of a long chain says more than its arguments
		text = withoutArguments(text, "(...)")
	}
	if r := []rune(text); len(r) > 120 {
		text = string(r[:117]) + "..."
	}
	s := &site{f: f, n: n, fn: fn, line: line, col: col, text: text}
	e.sites = append(e.sites, s)
	return s
}

// eval adds the effects of an expression or statement and returns the node
// that holds its value, or 0.
func (e *engine) eval(c ctx, n int32) nodeID {
	implicit := c.f.ps.Implicit[c.f.t.Nodes[n].Kind]
	if len(implicit) == 0 {
		v := e.evalNode(c, n)
		if len(e.wanted) > 0 {
			if _, ok := e.wanted[operand{c.f, n}]; ok {
				e.wanted[operand{c.f, n}] = v
			}
		}
		return v
	}
	// The parts are evaluated once, by evalNode. Note their values on the way.
	t := c.f.t
	var parts []operand
	note := func(s *pack.Sel) {
		if k := s.One(t, n); k >= 0 {
			e.wanted[operand{c.f, k}] = 0
			parts = append(parts, operand{c.f, k})
		}
	}
	for _, x := range implicit {
		note(x.On)
		note(x.With)
	}
	v := e.evalNode(c, n)
	if _, ok := e.wanted[operand{c.f, n}]; ok {
		defer func() { e.wanted[operand{c.f, n}] = v }()
	}
	for _, x := range implicit {
		on := x.On.One(t, n)
		if on < 0 || e.wanted[operand{c.f, on}] == 0 {
			continue
		}
		var args []arg
		if with := x.With.One(t, n); with >= 0 {
			w := e.wanted[operand{c.f, with}]
			if w == 0 {
				w = e.newNode()
			}
			args = []arg{{node: w}}
		}
		methods := x.Method(t, n)
		res := e.wanted[operand{c.f, on}]
		to := x.To.One(t, n)
		if to >= 0 {
			if sc := c.f.scopes[n]; sc != nil {
				c.sc = sc
			}
		}
		for _, m := range methods {
			res = e.callMethod(c, n, res, m, args)
			if to >= 0 && len(methods) > 1 { // an iterator may be a list or a generator
				e.bind(c, to, e.load(res, allKey, nil))
			}
		}
		if len(methods) == 0 {
			continue
		}
		if to >= 0 {
			e.bind(c, to, res)
		} else if x.Operator != nil {
			v = e.union(v, res)
		}
	}
	for _, p := range parts {
		delete(e.wanted, p)
	}
	return v
}

// operand is a node whose value an implicit call needs.
type operand struct {
	f *file
	n int32
}

// callMethod calls a method that the source code does not mention. The call is
// reported only if it reaches something.
func (e *engine) callMethod(c ctx, n int32, on nodeID, name string, args []arg) nodeID {
	s := e.newSite(c.f, n, c.fn, c.f.t.Text(n))
	s.quiet = true
	s.implicit = name
	s.args = args
	s.result = e.newNode()
	s.callee = e.newNode()
	e.on(on, constraint{op: opLoad, s: name, to: s.callee, x: 1})
	e.on(s.callee, constraint{op: opCall, site: s})
	return s.result
}

func (e *engine) evalNode(c ctx, n int32) nodeID {
	f, t := c.f, c.f.t
	r := f.rule(n)
	switch r.Do {
	case "skip", "import", "global", "package", "macro", "typeparam":
		switch r.Do {
		case "macro":
			if sub, fn := f.subs[n], f.fns[n]; sub != nil && fn != nil {
				if b := macroBody(sub); b >= 0 {
					e.evalKids(ctx{f: sub, sc: fn.scope, fn: fn}, b)
				}
			}
		case "typeparam":
			if x, typ := r.Name.One(t, n), r.Type.One(t, n); x >= 0 && typ >= 0 {
				e.copy(e.classRef(c, typ), e.declareName(c.sc, t.Text(x)))
			}
		}
	case "literal":
		e.evalKids(c, n) // code inside templates
		if r.Text != "" && r.Text != "number" {
			return e.extNode(r.Text)
		}
	case "name":
		return e.read(c, t.Text(n))
	case "this":
		return c.this
	case "super":
		if cls := e.classAround(c); cls != nil {
			return e.constant(e.value(value{k: vSuper, a: cls.index}))
		}
	case "member":
		callee, _, _ := e.evalMember(c, n, r)
		return callee
	case "methodref":
		obj, name := r.Object.One(t, n), r.Name.One(t, n)
		if obj < 0 {
			break
		}
		base := e.union(e.eval(c, obj))
		if e.flows[base].vals == nil && f.rule(obj).Do == "generic" {
			base = e.classRef(c, obj)
		}
		if name < 0 || name == obj { // Type::new
			return base
		}
		return e.load(base, t.Text(name), &access{f: f, n: n, fn: c.fn})
	case "index":
		return e.evalIndex(c, n, r)
	case "call", "new":
		return e.evalCall(c, n, r)
	case "element":
		return e.evalElement(c, n, r)
	case "function":
		return e.evalFunction(c, n, r)
	case "class", "namespace":
		return e.evalClass(c, n, r)
	case "decorated":
		return e.evalDecorated(c, n, r)
	case "var":
		e.evalVar(c, n, r)
	case "assign":
		return e.evalAssign(c, n, r)
	case "alias":
		e.evalAlias(c, n, r)
	case "each":
		e.evalEach(c, n, r)
	case "scope":
		if sc := f.scopes[n]; sc != nil {
			c.sc = sc
		}
		e.evalKids(c, n)
	case "comprehension":
		if sc := f.scopes[n]; sc != nil {
			c.sc = sc
		}
		body := r.Body.One(t, n)
		e.evalAllBut(c, n, body)
		out := e.newObj("")
		if body >= 0 {
			e.storeField(out, e.values[out], anyKey, e.union(e.eval(c, body)))
		}
		return e.constant(out)
	case "return", "yield":
		var all []nodeID
		for _, k := range e.kids(f, n) {
			all = append(all, e.eval(c, k))
		}
		v := e.union(all...)
		if v == 0 {
			break
		}
		if r.Do == "yield" {
			gen := e.newObj("")
			e.storeField(gen, e.values[gen], anyKey, v)
			v = e.constant(gen)
		}
		e.copy(v, c.fn.ret)
	case "list":
		return e.evalList(c, n, r)
	case "object":
		return e.evalObject(c, n)
	case "spread":
		var all []nodeID
		for _, k := range e.kids(f, n) {
			all = append(all, e.load(e.eval(c, k), allKey, &access{f: f, n: k, fn: c.fn}))
		}
		return e.union(all...)
	case "value", "await":
		var all []nodeID
		if r.Value != nil {
			vs := r.Value.All(t, n)
			for _, k := range vs {
				all = append(all, e.eval(c, k))
			}
			e.evalAllBut(c, n, append(vs, r.Type.All(t, n)...)...)
			if typ := r.Type.One(t, n); typ >= 0 { // a cast
				v := e.newNode()
				for _, x := range all {
					e.copy(x, v)
				}
				e.setFallback(v, e.evalType(c, typ))
				return v
			}
		} else {
			for _, k := range e.kids(f, n) {
				all = append(all, e.eval(c, k))
			}
		}
		v := e.union(all...)
		if r.Do == "await" && v != 0 {
			return e.union(v, e.load(v, allKey, &access{f: f, n: n, fn: c.fn}))
		}
		return v
	case "construct":
		typ, body := r.Type.One(t, n), r.Body.One(t, n)
		if typ < 0 {
			break
		}
		v := e.evalType(c, typ)
		if body >= 0 {
			e.initLiteral(c, body, v, false)
		}
		return v
	case "generic":
		if r.Args != nil {
			if x := r.Name.One(t, n); x >= 0 {
				return e.eval(c, x)
			}
		}
	case "container", "declarator", "param":
	case "export":
		e.evalExport(c, n, r)
	case "pair", "keyword":
		if v := r.Value.One(t, n); v >= 0 {
			return e.eval(c, v)
		}
	default:
		e.evalKids(c, n)
	}
	return 0
}

func (e *engine) classAround(c ctx) *class {
	for sc := c.sc; sc != nil; sc = sc.parent {
		if sc.attached != nil {
			return sc.attached
		}
		if sc.cls != nil && !sc.cls.space {
			return sc.cls
		}
	}
	return nil
}

// slot finds the variable called name. If it is a field that code may use
// without "this", cls is set and the node is 0.
func (e *engine) slot(l *lang, sc *scope, name string, typ bool) (n nodeID, cls *class) {
	implicit := l.Meaning.ImplicitThis
	crossed := false
	inClass := func(c *class) (nodeID, *class) {
		if c.space {
			if c.declared[name] {
				return e.member(c, name), nil
			}
			return 0, nil
		}
		if (implicit || typ || !crossed) && (c.declared[name] || len(c.methods[name]) > 0) {
			if implicit {
				return 0, c
			}
			return e.member(c, name), nil
		}
		return 0, nil
	}
	for s := sc; s != nil; s = s.parent {
		if s.kind == classScope {
			if n, c := inClass(s.cls); n != 0 || c != nil {
				return n, c
			}
		} else if n, ok := s.vars[name]; ok {
			return n, nil
		}
		if s.attached != nil {
			for a := s.attached.scope; a != nil && a.kind == classScope; a = a.parent {
				if n, c := inClass(a.cls); n != 0 || c != nil {
					return n, c
				}
			}
		}
		if s.kind == functionScope {
			crossed = true
		}
		for _, m := range s.wild {
			if n := e.declaredIn(m, name, nil); n != 0 {
				return n, nil
			}
		}
		if s.file != nil && s == s.file.scope {
			for _, m := range s.file.closure {
				if n, ok := m.scope.vars[name]; ok {
					return n, nil
				}
			}
		}
	}
	return 0, nil
}

// find is slot plus the places that need no import.
func (e *engine) find(c ctx, name string, typ bool) (nodeID, *class) {
	l := c.f.lang
	if n, cls := e.slot(c.f.lang, c.sc, name, typ); n != 0 || cls != nil {
		return n, cls
	}
	if l.Meaning.GlobalLinkage {
		if n := e.global(l, name); n != 0 {
			return n, nil
		}
	}
	return 0, nil
}

func (e *engine) global(l *lang, name string) nodeID {
	if n, ok := l.merged[name]; ok {
		return n
	}
	found := append([]nodeID(nil), l.globals[name]...)
	if len(found) == 0 { // reached through "using namespace"
		for _, m := range e.classes {
			if m.space && m.f.lang == l && m.declared[name] {
				found = append(found, e.member(m, name))
			}
		}
	}
	n := nodeID(0)
	if len(found) == 1 {
		n = found[0]
	} else if len(found) > 1 {
		n = e.newNode()
		for _, x := range found {
			e.copy(x, n)
		}
	}
	l.merged[name] = n
	return n
}

// read returns the node for a name used as a value.
func (e *engine) read(c ctx, name string) nodeID {
	n, _ := e.readName(c, name, false)
	return n
}

// readName also reports whether the project declares the name.
func (e *engine) readName(c ctx, name string, typ bool) (nodeID, bool) {
	return e.readAs(c, name, typ, false)
}

func (e *engine) readAs(c ctx, name string, typ, called bool) (nodeID, bool) {
	l := c.f.lang
	n, cls := e.find(c, name, typ)
	if cls != nil {
		return e.load(e.constant(e.value(value{k: vTyped, a: cls.index})), name, &access{f: c.f, n: 0, fn: c.fn}), true
	}
	if n != 0 {
		return n, true
	}
	if l.Meaning.TagNamespace {
		if n, _ := e.find(c, "struct "+name, true); n != 0 {
			return n, true
		}
	}
	mods := l.Modules
	if mods.ExportsVar != "" && name == mods.ExportsVar {
		return e.constant(e.value(value{k: vModule, a: c.f.mod.index})), true
	}
	if l.Meaning.ImplicitThis && !typ { // perhaps inherited
		out, inherited := e.newNode(), e.newNode()
		around := false
		for sc := c.sc; sc != nil; sc = sc.parent {
			k := sc.cls
			if sc.attached != nil {
				k = sc.attached
			}
			if k != nil && !k.space {
				around = true
				e.on(e.constant(e.value(value{k: vTyped, a: k.index})), constraint{op: opLoad, s: name, to: inherited,
					at: &access{f: c.f, n: 0, fn: c.fn}})
			}
		}
		if around {
			if called {
				e.copy(inherited, out)
			} else { // an unknown name is more likely a library class than an inherited field
				e.on(inherited, constraint{op: opKnown, to: out})
			}
			e.setFallback(out, e.extNode(name))
			return out, true
		}
	}
	return e.extNode(name), false
}

func (e *engine) evalMember(c ctx, n int32, r *pack.Rule) (v, recv nodeID, prop string) {
	t := c.f.t
	obj, name := r.Object.One(t, n), r.Name.One(t, n)
	if name < 0 {
		return e.eval(c, obj), 0, ""
	}
	if x := c.f.rule(name); x.Do == "generic" || x.Do == "member" && obj >= 0 {
		_, prop = e.splitName(c.f, name)
	} else {
		prop = cleanName(t.Text(name))
	}
	if obj < 0 { // ::name
		return e.read(c, prop), 0, ""
	}
	if m := c.f.lang.Modules; m.ModuleVar != "" && prop == m.ExportsVar && t.Text(obj) == m.ModuleVar {
		return e.union(e.constant(e.value(value{k: vModule, a: c.f.mod.index})), c.f.mod.cjs), 0, ""
	}
	recv = e.eval(c, obj)
	for c.f.rule(name).Do == "member" { // a::(b::c)
		nr := c.f.rule(name)
		o, m := nr.Object.One(t, name), nr.Name.One(t, name)
		if o < 0 || m < 0 {
			break
		}
		_, part := e.splitName(c.f, o)
		recv = e.load(recv, part, &access{f: c.f, n: name, fn: c.fn})
		name = m
	}
	if recv == 0 {
		recv = e.newNode()
	}
	return e.load(recv, prop, &access{f: c.f, n: n, fn: c.fn}), recv, prop
}

func (e *engine) evalIndex(c ctx, n int32, r *pack.Rule) nodeID {
	t := c.f.t
	obj, key := r.Object.One(t, n), r.Key.One(t, n)
	if obj < 0 {
		return 0
	}
	base := e.eval(c, obj)
	name := allKey
	if key >= 0 {
		e.eval(c, key)
		if k, ok := e.literalKey(c.f, key); ok && c.f.rule(key).Do == "literal" {
			name = k
		}
	}
	v := e.load(base, name, &access{f: c.f, n: n, fn: c.fn})
	if m := c.f.lang.Meaning.IndexGet; m != "" && base != 0 {
		var args []arg
		e.copy(e.callMethod(c, n, base, m, args), v)
	}
	if c.f.lang.Meaning.PointerIndex {
		e.on(base, constraint{op: opSelf, to: v})
		e.on(base, constraint{op: opWrap, to: v})
	}
	return v
}

// literalKey is the field that a key in source code names. ok is false for a
// key that is computed.
func (e *engine) literalKey(f *file, n int32) (string, bool) {
	r := f.rule(n)
	switch r.Do {
	case "name":
		return f.t.Text(n), true
	case "literal":
		s := f.t.Text(n)
		if r.Text == "number" {
			if i, err := strconv.Atoi(s); err == nil {
				return "#" + strconv.Itoa(i), true
			}
			return anyKey, false
		}
		return cleanName(s), true
	case "value", "list":
		if k := e.kids(f, n); len(k) == 1 {
			return e.literalKey(f, k[0])
		}
	}
	return anyKey, false
}

func (e *engine) calleeText(f *file, n int32, r *pack.Rule) string {
	t := f.t
	fn, obj, name := r.Function.One(t, n), r.Object.One(t, n), r.Name.One(t, n)
	switch {
	case fn >= 0:
		return t.Text(fn)
	case obj >= 0 && name >= 0:
		return t.Text(obj) + "." + t.Text(name)
	case name >= 0:
		return t.Text(name)
	}
	if x := r.Type.One(t, n); x >= 0 {
		return t.Text(x)
	}
	return ""
}

func (e *engine) evalArgs(c ctx, list int32) []arg {
	if list < 0 {
		return nil
	}
	var out []arg
	if d := c.f.rule(list).Do; d != "" && d != "list" { // a single argument without parentheses
		return []arg{{node: e.eval(c, list)}}
	}
	for _, k := range e.kids(c.f, list) {
		r := c.f.rule(k)
		a := arg{}
		switch r.Do {
		case "keyword":
			if x := r.Key.One(c.f.t, k); x >= 0 {
				a.name = c.f.t.Text(x)
			}
		case "spread":
			a.spread = true
		}
		a.node = e.eval(c, k)
		if a.node == 0 {
			a.node = e.newNode()
		}
		out = append(out, a)
	}
	return out
}

func (e *engine) evalCall(c ctx, n int32, r *pack.Rule) nodeID {
	f, t := c.f, c.f.t
	fnode, obj, name := r.Function.One(t, n), r.Object.One(t, n), r.Name.One(t, n)
	argList := r.Args.One(t, n)
	mods, mean := f.lang.Modules, f.lang.Meaning

	if fnode >= 0 && mods.ImportCall != "" && t.Text(fnode) == mods.ImportCall && argList >= 0 {
		if k := e.kids(f, argList); len(k) == 1 && f.rule(k[0]).Do == "literal" {
			spec := cleanName(t.Text(k[0]))
			if m := f.lang.resolve(f, spec); m != nil {
				return e.moduleNode(m)
			}
			return e.extNode(spec)
		}
	}
	if fnode >= 0 && mods.RequireCall != "" && t.Text(fnode) == mods.RequireCall && argList >= 0 {
		if k := e.kids(f, argList); len(k) == 1 && f.rule(k[0]).Do == "literal" {
			if _, declared := e.readName(c, mods.RequireCall, false); !declared {
				return e.require(f, cleanName(t.Text(k[0])))
			}
		}
	}
	if fnode >= 0 && mean.SuperCall != "" && t.Text(fnode) == mean.SuperCall {
		if cls := e.classAround(c); cls != nil {
			return e.constant(e.value(value{k: vSuper, a: cls.index}))
		}
	}

	at := n
	switch { // point at the name, not at the start of a long chain
	case name >= 0:
		at = name
	case fnode >= 0 && f.rule(fnode).Do == "member":
		if x := f.rule(fnode).Name.One(t, fnode); x >= 0 {
			at = x
		}
	}
	text := e.calleeText(f, n, r)
	s := e.newSite(f, at, c.fn, text)
	s.isNew = r.Do == "new"
	s.result = e.newNode()
	if s.isNew {
		s.text = "new " + s.text
	}

	typ := r.Type.One(t, n)
	s.quiet = fnode < 0 && typ >= 0 && !s.isNew // a conversion, unless it reaches a function
	switch {
	case obj >= 0 && name >= 0:
		s.prop = t.Text(name)
		s.recv = e.eval(c, obj)
		if s.recv == 0 {
			s.recv = e.newNode()
		}
		s.callee = e.load(s.recv, s.prop, &access{f: f, n: n, fn: c.fn})
	case fnode >= 0 || name >= 0 && r.Name != nil:
		x := fnode
		if x < 0 {
			x = name
		}
		xr := f.rule(x)
		if xr.Do == "generic" {
			if y := xr.Name.One(t, x); y >= 0 {
				x, xr = y, f.rule(y)
			}
		}
		switch xr.Do {
		case "member":
			s.callee, s.recv, s.prop = e.evalMember(c, x, xr)
		case "name":
			var declared bool
			s.callee, declared = e.readAs(c, t.Text(x), false, true)
			if !declared {
				s.bare = t.Text(x)
			}
		case "this": // another constructor of the same class
			if cls := e.classAround(c); cls != nil {
				s.callee = e.constant(e.value(value{k: vClass, a: cls.index}))
			}
		default:
			s.callee = e.eval(c, x)
			if s.callee == 0 && f.rule(x).Do == "" { // such as super in a grammar that hides it
				s.callee = e.newNode()
			}
		}
	case typ >= 0:
		s.callee = e.classRef(c, typ)
		if f.rule(typ).Do == "generic" {
			e.copy(e.evalType(c, typ), s.result)
		}
	}
	if s.callee == 0 {
		s.callee = e.newNode()
	}
	s.args = e.evalArgs(c, argList)
	if s.bare != "" && slices.Contains(mean.NewFunctions, s.bare) {
		if k := e.kids(f, argList); len(k) > 0 {
			e.copy(e.evalType(c, k[0]), s.result)
		}
	}
	e.evalAllBut(c, n, fnode, obj, name, argList, typ, r.Body.One(t, n))
	result := s.result
	if s.bare != "" && len(s.args) > 0 {
		if s.bare == mean.GetAttribute && len(s.args) > 1 {
			if k := e.kids(f, argList); len(k) > 1 && f.rule(k[1]).Do == "literal" {
				e.copy(e.load(s.args[0].node, cleanName(t.Text(k[1])), &access{f: f, n: n, fn: c.fn}), result)
			}
		}
		if m := mean.ArgumentMethods[s.bare]; m != "" {
			res := e.callMethod(c, n, s.args[0].node, m, s.args[1:])
			e.copy(res, result)
		}
	}
	if cls := f.classes[n]; cls != nil { // new Base() { ... }
		if typ >= 0 {
			cls.baseRefs = append(cls.baseRefs, e.classRef(c, typ))
		}
		k := c
		k.sc = f.scopes[n]
		k.this = e.constant(e.value(value{k: vTyped, a: cls.index}))
		e.evalKids(k, r.Body.One(t, n))
		result = e.constant(e.value(value{k: vInst, a: cls.index}))
	}
	e.on(s.callee, constraint{op: opCall, site: s})
	return result
}

// evalElement treats <Component a={b}/> as a call of Component({a: b}).
func (e *engine) evalElement(c ctx, n int32, r *pack.Rule) nodeID {
	f, t := c.f, c.f.t
	name := r.Name.One(t, n)
	if name < 0 {
		e.evalKids(c, n)
		return 0
	}
	text := t.Text(name)
	props := e.newObj("")
	attrs := r.Args.All(t, n)
	for _, a := range attrs {
		key := anyKey
		if k := r.Key.One(t, a); k >= 0 {
			key = t.Text(k)
		}
		var vals []nodeID
		for _, k := range e.kids(f, a) {
			if k != r.Key.One(t, a) {
				vals = append(vals, e.eval(c, k))
			}
		}
		if v := e.union(vals...); v != 0 {
			e.storeField(props, e.values[props], key, v)
		}
	}
	s := e.newSite(f, n, c.fn, "<"+text+">")
	s.result = e.newNode()
	s.args = []arg{{node: e.constant(props)}}
	if r.LowerSkip && text == strings.ToLower(text) && !strings.Contains(text, ".") {
		s.quiet = true
		s.callee = e.extNode(text)
	} else {
		s.callee = e.eval(c, name)
		if f.rule(name).Do == "name" {
			if _, declared := e.readName(c, text, false); !declared {
				s.bare = text
			}
		}
	}
	e.evalAllBut(c, n, append(attrs, name)...)
	e.on(s.callee, constraint{op: opCall, site: s})
	return s.result
}

func (e *engine) evalFunction(c ctx, n int32, r *pack.Rule) nodeID {
	f, t := c.f, c.f.t
	fn := f.fns[n]
	if fn == nil {
		return 0
	}
	self := e.constant(e.value(value{k: vFunc, a: fn.index}))
	if f.done[n] {
		return self
	}
	f.done[n] = true
	name, body := r.Name.One(t, n), r.Body.One(t, n)
	typ := r.Type.One(t, n)
	e.signature(c, fn)
	inner := ctx{f: f, sc: fn.scope, fn: fn, this: fn.this}
	if fn.lexicalThis {
		inner.this = c.this
	}
	done := append(r.Params.All(t, n), name, body, typ, r.Receiver.One(t, n))
	e.evalAllBut(inner, n, done...)
	if body >= 0 {
		v := e.eval(inner, body)
		if r.Expression && f.rule(body).Do != "scope" {
			e.copy(v, fn.ret)
		}
	}
	return self
}

// signature gives a function's receiver, parameters and result their declared types.
func (e *engine) signature(c ctx, fn *function) {
	f, t := fn.f, fn.f.t
	c.f, c.sc, c.fn = f, fn.scope, fn
	c.this = fn.this
	m := f.lang.Meaning
	if fn.cls != nil {
		self := e.value(value{k: vTyped, a: fn.cls.index})
		if fn.classMethod || fn.static {
			self = e.value(value{k: vClass, a: fn.cls.index})
		}
		e.add(fn.this, self)
		e.copy(fn.this, fn.recv)
		if m.SelfParameter && !fn.static && len(fn.params) > 0 {
			e.add(fn.params[0].node, self)
		}
	}
	for _, p := range fn.params {
		if p.rest {
			e.add(p.node, e.newObj(""))
		}
		r := f.rule(p.at)
		if r.Do == "param" {
			if x := r.Type.One(t, p.at); x >= 0 {
				if v := e.evalType(c, x); p.rest {
					e.store(p.node, anyKey, v, nil)
				} else {
					e.declareType(p.node, v)
					e.copy(v, p.node)
				}
			}
			if x := r.Default.One(t, p.at); x >= 0 {
				e.copy(e.eval(c, x), p.node)
			}
			if fn.cls != nil && r.Member != nil && r.Member.One(t, p.at) >= 0 && p.name != "" {
				e.copy(p.node, e.member(fn.cls, p.name))
			}
		}
		if p.pat >= 0 {
			e.bind(c, p.pat, p.node)
		}
	}
	if fn.typeAt >= 0 {
		v := e.evalType(c, fn.typeAt)
		if fn.hasBody {
			e.setFallback(fn.ret, v)
		} else {
			e.copy(v, fn.ret)
		}
		for _, k := range e.kids(f, fn.typeAt) {
			if r := f.rule(k); r.Do == "param" {
				if x := r.Type.One(t, k); x >= 0 {
					for _, y := range r.Name.All(t, k) {
						e.setFallback(fn.scope.vars[t.Text(y)], e.evalType(c, x))
					}
				}
			}
		}
	}
}

func (e *engine) evalClass(c ctx, n int32, r *pack.Rule) nodeID {
	f, t := c.f, c.f.t
	cls := f.classes[n]
	if cls == nil {
		if r.Body.One(t, n) >= 0 {
			e.evalKids(c, n)
		}
		return 0
	}
	self := e.constant(e.value(value{k: vClass, a: cls.index}))
	if f.done[n] {
		return self
	}
	f.done[n] = true
	bases := r.Bases.All(t, n)
	for _, b := range bases {
		if f.rule(b).Do != "keyword" {
			cls.baseRefs = append(cls.baseRefs, e.classRef(c, b))
		}
	}
	k := c
	k.sc = f.scopes[n]
	k.this = e.constant(e.value(value{k: vTyped, a: cls.index}))
	for _, x := range r.Params.All(t, n) { // record components
		for _, p := range e.kids(f, x) {
			pr := f.rule(p)
			if name, typ := pr.Name.One(t, p), pr.Type.One(t, p); name >= 0 && typ >= 0 {
				e.copy(e.evalType(k, typ), e.declareName(k.sc, t.Text(name)))
			}
		}
	}
	done := append(r.Params.All(t, n), r.Name.One(t, n))
	e.evalAllBut(k, n, append(done, bases...)...)
	return self
}

func (e *engine) evalDecorated(c ctx, n int32, r *pack.Rule) nodeID {
	f, t := c.f, c.f.t
	def := r.Definition.One(t, n)
	if def < 0 {
		e.evalKids(c, n)
		return 0
	}
	v := e.eval(c, def)
	m := f.lang.Meaning
	for _, d := range r.Markers.All(t, n) {
		text := strings.TrimPrefix(t.Text(d), "@")
		plain, _, _ := strings.Cut(text, "(")
		if hasMarker(plain, m.StaticMarkers) || hasMarker(plain, m.ClassMarkers) || hasMarker(plain, m.PropertyMarkers) || hasSuffix(plain, m.HiddenMarkers) {
			continue
		}
		for _, k := range e.kids(f, d) {
			callee := e.eval(c, k)
			if callee == 0 {
				continue
			}
			s := e.newSite(f, d, c.fn, "@"+plain)
			s.callee, s.result = callee, e.newNode()
			s.args = []arg{{node: v}}
			e.on(callee, constraint{op: opCall, site: s})
			if fn := f.fns[def]; fn != nil { // the name now means what the decorator returned
				slot := nodeID(0)
				if fn.cls != nil {
					slot = e.member(fn.cls, fn.name)
				} else {
					slot, _ = e.slot(c.f.lang, c.sc, fn.name, false)
				}
				e.on(s.result, constraint{op: opWrap, to: slot})
				fn.wrapped = append(fn.wrapped, s.result)
			}
		}
	}
	return v
}

func hasMarker(s string, all []string) bool {
	for _, x := range all {
		if s == x {
			return true
		}
	}
	return false
}

func hasSuffix(s string, all []string) bool {
	for _, x := range all {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

func (e *engine) evalVar(c ctx, n int32, r *pack.Rule) {
	f, t := c.f, c.f.t
	for _, it := range e.varItems(f, n, r) {
		typ := nodeID(0)
		if it.typ >= 0 {
			typ = e.evalType(c, it.typ)
		}
		if len(it.names) == 0 {
			if cls := f.classOfScope(c.sc); cls != nil && it.typ >= 0 && r.Name != nil { // embedded struct
				ref := e.classRef(c, it.typ)
				cls.baseRefs = append(cls.baseRefs, ref)
				e.copy(typ, e.member(cls, e.typeName(f, it.typ)))
			}
			for _, v := range it.values {
				e.eval(c, v)
			}
			continue
		}
		vals := it.values
		if len(vals) == 1 && f.rule(vals[0]).Do == "list" && f.rule(vals[0]).Single {
			if k := e.kids(f, vals[0]); len(k) == len(it.names) {
				vals = k
			}
		}
		if len(vals) == 1 && len(it.names) > 1 { // a, b := f()
			v := e.eval(c, vals[0])
			for i, x := range it.names {
				e.bind(c, x, e.load(v, "#"+strconv.Itoa(i), &access{f: f, n: x, fn: c.fn}))
			}
			continue
		}
		for i, x := range it.names {
			name, fnNode := e.unwrap(f, x)
			if name < 0 {
				continue
			}
			if fnNode >= 0 {
				if fn := f.fns[x]; fn != nil {
					e.signature(c, fn)
				}
				continue
			}
			v := nodeID(0)
			hasValue := i < len(vals)
			if hasValue {
				vr := f.rule(vals[i])
				switch {
				case vr.Do == "list" && vr.Text == "arguments": // Foo x(1);
					v = e.constructCall(c, it.typ, x, e.evalArgs(c, vals[i]), false)
				case vr.Do == "list" && typ != 0 && !vr.Single:
					e.initLiteral(c, vals[i], typ, e.isArray(f, x))
					v = typ
				default:
					v = e.eval(c, vals[i])
				}
			} else if f.lang.Meaning.ConstructOnDeclare && it.typ >= 0 && f.rule(x).Do == "name" {
				e.constructCall(c, it.typ, x, nil, true)
			}
			if r.Text == "enum" {
				if cls := f.classOfScope(c.sc); cls != nil {
					v = e.constant(e.value(value{k: vInst, a: cls.index}))
					if a := r.Args.One(t, n); a >= 0 {
						s := e.newSite(f, x, c.fn, "new "+cls.name)
						s.callee, s.result, s.isNew = e.constant(e.value(value{k: vClass, a: cls.index})), e.newNode(), true
						s.args = e.evalArgs(c, a)
						e.on(s.callee, constraint{op: opCall, site: s})
					}
				}
			}
			slot := e.bind(c, name, v)
			if typ != 0 && e.isFunctionPointer(f, x) { // its type is the function's result
				continue
			}
			if typ != 0 && slot != 0 {
				if hasValue && f.rule(it.typ).Do != "generic" && f.classOfScope(c.sc) == nil {
					e.setFallback(slot, typ)
				} else {
					e.copy(typ, slot)
				}
			}
		}
	}
	if r.Items == nil {
		e.evalAllBut(c, n, append(append(r.Name.All(t, n), r.Value.All(t, n)...), r.Type.One(t, n), r.Args.One(t, n))...)
	}
}

func (f *file) classOfScope(sc *scope) *class {
	if sc.kind == classScope && !sc.cls.space {
		return sc.cls
	}
	return nil
}

func (e *engine) isFunctionPointer(f *file, n int32) bool {
	for n >= 0 && f.rule(n).Do == "declarator" {
		if f.rule(n).Calls {
			return true
		}
		n = f.rule(n).Name.One(f.t, n)
	}
	return false
}

func (e *engine) isArray(f *file, n int32) bool {
	for n >= 0 && f.rule(n).Do == "declarator" {
		if f.rule(n).Text == "array" {
			return true
		}
		n = f.rule(n).Name.One(f.t, n)
	}
	return false
}

// constructCall is the constructor call hidden in a declaration.
func (e *engine) constructCall(c ctx, typ, at int32, args []arg, quiet bool) nodeID {
	if typ < 0 {
		return 0
	}
	s := e.newSite(c.f, at, c.fn, "new "+c.f.t.Text(typ))
	s.callee, s.result, s.args, s.isNew, s.quiet = e.classRef(c, typ), e.newNode(), args, true, quiet
	e.on(s.callee, constraint{op: opCall, site: s})
	return s.result
}

func (e *engine) evalAssign(c ctx, n int32, r *pack.Rule) nodeID {
	f, t := c.f, c.f.t
	to, val := r.To.One(t, n), r.Value.One(t, n)
	typ := r.Type.One(t, n)
	v := nodeID(0)
	if val >= 0 && to >= 0 {
		tr, vr := f.rule(to), f.rule(val)
		if tr.Do == "list" && vr.Do == "list" { // a, b = f, g
			tk, vk := e.kids(f, to), e.kids(f, val)
			if len(tk) == len(vk) {
				vs := make([]nodeID, len(vk))
				for i := range vk {
					vs[i] = e.eval(c, vk[i])
				}
				for i := range tk {
					e.bind(c, tk[i], vs[i])
				}
				return 0
			}
		}
	}
	if val >= 0 {
		v = e.eval(c, val)
	}
	if to >= 0 {
		slot := e.bind(c, to, v)
		if typ >= 0 && slot != 0 {
			e.copy(e.evalType(c, typ), slot)
		}
	}
	return v
}

// bind assigns src to a target: a name, a field, or a pattern of them.
func (e *engine) bind(c ctx, n int32, src nodeID) nodeID {
	f, t := c.f, c.f.t
	n, _ = e.unwrap(f, n)
	if n < 0 {
		return 0
	}
	r := f.rule(n)
	at := &access{f: f, n: n, fn: c.fn}
	switch r.Do {
	case "name":
		name := t.Text(n)
		slot, cls := e.slot(c.f.lang, c.sc, name, false)
		if cls != nil {
			slot = e.member(cls, name)
		}
		if slot == 0 && f.lang.Meaning.GlobalLinkage {
			slot = e.global(f.lang, name)
		}
		if slot != 0 {
			e.write(slot, src)
		}
		return slot
	case "member":
		obj, prop := r.Object.One(t, n), r.Name.One(t, n)
		if obj < 0 || prop < 0 {
			return 0
		}
		name := cleanName(t.Text(prop))
		if m := f.lang.Modules; m.ModuleVar != "" && name == m.ExportsVar && t.Text(obj) == m.ModuleVar {
			e.write(f.mod.cjs, src)
			return 0
		}
		e.store(e.eval(c, obj), name, src, &access{f: f, n: n, fn: c.fn})
	case "index":
		obj, key := r.Object.One(t, n), r.Key.One(t, n)
		if obj < 0 {
			return 0
		}
		name := anyKey
		if key >= 0 {
			e.eval(c, key)
			if k, ok := e.literalKey(f, key); ok && f.rule(key).Do == "literal" {
				name = k
			}
		}
		base := e.eval(c, obj)
		e.store(base, name, src, nil)
		if m := f.lang.Meaning.IndexSet; m != "" && base != 0 {
			value := src
			if value == 0 {
				value = e.newNode()
			}
			e.callMethod(c, n, base, m, []arg{{node: e.newNode()}, {node: value}})
		}
		if f.lang.Meaning.PointerIndex { // a[i] = x also makes x something a points to
			e.bind(c, obj, src)
		}
	case "assign":
		if v := r.Value.One(t, n); v >= 0 {
			src = e.union(src, e.eval(c, v))
		}
		if to := r.To.One(t, n); to >= 0 {
			return e.bind(c, to, src)
		}
	case "list":
		ks := e.kids(f, n)
		if r.Single && len(ks) == 1 {
			return e.bind(c, ks[0], src)
		}
		for i, k := range ks {
			if f.rule(k).Do == "spread" {
				e.bind(c, k, src)
			} else {
				e.bind(c, k, e.load(src, "#"+strconv.Itoa(i), at))
			}
		}
	case "object":
		for _, k := range e.kids(f, n) {
			kr := f.rule(k)
			switch kr.Do {
			case "spread":
				e.bind(c, k, src)
			case "pair":
				key, val := kr.Key.One(t, k), kr.Value.One(t, k)
				if key >= 0 && val >= 0 {
					name, ok := e.literalKey(f, key)
					if !ok {
						name = allKey
					}
					e.bind(c, val, e.load(src, name, at))
				}
			default:
				if name := e.patternName(f, k); name != "" {
					e.bind(c, k, e.load(src, name, at))
				}
			}
		}
	case "spread", "value", "param", "":
		for _, k := range e.kids(f, n) {
			e.bind(c, k, src)
		}
	default:
		if key, ok := e.literalKey(f, n); ok && c.sc.kind == classScope {
			slot := e.declareName(c.sc, key)
			e.write(slot, src)
			return slot
		}
	}
	return 0
}

func (e *engine) patternName(f *file, n int32) string {
	r := f.rule(n)
	if r.Do == "assign" {
		if n = r.To.One(f.t, n); n < 0 {
			return ""
		}
		r = f.rule(n)
	}
	if r.Do == "name" {
		return f.t.Text(n)
	}
	return ""
}

// write is an assignment to a variable. A variable with a single write that is
// a function or an import is as good as the function itself.
func (e *engine) write(slot, src nodeID) {
	fl := &e.flows[slot]
	fl.writes++
	fl.alias = 0
	if fl.writes == 1 {
		fl.alias = src
	}
	e.copy(src, slot)
}

// evalAlias handles names for types (typedef) and for values (with x as y).
func (e *engine) evalAlias(c ctx, n int32, r *pack.Rule) {
	f, t := c.f, c.f.t
	typ, val := r.Type.One(t, n), r.Value.One(t, n)
	v := nodeID(0)
	if typ >= 0 {
		if f.rule(typ).Do == "class" && f.classes[typ] != nil {
			v = e.evalClass(c, typ, f.rule(typ))
		} else {
			v = e.classRef(c, typ)
		}
	}
	if val >= 0 {
		v = e.union(v, e.eval(c, val))
	}
	for _, to := range r.To.All(t, n) {
		e.bind(c, to, v)
	}
	e.evalAllBut(c, n, append(r.To.All(t, n), typ, val)...)
}

func (e *engine) evalEach(c ctx, n int32, r *pack.Rule) {
	f, t := c.f, c.f.t
	val, typ := r.Value.One(t, n), r.Type.One(t, n)
	element := nodeID(0)
	if val >= 0 { // evaluated outside the loop's own scope
		element = e.load(e.eval(c, val), allKey, &access{f: f, n: val, fn: c.fn})
	}
	if sc := f.scopes[n]; sc != nil {
		c.sc = sc
	}
	if typ >= 0 {
		element = e.union(element, e.evalType(c, typ))
	}
	to := r.To.All(t, n)
	for _, x := range to {
		if ks := e.kids(f, x); r.Pairs && f.rule(x).Do == "list" && len(ks) == 2 {
			e.bind(c, ks[1], element)
			continue
		}
		e.bind(c, x, element)
	}
	e.evalAllBut(c, n, append(to, val, typ)...)
}

func (e *engine) evalList(c ctx, n int32, r *pack.Rule) nodeID {
	ks := e.kids(c.f, n)
	if r.Single && len(ks) == 1 {
		return e.eval(c, ks[0])
	}
	out := e.newObj("")
	for i, k := range ks {
		v := e.eval(c, k)
		if v == 0 {
			continue
		}
		key := "#" + strconv.Itoa(i)
		if i >= 32 || c.f.rule(k).Do == "spread" {
			key = anyKey
		}
		e.storeField(out, e.values[out], key, v)
	}
	return e.constant(out)
}

func (e *engine) evalObject(c ctx, n int32) nodeID {
	f, t := c.f, c.f.t
	out := e.newObj("")
	self := e.constant(out)
	put := func(key string, v nodeID) {
		if v != 0 {
			e.storeField(out, e.values[out], key, v)
		}
	}
	for _, k := range e.kids(f, n) {
		r := f.rule(k)
		switch r.Do {
		case "pair":
			key, val := r.Key.One(t, k), r.Value.One(t, k)
			if val < 0 {
				continue
			}
			name := anyKey
			if key >= 0 {
				name, _ = e.literalKey(f, key)
			}
			v := e.eval(c, val)
			put(name, v)
			if fn := f.fns[val]; fn != nil && !fn.lexicalThis {
				e.add(fn.this, out)
			}
		case "function":
			v := e.eval(c, k)
			if fn := f.fns[k]; fn != nil {
				put(fn.name, v)
				e.add(fn.this, out)
			}
		case "name":
			put(t.Text(k), e.eval(c, k))
		case "spread":
			for _, x := range e.kids(f, k) {
				e.on(e.eval(c, x), constraint{op: opMerge, x: int32(out)})
			}
		case "comprehension":
			e.eval(c, k)
		default:
			put(anyKey, e.eval(c, k))
		}
	}
	return self
}

// initLiteral fills an object of a declared type from {a, .b = c}. With array,
// each item is an object of that type.
func (e *engine) initLiteral(c ctx, n int32, dst nodeID, array bool) {
	f, t := c.f, c.f.t
	put := func(key string, v int32) {
		for f.rule(v).Do == "value" && f.rule(v).Value == nil {
			k := e.kids(f, v)
			if len(k) != 1 {
				break
			}
			v = k[0]
		}
		if r := f.rule(v); r.Do == "list" && !r.Single {
			if array {
				e.initLiteral(c, v, dst, false)
			} else {
				e.initLiteral(c, v, e.load(dst, strings.Replace(key, "#", slotKey, 1), &access{f: f, n: v, fn: c.fn}), false)
			}
			return
		}
		e.store(dst, key, e.eval(c, v), nil)
	}
	for i, k := range e.kids(f, n) {
		r := f.rule(k)
		if r.Do != "pair" {
			put("#"+strconv.Itoa(i), k)
			continue
		}
		key, val := r.Key.One(t, k), r.Value.One(t, k)
		if val < 0 {
			continue
		}
		name := anyKey
		if key >= 0 {
			name, _ = e.literalKey(f, key)
		}
		put(name, val)
	}
}

// classRef returns a node that holds the class a type names.
func (e *engine) classRef(c ctx, n int32) nodeID {
	f, t := c.f, c.f.t
	r := f.rule(n)
	switch r.Do {
	case "name":
		v, _ := e.readName(c, t.Text(n), true)
		return v
	case "class":
		if cls := f.classes[n]; cls != nil {
			return e.constant(e.value(value{k: vClass, a: cls.index}))
		}
		if x := r.Name.One(t, n); x >= 0 {
			if r.Text != "" && f.rule(x).Do == "name" {
				if v, _ := e.find(c, r.Text+" "+t.Text(x), true); v != 0 {
					return v
				}
			}
			return e.classRef(c, x)
		}
		return 0
	case "generic":
		if x := r.Name.One(t, n); x >= 0 {
			return e.classRef(c, x)
		}
		return 0
	case "member":
		v, _, _ := e.evalMember(c, n, r)
		return v
	case "value", "", "container":
		if ks := e.kids(f, n); len(ks) == 1 {
			return e.classRef(c, ks[0])
		}
		return 0
	case "literal":
		return e.extNode(t.Text(n))
	}
	return e.eval(c, n)
}

// genericType is evalType for List<T>. base is the generic class, if the caller
// has already found it.
func (e *engine) genericType(c ctx, n int32, base nodeID) nodeID {
	f, t := c.f, c.f.t
	r := f.rule(n)
	x, args := r.Name.One(t, n), r.Args.All(t, n)
	if r.Do == "index" {
		x, args = r.Object.One(t, n), r.Key.All(t, n)
	}
	if x < 0 {
		return 0
	}
	var types []nodeID
	for _, a := range args {
		ks := []int32{a}
		if d := f.rule(a).Do; d == "" || d == "list" {
			ks = e.kids(f, a)
		}
		for _, k := range ks {
			types = append(types, e.evalType(c, k))
		}
	}
	_, name := e.splitName(f, x)
	if hasMarker(name, f.lang.Meaning.TransparentTypes) {
		return e.union(types...)
	}
	out := e.newObj(name)
	for i, v := range types {
		if v != 0 {
			e.storeField(out, e.values[out], "#"+strconv.Itoa(i), v)
			e.copy(v, e.field(out, anyKey))
		}
	}
	if base == 0 {
		base = e.classRef(c, x)
	}
	to := e.newNode()
	e.on(base, constraint{op: opGeneric, to: to, x: int32(out)})
	return to
}

// evalType returns a node that holds "an object declared as" the type.
func (e *engine) evalType(c ctx, n int32) nodeID {
	f, t := c.f, c.f.t
	r := f.rule(n)
	typed := func(v nodeID) nodeID {
		if v == 0 {
			return 0
		}
		to := e.newNode()
		e.on(v, constraint{op: opTyped, to: to, at: &access{f: f}})
		return to
	}
	switch r.Do {
	case "name":
		return typed(e.classRef(c, n))
	case "member":
		last := n
		for last >= 0 && f.rule(last).Do == "member" {
			last = f.rule(last).Name.One(t, last)
		}
		if last < 0 || f.rule(last).Do != "generic" {
			return typed(e.classRef(c, n))
		}
		return e.genericType(c, last, e.classRef(c, n))
	case "class":
		if f.classes[n] != nil {
			e.evalClass(c, n, r)
		}
		return typed(e.classRef(c, n))
	case "literal":
		if r.Text == "string" { // a type written as a string
			name := cleanName(t.Text(n))
			if v, declared := e.readName(c, name, true); declared {
				return typed(v)
			}
			return 0
		}
		return typed(e.extNode(t.Text(n)))
	case "generic", "index":
		return e.genericType(c, n, 0)
	case "container":
		out := e.newObj("")
		for _, k := range r.Value.All(t, n) {
			if v := e.evalType(c, k); v != 0 {
				e.storeField(out, e.values[out], anyKey, v)
			}
		}
		return e.constant(out)
	case "value", "", "declarator", "list":
		ks := e.kids(f, n)
		var all []nodeID
		tuple := false
		for _, k := range ks {
			if x := f.rule(k); x.Do == "param" {
				tuple = tuple || len(ks) > 1
				if y := x.Type.One(t, k); y >= 0 {
					all = append(all, e.evalType(c, y))
				} else {
					all = append(all, 0)
				}
				continue
			}
			all = append(all, e.evalType(c, k))
		}
		if tuple {
			out := e.newObj("")
			for i, v := range all {
				if v != 0 {
					e.storeField(out, e.values[out], "#"+strconv.Itoa(i), v)
				}
			}
			return e.constant(out)
		}
		return e.union(all...)
	}
	return 0
}
