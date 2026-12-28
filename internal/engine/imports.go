package engine

import (
	"path"
	"strings"

	"calltrail/internal/pack"
)

func (e *engine) declareImport(f *file, n int32, r *pack.Rule, p place) {
	e.imports = append(e.imports, importRef{f, n, p.sc})
}

// exported is the node for a name that a module gives to its importers.
func (e *engine) exported(m *module, name string) nodeID {
	if n := e.declaredIn(m, name, nil); n != 0 {
		return n
	}
	n := e.newNode()
	m.exports[name] = n
	return n
}

// declaredIn is like exported but returns 0 for a name the module lacks.
func (e *engine) declaredIn(m *module, name string, seen map[*module]bool) nodeID {
	if n, ok := m.exports[name]; ok {
		return n
	}
	if !m.lang.Modules.Explicit {
		if n, ok := m.scope.vars[name]; ok {
			return n
		}
		if len(m.scope.wild) == 0 {
			return 0
		}
	}
	if seen[m] {
		return 0
	}
	if seen == nil {
		seen = map[*module]bool{}
	}
	seen[m] = true
	for _, s := range append(m.stars, m.scope.wild...) {
		if n := e.declaredIn(s, name, seen); n != 0 {
			return n
		}
	}
	return 0
}

// submodule finds folder/name for a package that is a folder.
func (e *engine) submodule(m *module, name string) *module {
	if m.lang.Modules.Resolve != "dotted" || len(m.files) > 0 && !m.isIndex() {
		return nil
	}
	return m.lang.fileModule(path.Join(m.dir, name))
}

func (m *module) isIndex() bool {
	for _, i := range m.lang.Modules.Index {
		if path.Base(m.key) == i {
			return true
		}
	}
	return false
}

func (e *engine) moduleNode(m *module) nodeID {
	return e.constant(e.value(value{k: vModule, a: m.index}))
}

// bindModule makes a name mean a whole module.
func (e *engine) bindModule(slot nodeID, m *module) {
	if slot == 0 {
		return
	}
	e.write(slot, e.moduleNode(m))
	if e.flows[slot].writes == 1 {
		e.flows[slot].module = m
	}
}

// require is the value of require("spec").
func (e *engine) require(f *file, spec string) nodeID {
	m := f.lang.resolve(f, spec)
	if m == nil {
		return e.extNode(spec)
	}
	return e.union(m.cjs, e.moduleNode(m))
}

func (e *engine) bindImport(im importRef) {
	f, t := im.f, im.f.t
	r := f.rule(im.n)
	l := f.lang
	name := func(n int32) string { return cleanName(t.Text(n)) }

	if r.Modules { // import a.b, c as d
		for _, it := range r.Items.All(t, im.n) {
			ir := f.rule(it)
			full, alias := it, int32(-1)
			if ir.Do == "alias" {
				full, alias = ir.Value.One(t, it), ir.To.One(t, it)
			}
			if full < 0 {
				continue
			}
			spec := name(full)
			m := l.resolve(f, spec)
			if alias >= 0 {
				e.bindSpec(e.declareLocal(im.sc, t.Text(alias)), m, spec)
				continue
			}
			// "import a.b" makes the name a; a.b is reached through it.
			first, _, _ := strings.Cut(spec, ".")
			top := m
			if first != spec {
				top = l.resolve(f, first)
			}
			e.bindSpec(e.declareLocal(im.sc, first), top, first)
		}
		return
	}

	src := r.Source.One(t, im.n)
	if src < 0 {
		return
	}
	spec := name(src)
	switch l.Modules.Resolve {
	case "include":
		spec = strings.Trim(spec, "<>")
		if m := l.resolve(f, spec); m != nil && im.sc.file != nil {
			im.sc.file.includes = append(im.sc.file.includes, m)
		}
		return
	case "package":
		e.importPackage(im, r, spec)
		return
	}
	m := l.resolve(f, spec)

	if l.Modules.Resolve == "go" {
		alias := r.Alias.One(t, im.n)
		switch {
		case r.Wildcard.One(t, im.n) >= 0:
			if m != nil {
				im.sc.wild = append(im.sc.wild, m)
			}
		case alias >= 0:
			e.bindSpec(e.declareLocal(im.sc, t.Text(alias)), m, spec)
		default:
			local := path.Base(spec)
			if m != nil {
				local = m.key[strings.LastIndexByte(m.key, ' ')+1:]
			} else if len(local) > 1 && local[0] == 'v' && strings.Trim(local[1:], "0123456789") == "" {
				local = path.Base(path.Dir(spec)) // example.com/yaml/v3 is package yaml
			}
			local, _, _ = strings.Cut(local, ".v")
			local = strings.TrimPrefix(local, "go-")
			e.bindSpec(e.declareLocal(im.sc, strings.ReplaceAll(local, "-", "")), m, spec)
		}
		return
	}

	if d := r.Default.One(t, im.n); d >= 0 {
		slot := e.declareLocal(im.sc, t.Text(d))
		if m == nil {
			e.write(slot, e.extNode(spec))
		} else {
			e.bindItem(slot, m, "default")
			e.copy(m.cjs, slot)
		}
	}
	if ns := r.Namespace.One(t, im.n); ns >= 0 {
		slot := e.declareLocal(im.sc, t.Text(ns))
		e.bindSpec(slot, m, spec)
		if m != nil {
			e.copy(m.cjs, slot)
		}
	}
	if r.Wildcard.One(t, im.n) >= 0 && m != nil {
		im.sc.wild = append(im.sc.wild, m)
	}
	for _, it := range r.Items.All(t, im.n) {
		item, alias := it, it
		if ir := f.rule(it); ir.Do == "alias" {
			item, alias = ir.Value.One(t, it), ir.To.One(t, it)
			if alias < 0 {
				alias = item
			}
		}
		if item < 0 {
			continue
		}
		slot := e.declareLocal(im.sc, t.Text(alias))
		if m == nil {
			e.write(slot, e.extNode(spec+"."+name(item)))
			continue
		}
		e.bindItem(slot, m, name(item))
	}
}

