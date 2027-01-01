package engine

import (
	"slices"
	"strconv"
	"strings"

	"calltrail/internal/pack"
)

type nodeID int32 // 0 is "nothing": it never holds a value

type valueID int32

type valueKind uint8

const (
	vFunc   valueKind = iota + 1 // a function
	vBound                       // a method read from an object; b=1 if a subclass may supply it
	vClass                       // a class itself
	vInst                        // an object made from exactly this class
	vTyped                       // an object declared as this class; may be a subclass
	vSuper                       // the parent part of this class
	vObj                         // an object, list or container made in one place
	vModule                      // an imported module
	vExt                         // something outside the project, by name
	vLib                         // library method s of value a
	vProto                       // prototype object of a class
	vBindOf                      // f.bind
	vCallOf                      // f.call (b=0) or f.apply (b=1)
)

type value struct {
	k    valueKind
	a, b int32
	s    string
}

const (
	anyKey = "#any" // stored under a key that is not known
	allKey = "#all" // everything stored under any key
	// slotKey+"0" is the first item of a list or the first field of a struct.
	slotKey = "#slot"
)

type op uint8

const (
	opLoad    op = iota // to gets field s of the value
	opStore             // field s of the value gets node to
	opCall              // site is called on the value
	opTyped             // to gets "an object declared as" the value
	opInst              // to gets "a new" value
	opGeneric           // like opTyped, but to gets container x for outside types
	opMerge             // object x gets every field of the value
	opThis              // the function's this gets value x
	opKnown             // to gets the value if it is not outside the project
	opClass             // to gets the class of the value
	opSelf              // to gets the value if it is an object of a class
	opWrap              // to gets the value if it is code of the project
	opBase              // x is a class; the value is one of its parents
)

type constraint struct {
	op   op
	s    string
	to   nodeID
	x    int32
	site *site
	at   *access
}

// access is a place where a field is read; reading a property calls it.
type access struct {
	f    *file
	n    int32
	fn   *function
	site *site
}

type flow struct {
	vals                           []valueID
	set                            map[valueID]bool // built when vals grows
	pending                        []valueID
	succ                           []nodeID
	succSet                        map[nodeID]bool
	cons                           []constraint
	queued                         bool
	accept                         *typeFilter // what the declared type allows; nil = anything
	objects, funcs, classes, names int32       // how many of vals are containers, functions, classes or their objects, outside names
	fixed                          bool        // by a rule
	wide                           bool        // some were left out: see maxValues
	shared                         bool        // a parameter, result or field, which many places write
	writes                         int32
	decl                           bool    // its one write is a function or class declaration
	alias                          nodeID  // its one write is this node
	module                         *module // its one write is this module
	fallback                       nodeID  // used if nothing else arrives
}

type objField struct {
	owner valueID
	name  string
}

type objInfo struct {
	ext    string // library type, if known
	names  []string
	merged []valueID
}

type arg struct {
	node   nodeID
	name   string
	spread bool
}

type link struct {
	fn         *function
	confidence string
	reason     string
	rule       string
}

type site struct {
	f        *file
	n        int32
	fn       *function
	line     int
	col      int
	text     string
	callee   nodeID
	recv     nodeID
	prop     string
	bare     string // callee is this name and nothing in the project declares it
	args     []arg
	result   nodeID
	isNew    bool
	quiet    bool // report only if it reaches something
	links    []*link
	byFn     map[*function]*link
	flowed   map[int64]bool
	ext      []string
	builds   []*class
	fixed    string // id of the rule that gives the complete answer
	removed  []*removal
	tooMany  int
	seenLibs map[valueID]bool
	given    string     // how sure it is that code outside the project calls the arguments; "" = not given
	implicit string     // the method, when the source does not name it
	inner    bool       // made by callLibrary
	request  string     // the address it asks for
	made     [2]valueID // containers that library methods return here, made once
}

type removal struct {
	fn   *function
	rule string
}

// lateLoad is a read of obj.name that waits until all writes of name are known.
// Without any, it gives what was stored under a key that is not known, or the
// library method of that name.
type lateLoad struct {
	name, any, to nodeID
	lib           valueID
}

type deferral struct {
	v valueID
	c constraint
}

type solver struct {
	late          []lateLoad
	declaredTypes [][2]nodeID // variable, type
	wanted        map[operand]nodeID
	limit         int32 // see maxValues
	work          int
	step          int
	expand        bool // the methods being added come from a type
	flows         []flow
	values        []value
	valueIDs      map[value]valueID
	consts        map[valueID]nodeID
	fields        map[objField]nodeID
	objs          []objInfo
	queue         []nodeID
	sites         []*site
	ready         bool // class parents are known
	deferred      []deferral
	fallbacks     []nodeID
}

func (s *solver) init() {
	s.limit = maxValues
	s.wanted = map[operand]nodeID{}
	s.flows = make([]flow, 1, 1024)
	s.values = make([]value, 1, 1024)
	s.valueIDs = map[value]valueID{}
	s.consts = map[valueID]nodeID{}
	s.fields = map[objField]nodeID{}
}

func (s *solver) newNode() nodeID {
	s.flows = append(s.flows, flow{})
	return nodeID(len(s.flows) - 1)
}

// newShared makes a node for a parameter, a result or a field.
func (s *solver) newShared() nodeID {
	n := s.newNode()
	s.flows[n].shared = true
	return n
}

func (s *solver) value(v value) valueID {
	id, ok := s.valueIDs[v]
	if !ok {
		id = valueID(len(s.values))
		s.values = append(s.values, v)
		s.valueIDs[v] = id
	}
	return id
}

func (s *solver) constant(v valueID) nodeID {
	n, ok := s.consts[v]
	if !ok {
		n = s.newNode()
		s.consts[v] = n
		s.add(n, v)
		if k := s.values[v].k; k == vFunc || k == vClass {
			s.flows[n].writes, s.flows[n].decl = 1, true
		}
	}
	return n
}