func (e *engine) bindSpec(slot nodeID, m *module, spec string) {
	if m != nil {
		e.bindModule(slot, m)
	} else {
		e.write(slot, e.extNode(spec))
	}
}

// bindItem makes a name mean one export of a module.
func (e *engine) bindItem(slot nodeID, m *module, item string) {
	if e.declaredIn(m, item, nil) == 0 {
		if sub := e.submodule(m, item); sub != nil {
			e.bindModule(slot, sub)
			return
		}
	}
	e.write(slot, e.exported(m, item))
	e.on(m.cjs, constraint{op: opLoad, s: item, to: slot})
}

// importPackage handles Java-like imports, which name a class or a member.
func (e *engine) importPackage(im importRef, r *pack.Rule, spec string) {
	l := im.f.lang
	t := im.f.t
	if r.Wildcard.One(t, im.n) >= 0 {
		if m := l.mods[spec]; m != nil {
			im.sc.wild = append(im.sc.wild, m)
		} else if c := e.classByPath(l, spec); c != nil { // import static a.B.*
			w := &module{lang: l, scope: &scope{vars: map[string]nodeID{}}, exports: map[string]nodeID{}}
			for _, name := range sortedKeys(c.methods) {
				if name != initName {
					w.exports[name] = e.load(e.constant(e.value(value{k: vClass, a: c.index})), name, &access{f: im.f, n: im.n, fn: im.f.top})
				}
			}
			for _, name := range c.fields {
				w.exports[name] = e.member(c, name)
			}
			im.sc.wild = append(im.sc.wild, w)
		}
		return
	}
	last := spec[strings.LastIndexByte(spec, '.')+1:]
	slot := e.declareLocal(im.sc, last)
	if c := e.classByPath(l, spec); c != nil {
		e.write(slot, e.constant(e.value(value{k: vClass, a: c.index})))
		return
	}
	if i := strings.LastIndexByte(spec, '.'); i > 0 {
		if c := e.classByPath(l, spec[:i]); c != nil {
			e.write(slot, e.load(e.constant(e.value(value{k: vClass, a: c.index})), last, &access{f: im.f, n: im.n, fn: im.f.top}))
			return
		}
	}
	e.write(slot, e.extNode(spec))
}

func (e *engine) classByPath(l *lang, spec string) *class {
	parts := strings.Split(spec, ".")
	for i := len(parts) - 1; i > 0; i-- {
		m := l.mods[strings.Join(parts[:i], ".")]
		if m == nil {
			continue
		}
		c := m.scope.classes[parts[i]]
		for _, p := range parts[i+1:] {
			if c == nil || c.scope == nil {
				return nil
			}
			c = c.scope.classes[p]
		}
		return c
	}
	return nil
}