// external is something outside the project that code refers to by name.
func (s *solver) external(name string) valueID { return s.value(value{k: vExt, s: name}) }

// Code outside the project is not analysed, so a long chain into it says
// nothing more than a short one. depth counts the steps from the first name;
// past the limit, or once it is passed around, the value is just "?". This also
// keeps x = x.next finite.
const (
	maxDepth    = 3
	resultDepth = 2 // f() may still be followed by one field
	unknown     = "?"
)

func (s *solver) externalField(of value, name string) valueID {
	if of.a >= maxDepth || of.s == unknown {
		return s.external(unknown)
	}
	return s.value(value{k: vExt, a: of.a + 1, s: of.s + "." + name})
}

func (s *solver) externalResult(name string) valueID {
	if strings.Contains(name, "()") || strings.HasPrefix(name, unknown) {
		return s.external(unknown)
	}
	return s.value(value{k: vExt, a: resultDepth, s: name + "()"})
}

func (s *solver) newObj(ext string) valueID {
	s.objs = append(s.objs, objInfo{ext: ext})
	return s.value(value{k: vObj, a: int32(len(s.objs) - 1)})
}

func (s *solver) add(n nodeID, v valueID) {
	if n == 0 {
		return
	}
	f := &s.flows[n]
	if f.fixed {
		return
	}
	if f.shared { // see external
		if x := &s.values[v]; x.k == vExt && x.a > 0 {
			v = s.external(unknown)
		}
	}
	if f.accept != nil {
		x := &s.values[v]
		if f.accept.primitive && (x.k != vExt || x.b != primitiveType) {
			return
		}
		if x.k == vInst || x.k == vTyped || x.k == vExt && !f.accept.primitive {
			s.addTyped(n, v, *x)
			return
		}
	}
	s.insert(n, v)
}

// maxValues limits how many functions, and how many nameless containers, one
// variable can hold, and with 64 times as many, objects of classes. Real variables hold a few. More means that unrelated data
// was merged on the way, and following all of it takes hours and finds nothing.
// The methods that a type allows are not limited: see expand.
//
// Huge projects get a lower limit after a fixed amount of work. Work is counted
// in steps and not in seconds, so the result is the same on every computer.
const maxValues = 64

var workSteps = []struct {
	after int
	limit int32
}{{12_000_000, 32}, {20_000_000, 16}, {40_000_000, 8}}

// maxNames is the same for names from outside the project. A variable that is
// not passed around can hold 8 times as many.
const maxNames = 8

func (s *solver) insert(n nodeID, v valueID) {
	s.work++
	if s.step < len(workSteps) && s.work > workSteps[s.step].after {
		s.limit = workSteps[s.step].limit
		s.step++
	}
	f := &s.flows[n]
	switch k := s.values[v].k; k {
	case vObj, vLib:
		if f.objects >= s.limit {
			f.wide = true
			return
		}
	case vInst, vTyped, vClass:
		if f.classes >= 64*s.limit {
			f.wide = true
			return
		}
	case vFunc, vBound:
		if f.funcs >= s.limit && !s.expand {
			f.wide = true
			return
		}
	case vExt:
		if f.names >= maxNames && (f.shared || f.names >= 8*maxNames) {
			v = s.external(unknown)
		}
	}
	if f.set != nil {
		if f.set[v] {
			return
		}
		f.set[v] = true
	} else if slices.Contains(f.vals, v) {
		return
	}
	switch s.values[v].k {
	case vObj, vLib:
		f.objects++
	case vInst, vTyped, vClass:
		f.classes++
	case vFunc, vBound:
		f.funcs++
	case vExt:
		f.names++
	}
	f.vals = append(f.vals, v)
	if f.set == nil && len(f.vals) > 24 {
		f.set = make(map[valueID]bool, 64)
		for _, x := range f.vals {
			f.set[x] = true
		}
	}
	f.pending = append(f.pending, v)
	if !f.queued {
		f.queued = true
		s.queue = append(s.queue, n)
	}
}

// fix gives a variable the value of from and ignores everything else.
func (s *solver) fix(n, from nodeID) {
	f := &s.flows[n]
	f.vals, f.pending, f.set = nil, nil, nil
	for _, v := range s.flows[from].vals {
		s.insert(n, v)
	}
	s.flows[n].fixed = true
}

// typeFilter is a declared type made of the project's own classes.
type typeFilter struct {
	classes []*class
	strict  bool // the compiler enforces it
	// The type is a number, a string or the like, so it holds no project code.
	primitive bool
	fits      map[int32]bool
}

// addTyped adds an object to a variable with a declared type. An object that
// cannot be there arrived because the analysis merged something, such as all
// elements of a list. An object of unknown class must be of the declared one.
func (s *solver) addTyped(n nodeID, v valueID, val value) {
	t := s.flows[n].accept
	if val.k != vExt {
		if !t.strict || t.fits[val.a] {
			s.insert(n, v)
			return
		}
		if val.k == vInst || !t.fits[-val.a-1] {
			return
		}
	}
	for _, c := range t.classes {
		s.insert(n, s.value(value{k: vTyped, a: c.index}))
	}
}

// primitiveType marks the outside name of a type as one that holds no project code.
const primitiveType = 1

var primitives = &typeFilter{primitive: true}

func (e *engine) isPrimitive(typ nodeID) bool {
	for _, v := range e.flows[typ].vals {
		if x := e.values[v]; x.k != vExt || x.b != primitiveType {
			return false
		}
	}
	return len(e.flows[typ].vals) > 0
}