// exportNames lists the names that a declaration creates.
func (e *engine) exportNames(f *file, n int32) []string {
	r := f.rule(n)
	var out []string
	add := func(x int32) {
		if s := e.patternNames(f, x); len(s) > 0 {
			out = append(out, s...)
		}
	}
	switch r.Do {
	case "function", "class", "namespace":
		if x := r.Name.One(f.t, n); x >= 0 {
			add(x)
		}
	case "var":
		for _, it := range e.varItems(f, n, r) {
			for _, x := range it.names {
				add(x)
			}
		}
	case "alias":
		for _, x := range r.To.All(f.t, n) {
			add(x)
		}
	default:
		for _, k := range e.kids(f, n) {
			out = append(out, e.exportNames(f, k)...)
		}
	}
	return out
}

func (e *engine) patternNames(f *file, n int32) []string {
	r := f.rule(n)
	switch r.Do {
	case "name":
		return []string{f.t.Text(n)}
	case "pair":
		if v := r.Value.One(f.t, n); v >= 0 {
			return e.patternNames(f, v)
		}
		return nil
	case "assign":
		if v := r.To.One(f.t, n); v >= 0 {
			return e.patternNames(f, v)
		}
		return nil
	}
	var out []string
	for _, k := range e.kids(f, n) {
		out = append(out, e.patternNames(f, k)...)
	}
	return out
}

func (e *engine) export(m *module, name string) {
	if _, ok := m.exports[name]; !ok {
		m.exports[name] = e.newNode()
	}
}

func (e *engine) declareExport(f *file, n int32, r *pack.Rule, p place) {
	t := f.t
	isDefault := r.Default.One(t, n) >= 0
	if isDefault {
		e.export(f.mod, "default")
	}
	if d := r.Definition.One(t, n); d >= 0 && !isDefault {
		for _, name := range e.exportNames(f, d) {
			e.export(f.mod, name)
		}
	}
	for _, it := range r.Items.All(t, n) {
		_, alias := e.exportItem(f, it)
		e.export(f.mod, alias)
	}
	if ns := r.Namespace.One(t, n); ns >= 0 {
		e.export(f.mod, cleanName(t.Text(ns)))
	} else if src := r.Source.One(t, n); src >= 0 && len(r.Items.All(t, n)) == 0 {
		if m := f.lang.resolve(f, cleanName(t.Text(src))); m != nil {
			f.mod.stars = append(f.mod.stars, m)
		}
	}
	e.declareKidsWith(f, n, p, append(r.Value.All(t, n), r.Definition.All(t, n)...), "default")
}

func (e *engine) exportItem(f *file, n int32) (name, alias string) {
	r := f.rule(n)
	if r.Do != "alias" {
		s := cleanName(f.t.Text(n))
		return s, s
	}
	if v := r.Value.One(f.t, n); v >= 0 {
		name = cleanName(f.t.Text(v))
	}
	alias = name
	if a := r.To.One(f.t, n); a >= 0 {
		alias = cleanName(f.t.Text(a))
	}
	return
}

func (e *engine) evalExport(c ctx, n int32, r *pack.Rule) {
	f, t, m := c.f, c.f.t, c.f.mod
	isDefault := r.Default.One(t, n) >= 0
	def, val := r.Definition.One(t, n), r.Value.One(t, n)
	if val >= 0 {
		v := e.eval(c, val)
		if isDefault {
			e.write(m.exports["default"], v)
		}
	}
	if def >= 0 {
		v := e.eval(c, def)
		for _, name := range e.exportNames(f, def) {
			slot, _ := e.slot(f.lang, c.sc, name, true)
			if isDefault {
				e.write(m.exports["default"], slot)
			} else {
				e.write(m.exports[name], slot)
			}
		}
		if isDefault && len(e.exportNames(f, def)) == 0 {
			e.write(m.exports["default"], v)
		}
	}
	from := (*module)(nil)
	spec := ""
	src := r.Source.One(t, n)
	if src >= 0 {
		spec = cleanName(t.Text(src))
		from = f.lang.resolve(f, spec)
	}
	for _, it := range r.Items.All(t, n) {
		name, alias := e.exportItem(f, it)
		slot := m.exports[alias]
		switch {
		case from != nil:
			e.bindItem(slot, from, name)
		case src >= 0:
			e.write(slot, e.extNode(spec+"."+name))
		default:
			v, _ := e.readName(c, name, true)
			e.write(slot, v)
		}
	}
	if ns := r.Namespace.One(t, n); ns >= 0 && src >= 0 {
		e.bindSpec(m.exports[cleanName(t.Text(ns))], from, spec)
	}
	e.evalAllBut(c, n, append(r.Items.All(t, n), def, val, src, r.Namespace.One(t, n))...)
}