// filterByType makes declared types limit what reaches a variable.
func (e *engine) filterByType() {
	made := map[string]*typeFilter{}
	for _, d := range e.declaredTypes {
		n, from := d[0], d[1]
		var classes []*class
		key := ""
		if e.isPrimitive(from) {
			e.flows[n].accept = primitives
			continue
		}
		for _, v := range e.flows[from].vals {
			if e.values[v].k != vTyped {
				classes = nil
				break
			}
			c := e.classes[e.values[v].a]
			classes = append(classes, c)
			key += strconv.Itoa(int(c.index)) + " "
		}
		if len(classes) == 0 {
			continue
		}
		t := made[key]
		if t == nil {
			t = &typeFilter{classes: classes, strict: true, fits: map[int32]bool{}}
			made[key] = t
			for _, c := range classes {
				t.strict = t.strict && c.f.lang.Meaning.StaticTypes && len(c.extBases) == 0
				t.fits[c.index] = true
				for _, d := range e.below(c) {
					t.fits[d.index] = true
				}
				// A variable of a parent type may hold one of these: -index-1.
				for _, a := range e.mro(c) {
					t.fits[-a.index-1] = true
				}
			}
			for _, c := range e.classes {
				if c.iface {
					t.fits[-c.index-1] = true
				}
			}
		}
		e.flows[n].accept = t
	}
}

// copy makes everything that reaches from also reach to.
func (s *solver) copy(from, to nodeID) {
	if from == 0 || to == 0 || from == to {
		return
	}
	f := &s.flows[from]
	if f.succSet != nil {
		if f.succSet[to] {
			return
		}
		f.succSet[to] = true
	} else if slices.Contains(f.succ, to) {
		return
	}
	f.succ = append(f.succ, to)
	if f.succSet == nil && len(f.succ) > 24 {
		f.succSet = make(map[nodeID]bool, 64)
		for _, x := range f.succ {
			f.succSet[x] = true
		}
	}
	for _, v := range slices.Clone(f.vals) {
		s.add(to, v)
	}
}

func (e *engine) on(n nodeID, c constraint) {
	if n == 0 {
		return
	}
	e.flows[n].cons = append(e.flows[n].cons, c)
	f := &e.flows[n]
	done := f.vals[:len(f.vals)-len(f.pending)] // pending ones will meet c later
	for _, v := range slices.Clone(done) {
		e.apply(v, c)
	}
}

func (e *engine) solve() {
	for i := 0; i < len(e.queue); i++ {
		n := e.queue[i]
		f := &e.flows[n]
		f.queued = false
		vals := f.pending
		f.pending = nil
		for _, to := range f.succ {
			for _, v := range vals {
				e.add(to, v)
			}
		}
		// Constraints added while these run see the values as already handled.
		for _, c := range slices.Clone(e.flows[n].cons) {
			for _, v := range vals {
				e.apply(v, c)
			}
		}
	}
	e.queue = e.queue[:0]
}

// run finds everything that reaches every call.
func (e *engine) run() {
	// Class parents can be imported or computed, so they need solving too.
	// Until they are known, wait with everything that asks about parents.
	for _, c := range e.classes {
		for _, b := range c.baseRefs {
			e.on(b, constraint{op: opBase, x: c.index})
		}
	}
	e.solve()
	e.ready = true
	e.filterByType()
	for i := 0; i < len(e.deferred); i++ {
		e.apply(e.deferred[i].v, e.deferred[i].c)
	}
	e.deferred = nil
	e.solve()
	e.loadLate()

	// A declared type matters only where no actual value was found.
	var empty []nodeID
	for _, n := range e.fallbacks {
		if len(e.flows[n].vals) == 0 {
			empty = append(empty, n)
		}
	}
	for _, n := range empty {
		e.copy(e.flows[n].fallback, n)
	}
	e.solve()
	e.loadLate()

	// Well-known library methods that call their arguments, on receivers that
	// nothing is known about.
	for _, s := range e.sites {
		if s.prop != "" && s.fixed == "" && len(e.flows[s.recv].vals) == 0 {
			if m, ok := s.f.lang.Library[s.prop]; ok && m.Calls != "" {
				e.callExternal(s, "?."+s.prop)
			}
		}
	}
	e.solve()
	e.loadLate()
	for _, s := range e.sites {
		if s.given != "" { // passes no values on, so it can wait until now
			for _, a := range s.args {
				for _, v := range e.flows[a.node].vals {
					e.callback(s, v, e.values[v], s.given, true)
				}
			}
		}
		e.matchByName(s)
	}
}

func (e *engine) loadLate() {
	for len(e.late) > 0 {
		all := e.late
		e.late = nil
		var missing []lateLoad
		for _, l := range all {
			if len(e.flows[l.name].vals) == 0 {
				missing = append(missing, l)
			}
		}
		for _, l := range missing {
			e.copy(l.any, l.to)
			if l.lib != 0 {
				e.add(l.to, l.lib)
			}
		}
		e.solve()
	}
}

// declareType limits what reaches n to what the type from allows.
func (e *engine) declareType(n, from nodeID) {
	if n != 0 && from != 0 {
		e.declaredTypes = append(e.declaredTypes, [2]nodeID{n, from})
	}
}

func (e *engine) setFallback(n, from nodeID) {
	e.declareType(n, from)
	if n != 0 && from != 0 && e.flows[n].fallback == 0 {
		e.flows[n].fallback = from
		e.fallbacks = append(e.fallbacks, n)
	}
}

func (e *engine) apply(v valueID, c constraint) {
	val := e.values[v]
	if !e.ready && c.op != opBase {
		switch val.k {
		case vInst, vTyped, vSuper, vProto:
			if c.op == opLoad || c.op == opStore || c.op == opCall {
				e.deferred = append(e.deferred, deferral{v, c})
				return
			}
		case vClass:
			if c.op == opCall || c.op == opLoad && !e.classes[val.a].space {
				e.deferred = append(e.deferred, deferral{v, c})
				return
			}
		}
	}
	switch c.op {
	case opLoad:
		e.loadField(v, val, c)
	case opStore:
		e.storeField(v, val, c.s, c.to)
		e.callSetter(v, val, c)
	case opCall:
		if c.site.fixed == "" {
			e.callValue(c.site, v, 0)
		}
	case opTyped, opInst, opGeneric:
		switch val.k {
		case vClass:
			k := vTyped
			if c.op == opInst {
				k = vInst
			}
			e.add(c.to, e.value(value{k: k, a: val.a}))
		case vExt:
			if c.op == opGeneric {
				e.add(c.to, valueID(c.x))
			} else if c.op == opTyped && slices.Contains(c.at.f.lang.Meaning.Primitives, val.s) {
				e.add(c.to, e.value(value{k: vExt, s: val.s, b: primitiveType}))
			} else {
				e.add(c.to, v)
			}
		case vTyped, vInst, vObj:
			e.add(c.to, v)
		}
	case opMerge:
		obj := valueID(c.x)
		if val.k == vObj || val.k == vModule {
			info := &e.objs[e.values[obj].a]
			info.merged = append(info.merged, v)
			for _, name := range slices.Clone(info.names) {
				e.on(e.constant(v), constraint{op: opLoad, s: name, to: e.field(obj, name)})
			}
		}
	case opKnown:
		if val.k != vExt {
			e.add(c.to, v)
		}
	case opClass:
		if val.k == vClass || val.k == vInst || val.k == vTyped {
			e.add(c.to, e.value(value{k: vClass, a: val.a}))
		}
	case opSelf:
		if val.k == vInst || val.k == vTyped {
			e.add(c.to, v)
		}
	case opWrap:
		if val.k == vFunc || val.k == vBound || val.k == vInst {
			e.add(c.to, v)
		}
	case opThis:
		if val.k == vFunc {
			e.add(e.fns[val.a].this, valueID(c.x))
		}
	case opBase:
		child := e.classes[c.x]
		switch val.k {
		case vClass, vTyped:
			e.addParent(child, e.classes[val.a])
		case vFunc:
			e.addParent(child, e.classOf(e.fns[val.a]))
		case vExt:
			child.extBases = append(child.extBases, val.s)
		case vObj:
			if x := e.objs[val.a].ext; x != "" {
				child.extBases = append(child.extBases, x)
			}
		}
	}
}

func (e *engine) addParent(child, parent *class) {
	if child != parent && !slices.Contains(child.bases, parent) {
		child.bases = append(child.bases, parent)
		parent.subs = append(parent.subs, child)
	}
}

// field is the node for a named field of an object, function or class.
func (e *engine) field(owner valueID, name string) nodeID {
	k := objField{owner, name}
	n, ok := e.fields[k]
	if !ok {
		n = e.newShared()
		e.fields[k] = n
		if v := e.values[owner]; v.k == vObj {
			info := &e.objs[v.a]
			info.names = append(info.names, name)
			for _, m := range slices.Clone(info.merged) {
				e.on(e.constant(m), constraint{op: opLoad, s: name, to: n})
			}
		}
	}
	return n
}

func (e *engine) member(c *class, name string) nodeID {
	n, ok := c.members[name]
	if !ok {
		n = e.newShared()
		c.members[name] = n
		if e.ready {
			for _, a := range e.mro(c)[1:] {
				if d := a.down[name]; d != 0 {
					e.copy(n, d)
				}
			}
		}
	}
	return n
}

// inSubclasses is a node that gets the field name of every class below c.
func (e *engine) inSubclasses(c *class, name string) nodeID {
	n := c.down[name]
	if n == 0 {
		n = e.newShared()
		if c.down == nil {
			c.down = map[string]nodeID{}
		}
		c.down[name] = n
		for _, d := range e.below(c) {
			if m, ok := d.members[name]; ok {
				e.copy(m, n)
			}
		}
	}
	return n
}

// overrides lists the methods called name that objects of the classes below c
// have. With inherited, that includes the ones they get from other parents.
func (e *engine) overrides(c *class, name string, inherited bool) []*function {
	if fns, ok := c.over[name]; ok {
		return fns
	}
	var out []*function
	seen := map[*function]bool{}
	for _, d := range e.below(c) {
		ms := d.methods[name]
		if len(ms) == 0 && inherited {
			for _, a := range e.mro(d) {
				if ms = a.methods[name]; len(ms) > 0 {
					break
				}
			}
		}
		for _, m := range ms {
			if m.hasBody && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	if c.over == nil {
		c.over = map[string][]*function{}
	}
	c.over[name] = out
	return out
}

// mro lists a class and its parents, nearest first.
func (e *engine) mro(c *class) []*class {
	if c.mroCache != nil {
		return c.mroCache
	}
	seen := map[*class]bool{}
	var out []*class
	var walk func(*class)
	walk = func(c *class) {
		if seen[c] {
			return
		}
		seen[c] = true
		out = append(out, c)
		for _, b := range c.bases {
			walk(b)
		}
	}
	walk(c)
	if e.ready {
		c.mroCache = out
	}
	return out
}

// below lists the classes whose objects can stand in for c, without c.
func (e *engine) below(c *class) []*class {
	if c.f.lang.Meaning.StructuralInterfaces {
		return e.implementers(c)
	}
	if c.implDone {
		return c.implOf
	}
	c.implDone = true
	seen := map[*class]bool{c: true}
	queue := []*class{c}
	for i := 0; i < len(queue); i++ {
		for _, s := range queue[i].subs {
			if !seen[s] {
				seen[s] = true
				queue = append(queue, s)
			}
		}
	}
	c.implOf = queue[1:]
	return c.implOf
}

// implementers finds the types that have every method of a Go-like interface.
func (e *engine) implementers(c *class) []*class {
	if !c.iface || c.implDone {
		return c.implOf
	}
	c.implDone = true
	need := map[string]bool{}
	rarest := ""
	methods := c.f.lang.methods
	for _, a := range e.mro(c) {
		for name := range a.methods {
			need[name] = true
			if rarest == "" || len(methods[name]) < len(methods[rarest]) || len(methods[name]) == len(methods[rarest]) && name < rarest {
				rarest = name
			}
		}
	}
	if rarest == "" {
		return nil
	}
	seen := map[*class]bool{}
	var consider func(k *class)
	consider = func(k *class) {
		if seen[k] {
			return
		}
		seen[k] = true
		if !k.iface {
			have := map[string]bool{}
			for _, a := range e.mro(k) {
				for name := range a.methods {
					have[name] = true
				}
			}
			ok := true
			for name := range need {
				ok = ok && have[name]
			}
			if ok {
				c.implOf = append(c.implOf, k)
			}
		}
		for _, s := range k.subs { // types that embed k have its methods too
			consider(s)
		}
	}
	for _, m := range methods[rarest] {
		if m.cls != nil {
			consider(m.cls)
		}
	}
	return c.implOf
}

func (e *engine) loadField(v valueID, val value, c constraint) {
	name, to := c.s, c.to
	switch val.k {
	case vModule:
		m := e.mods[val.a]
		if name == allKey {
			return
		}
		e.copy(e.exported(m, name), to)
		e.on(m.cjs, constraint{op: opLoad, s: name, to: to, at: c.at})
		if x, ok := e.library(c)[name]; ok && x.With == "self" { // import("x").then(...)
			e.late = append(e.late, lateLoad{name: to, to: to, lib: e.value(value{k: vLib, a: int32(v), s: name})})
		}
		if sub := e.submodule(m, name); sub != nil {
			e.add(to, e.value(value{k: vModule, a: sub.index}))
		}
	case vExt:
		if strings.HasPrefix(name, "#") {
			return
		}
		if c.at != nil && c.at.f.lang.Modules.Unit == "package" { // a.b.C written out in full
			if m := c.at.f.lang.mods[val.s]; m != nil {
				if n, ok := m.scope.vars[name]; ok {
					e.copy(n, to)
					return
				}
			}
		}
		e.add(to, e.externalField(val, name))
	case vClass:
		cls := e.classes[val.a]
		if name == allKey { // Box[int]
			e.add(to, v)
			return
		}
		if cls.space {
			e.copy(e.member(cls, name), to)
			if cls.f.lang.Meaning.TagNamespace {
				e.copy(e.member(cls, "struct "+name), to)
			}
			return
		}
		e.loadMember(v, cls, c, false, false)
	case vInst, vTyped:
		if name == allKey {
			return
		}
		e.loadMember(v, e.classes[val.a], c, true, val.k == vTyped)
	case vSuper:
		for _, b := range e.classes[val.a].bases {
			e.loadMember(v, b, c, true, false)
		}
		for _, x := range e.classes[val.a].extBases {
			e.add(to, e.externalField(value{s: x}, name))
		}
	case vObj:
		if c.x == 1 { // a method that syntax calls: its elements are not methods
			return
		}
		info := e.objs[val.a]
		if i, ok := strings.CutPrefix(name, slotKey); ok {
			name = "#" + i
		}
		e.copy(e.field(v, name), to)
		if name != allKey {
			if strings.HasPrefix(name, "#") {
				e.copy(e.field(v, anyKey), to)
			} else {
				e.late = append(e.late, lateLoad{name: e.field(v, name), any: e.field(v, anyKey), to: to})
			}
			if _, ok := e.library(c)[name]; ok {
				e.add(to, e.value(value{k: vLib, a: int32(v), s: name}))
			} else if info.ext != "" && !strings.HasPrefix(name, "#") {
				e.add(to, e.externalField(value{s: info.ext}, name))
			}
		}
	case vFunc, vBound:
		fn := e.fns[val.a]
		m := fn.f.lang.Meaning
		switch m.FunctionMethods[name] {
		case "call":
			e.add(to, e.value(value{k: vCallOf, a: int32(v)}))
			return
		case "apply":
			e.add(to, e.value(value{k: vCallOf, a: int32(v), b: 1}))
			return
		case "bind":
			e.add(to, e.value(value{k: vBindOf, a: int32(v)}))
			return
		}
		if name == allKey { // Map[int](x)
			e.add(to, v)
			return
		}
		if m.FunctionConstructors && name == "prototype" {
			e.add(to, e.value(value{k: vProto, a: e.classOf(fn).index}))
			return
		}
		e.copy(e.field(e.value(value{k: vFunc, a: val.a}), name), to)
		if m.FunctionObjects {
			e.add(to, v)
		}
	case vProto:
		e.loadMember(v, e.classes[val.a], c, true, false)
	}
}

func (e *engine) library(c constraint) map[string]pack.Model {
	if c.at == nil {
		return nil
	}
	return c.at.f.lang.Library
}

// loadMember reads a field or method of a class (instance false) or of an
// object of the class. With open, subclasses may override it.
func (e *engine) loadMember(v valueID, cls *class, c constraint, instance, open bool) {
	name, to := c.s, c.to
	if i, ok := strings.CutPrefix(name, slotKey); ok {
		if k, err := strconv.Atoi(i); err == nil && k < len(cls.fields) {
			e.copy(e.member(cls, cls.fields[k]), to)
		}
		return
	}
	e.expand = true
	defer func() { e.expand = false }()
	if m := cls.f.lang.Meaning; m.SelfParameter && slices.Contains(m.Constructors, name) {
		name = initName // super().__init__()
	}
	found := false
	give := func(m *function, below bool) {
		if m.getter && instance {
			if s := e.propertySite(c.at); s != nil {
				e.link(s, m, 0, "property", "")
			}
			e.copy(m.ret, to)
			return
		}
		if !instance && !m.classMethod {
			e.add(to, e.value(value{k: vFunc, a: m.index}))
			return
		}
		b := int32(0)
		if below {
			b = 1
		}
		e.add(to, e.value(value{k: vBound, a: m.index, b: b}))
	}
	external := []string{}
	declared, inherited := false, false
	for _, a := range e.mro(cls) {
		e.copy(e.member(a, name), to)
		declared = declared || a.declared[name]
		if ms := a.methods[name]; len(ms) > 0 && !found {
			found = true
			for _, m := range ms {
				give(m, false)
			}
		}
		external = append(external, a.extBases...)
	}
	if open {
		if !cls.iface {
			e.copy(e.inSubclasses(cls, name), to)
		}
		ms := e.overrides(cls, name, cls.iface || !found)
		for _, m := range ms {
			give(m, true)
		}
		inherited = len(ms) > 0
	}
	found = found || inherited
	if found || declared {
		return
	}
	if name == initName && len(external) == 0 { // the parent has no constructor
		e.add(to, e.value(value{k: vClass, a: cls.index}))
		return
	}
	if _, ok := e.library(c)[name]; ok && instance {
		e.add(to, e.value(value{k: vLib, a: int32(v), s: name}))
	}
	for _, x := range external {
		e.add(to, e.externalField(value{s: x}, name))
	}
}

func (e *engine) propertySite(a *access) *site {
	if a == nil {
		return nil
	}
	if a.site == nil {
		a.site = e.newSite(a.f, a.n, a.fn, a.f.t.Text(a.n))
		a.site.quiet = true
		a.site.result = e.newNode()
	}
	return a.site
}

func (e *engine) storeField(v valueID, val value, name string, from nodeID) {
	switch val.k {
	case vModule:
		if m := e.mods[val.a]; name != allKey && name != anyKey {
			n := e.exported(m, name)
			e.flows[n].writes++
			e.copy(from, n)
		}
	case vClass, vInst, vTyped, vProto, vSuper:
		cls := e.classes[val.a]
		if i, ok := strings.CutPrefix(name, "#"); ok { // {1, f} fills the first two fields
			k, err := strconv.Atoi(i)
			if err != nil || k >= len(cls.fields) {
				return
			}
			name = cls.fields[k]
		}
		e.copy(from, e.member(cls, name))
		if val.k == vProto {
			e.on(from, constraint{op: opThis, x: int32(e.value(value{k: vTyped, a: val.a}))})
		}
	case vFunc:
		e.copy(from, e.field(v, name))
	case vObj:
		e.copy(from, e.field(v, name))
		if name != allKey {
			e.copy(from, e.field(v, allKey))
		}
	}
}

// callSetter handles x.name = y where name is a property.
func (e *engine) callSetter(v valueID, val value, c constraint) {
	if c.at == nil || val.k != vInst && val.k != vTyped && val.k != vSuper {
		return
	}
	for _, a := range e.mro(e.classes[val.a]) {
		if m := a.setters[c.s]; m != nil {
			s := e.propertySite(c.at)
			if len(s.args) == 0 {
				s.args = []arg{{node: c.to}}
			}
			self := 0
			if m.f.lang.Meaning.SelfParameter {
				self = 1
			}
			e.link(s, m, self, "property", "")
			return
		}
	}
}

// classOf is the class that a JavaScript constructor function defines.
func (e *engine) classOf(fn *function) *class {
	if fn.asClass == nil {
		c := e.newClass(fn.f, fn.name, fn.qual)
		c.id = fn.id
		c.methods[initName] = []*function{fn}
		fn.asClass = c
		e.add(fn.this, e.value(value{k: vTyped, a: c.index}))
	}
	return fn.asClass
}

const initName = "<init>"

func (e *engine) callValue(s *site, v valueID, shift int) {
	val := e.values[v]
	switch val.k {
	case vFunc:
		fn := e.fns[val.a]
		if s.isNew && fn.f.lang.Meaning.FunctionConstructors {
			c := e.classOf(fn)
			e.link(s, fn, 0, "constructor", "")
			e.add(s.result, e.value(value{k: vInst, a: c.index}))
			return
		}
		e.link(s, fn, -shift, "value", "")
	case vBound:
		fn := e.fns[val.a]
		self := 0
		if fn.f.lang.Meaning.SelfParameter && !fn.static {
			self = 1
		}
		reason := "method"
		if val.b == 1 {
			reason = "override"
		}
		e.link(s, fn, self-shift, reason, "")
	case vClass:
		c := e.classes[val.a]
		if c.space {
			return
		}
		inst := e.value(value{k: vInst, a: val.a})
		e.add(s.result, inst)
		m := c.f.lang.Meaning
		if m.Conversions && !s.isNew { // T(x) is x seen as a T
			if len(s.args) > 0 {
				e.copy(s.args[0].node, e.member(c, "#value"))
				e.copy(s.args[0].node, s.result)
			}
			s.builds = append(s.builds, c)
			return
		}
		if !e.construct(s, c, "constructor") {
			s.builds = append(s.builds, c)
		}
	case vSuper:
		c := e.classes[val.a]
		for _, b := range c.bases {
			if !e.construct(s, b, "constructor") {
				s.builds = append(s.builds, b)
			}
		}
		for _, x := range c.extBases {
			e.callExternal(s, x)
		}
	case vInst, vTyped:
		c := e.classes[val.a]
		m := c.f.lang.Meaning
		if m.CallMethod != "" {
			e.loadMember(v, c, constraint{op: opLoad, s: m.CallMethod, to: s.callee}, true, val.k == vTyped)
		}
		if m.Conversions {
			e.copy(e.member(c, "#value"), s.callee)
		}
	case vExt:
		e.callExternal(s, val.s)
		if r := e.returnRules[val.s]; r != 0 {
			e.copy(r, s.result)
		}
	case vLib:
		e.callLibrary(s, val)
	case vBindOf:
		e.add(s.result, valueID(val.a))
	case vCallOf:
		if val.b == 1 {
			shift = 1 << 20 // the arguments are in an array; match none
		} else {
			shift++
		}
		e.callValue(s, valueID(val.a), shift)
	}
}

func (e *engine) construct(s *site, c *class, reason string) bool {
	for _, a := range e.mro(c) {
		if ms := a.methods[initName]; len(ms) > 0 {
			self := 0
			if c.f.lang.Meaning.SelfParameter {
				self = 1
			}
			for _, m := range ms {
				e.link(s, m, self, reason, "")
			}
			return true
		}
	}
	return false
}

// arity reports whether fn can take n arguments.
func arity(fn *function, n int) bool {
	for _, p := range fn.params {
		if p.rest {
			return n >= len(fn.params)-1
		}
	}
	return n == len(fn.params)
}

// overloads drops a method when a sibling with the same name fits the call and
// it does not.
func fits(s *site, fn *function) bool {
	if !fn.f.lang.Meaning.StrictArity || fn.cls == nil || arity(fn, len(s.args)) {
		return true
	}
	name := fn.name
	if fn.kind == "constructor" {
		name = initName
	}
	for _, m := range fn.cls.methods[name] {
		if arity(m, len(s.args)) {
			return false
		}
	}
	return true
}

var reasonRank = map[string]int{"rule": 0, "constructor": 1, "method": 2, "value": 3, "property": 4, "override": 5, "callback": 6, "name match": 7}

// link records that a call reaches fn and passes the arguments on. self is how
// many leading parameters the receiver fills.
func (e *engine) link(s *site, fn *function, self int, reason, rule string) *link {
	if rule == "" {
		if !fits(s, fn) {
			return nil
		}
		for _, r := range e.opt.Rules.Rules {
			if r.Remove != nil && r.Remove.ToMatches(fn.id) && r.Remove.AtSite(s.fn.id, s.text, s.line) {
				if !slices.ContainsFunc(s.removed, func(x *removal) bool { return x.fn == fn }) {
					s.removed = append(s.removed, &removal{fn, r.ID})
					r.Used++
				}
				return nil
			}
		}
	}
	l := s.byFn[fn]
	if l == nil {
		l = &link{fn: fn, reason: reason, rule: rule}
		if s.byFn == nil {
			s.byFn = map[*function]*link{}
		}
		s.byFn[fn] = l
		s.links = append(s.links, l)
	} else if reasonRank[reason] < reasonRank[l.reason] {
		l.reason, l.rule = reason, rule
	}
	key := int64(fn.index)<<24 | int64(self+1<<21)
	if s.flowed[key] || reason == "callback" || reason == "name match" {
		return l
	}
	if s.flowed == nil {
		s.flowed = map[int64]bool{}
	}
	s.flowed[key] = true
	e.copy(fn.ret, s.result)
	if fn.classMethod && s.recv != 0 && len(fn.params) > 0 { // cls is the class it is called on
		e.on(s.recv, constraint{op: opClass, to: fn.params[0].node})
	}
	pos := self
	for _, a := range s.args {
		if a.name != "" {
			known := false
			for _, p := range fn.params {
				if p.name == a.name && !p.rest {
					e.copy(a.node, p.node)
					known = true
				}
			}
			if last := len(fn.params) - 1; !known && last >= 0 && fn.params[last].rest { // **kwargs
				e.on(fn.params[last].node, constraint{op: opStore, s: a.name, to: a.node})
			}
			continue
		}
		if a.spread {
			for i := max(pos, 0); i < len(fn.params); i++ {
				e.passTo(fn.params[i], a.node)
			}
			continue
		}
		if pos >= 0 && len(fn.params) > 0 {
			if pos < len(fn.params) {
				e.passTo(fn.params[pos], a.node)
			} else if last := fn.params[len(fn.params)-1]; last.rest {
				e.passTo(last, a.node)
			}
		}
		pos++
	}
	return l
}

func (e *engine) passTo(p param, from nodeID) {
	if p.rest { // its node already holds the list
		e.on(p.node, constraint{op: opStore, s: anyKey, to: from})
		return
	}
	e.copy(from, p.node)
}

func (e *engine) callExternal(s *site, name string) {
	if name == unknown && s.prop != "" {
		name += "." + s.prop
	}
	if slices.Contains(s.ext, name) {
		return
	}
	s.ext = append(s.ext, name)
	short := name[strings.LastIndexByte(name, '.')+1:]
	how := "possible"
	if s.f.lang.Library[short].Calls != "" {
		how = "likely"
	}
	if first, _, _ := strings.Cut(name, "."); s.given != "likely" && !slices.Contains(s.f.lang.Meaning.NoCallbacks, first) {
		s.given = how
	}
	if m := s.f.lang.Library[short]; m.With == "arguments" && !s.inner {
		e.callWithArguments(s, m)
	}
	if len(s.args) > 0 && slices.Contains(s.f.lang.Meaning.InstanceFunctions, short) {
		e.on(s.args[0].node, constraint{op: opInst, to: s.result})
	}
	if len(s.args) > 0 && slices.Contains(s.f.lang.Meaning.Wrappers, name) {
		e.copy(s.args[0].node, s.result)
	}
	if s.isNew {
		e.add(s.result, e.external(name))
	} else {
		e.add(s.result, e.externalResult(name))
	}
}

// callback links functions that are handed to code outside the project, which
// is assumed to call them.
func (e *engine) callback(s *site, v valueID, val value, how string, deep bool) {
	switch val.k {
	case vFunc, vBound:
		if l := e.link(s, e.fns[val.a], 0, "callback", ""); l != nil && l.reason == "callback" && l.confidence != "likely" {
			l.confidence = how
		}
	case vBindOf:
		e.callback(s, valueID(val.a), e.values[val.a], how, false)
	case vObj:
		if deep { // an options object such as {success: f}
			for _, x := range e.flows[e.field(v, allKey)].vals {
				e.callback(s, x, e.values[x], "possible", false)
			}
		}
	}
}

// callWithArguments is for functions such as map(f, list): f gets the elements
// of the other arguments.
func (e *engine) callWithArguments(s *site, m pack.Model) {
	var elements []nodeID
	for _, a := range s.args {
		elements = append(elements, e.load(a.node, allKey, nil))
	}
	results := e.newNode()
	for i, a := range s.args {
		if m.Calls == "" || m.Calls == "first" && i > 0 {
			break
		}
		inner := &site{f: s.f, n: s.n, fn: s.fn, line: s.line, col: s.col, text: s.text, result: results, quiet: true, inner: true, callee: a.node}
		for j, x := range elements {
			if j != i {
				inner.args = append(inner.args, arg{node: x})
			}
		}
		e.on(a.node, constraint{op: opCall, site: inner})
	}
	switch m.Returns {
	case "list":
		out := e.madeAt(s, 0)
		e.copy(results, e.field(out, anyKey))
		e.copy(results, e.field(out, allKey))
		e.add(s.result, out)
	case "joined":
		out := e.madeAt(s, 0)
		for i, x := range elements {
			e.copy(x, e.field(out, anyKey))
			e.copy(x, e.field(out, allKey))
			if i > 0 {
				e.copy(s.args[i].node, e.field(out, anyKey))
				e.copy(s.args[i].node, e.field(out, allKey))
			}
		}
		e.add(s.result, out)
	case "results":
		e.copy(results, s.result)
	case "self":
		for _, a := range s.args {
			e.copy(a.node, s.result)
		}
	case "element":
		for _, x := range elements {
			e.copy(x, s.result)
		}
	}
}

func (e *engine) madeAt(s *site, i int) valueID {
	if s.made[i] == 0 {
		s.made[i] = e.newObj("")
	}
	return s.made[i]
}

// callLibrary applies the language file's description of a library method.
func (e *engine) callLibrary(s *site, val value) {
	recv := valueID(val.a)
	if s.seenLibs[recv] {
		return
	}
	if s.seenLibs == nil {
		s.seenLibs = map[valueID]bool{}
	}
	s.seenLibs[recv] = true
	m := s.f.lang.Library[val.s]
	self := e.constant(recv)
	elements := nodeID(0)
	if e.values[recv].k == vObj {
		elements = e.field(recv, allKey)
	}
	if name := "?." + val.s; !slices.Contains(s.ext, name) {
		s.ext = append(s.ext, name)
	}
	if m.Merges && e.values[recv].k == vObj {
		for _, a := range s.args {
			from := e.load(a.node, allKey, nil)
			e.copy(from, e.field(recv, anyKey))
			e.copy(from, elements)
		}
	}
	if m.Returns == "element" && m.Calls == "" && len(s.args) > 1 { // get(key, default)
		e.copy(s.args[len(s.args)-1].node, s.result)
	}
	if m.Stores && e.values[recv].k == vObj {
		for _, a := range s.args {
			e.copy(a.node, e.field(recv, anyKey))
			e.copy(a.node, elements)
		}
	}
	results := e.newNode()
	if m.Calls != "" && !s.inner { // or a method passed to itself would never end
		given := elements
		if m.With == "self" {
			given = self
		}
		for i, a := range s.args {
			if m.Calls == "first" && i > 0 {
				break
			}
			// A small call site of its own, so that the values passed are the
			// library's and not the arguments of the outer call.
			inner := &site{f: s.f, n: s.n, fn: s.fn, line: s.line, col: s.col, text: s.text, result: results, quiet: true, inner: true,
				args: []arg{{node: given}}, callee: a.node}
			e.on(a.node, constraint{op: opCall, site: inner})
			s.given = "likely"
		}
	}
	switch m.Returns {
	case "self":
		e.add(s.result, recv)
	case "element":
		e.copy(elements, s.result)
	case "results":
		e.copy(results, s.result)
		e.add(s.result, recv)
	case "list":
		out := e.madeAt(s, 0)
		e.copy(results, e.field(out, anyKey))
		e.copy(results, e.field(out, allKey))
		e.add(s.result, out)
	case "entries":
		out, pair := e.madeAt(s, 0), e.madeAt(s, 1)
		e.copy(elements, e.field(pair, "#1"))
		e.add(e.field(out, allKey), pair)
		e.add(e.field(out, anyKey), pair)
		e.add(s.result, out)
	}
}

// matchByName is the last resort for a method call on a receiver that nothing
// is known about: any method of that name. It adds links but passes no values,
// so one guess cannot lead to another.
func (e *engine) matchByName(s *site) {
	if s.prop == "" || s.fixed != "" || len(e.flows[s.recv].vals) > 0 || len(e.flows[s.callee].vals) > 0 {
		return
	}
	l := s.f.lang
	if _, ok := l.Library[s.prop]; ok { // find or on is rather a library's method
		return
	}
	var found []*function
	for _, m := range l.methods[s.prop] {
		if m.hasBody && (!l.Meaning.StrictArity || arity(m, len(s.args))) {
			found = append(found, m)
		}
	}
	if len(found) > l.Meaning.MaxNameMatches {
		s.tooMany = len(found)
		return
	}
	for _, m := range found {
		e.link(s, m, 0, "name match", "")
	}
}
