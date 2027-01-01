// Package engine builds the call graph.
//
// It works in the way the research tools do: every variable, parameter, field
// and return value is a node; assignments and calls are edges between nodes;
// and functions, classes and objects flow along the edges until nothing
// changes. What arrives at the callee of a call is what the call can reach.
//
// Everything runs in a fixed order and no step has a time limit, so the same
// files, language files and rules always give the same graph.
package engine

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"

	"calltrail/internal/graph"
	"calltrail/internal/pack"
	"calltrail/internal/rules"
	"calltrail/internal/syntax"
)

type Options struct {
	Files   fs.FS // the project
	Packs   []*pack.Pack
	Rules   *rules.File
	Tool    string
	Runtime *syntax.Runtime
}

// file is one source file, or a macro body inside one.
type file struct {
	path  string
	lang  *lang
	ps    *pack.Parser
	t     *syntax.Tree
	err   error
	mod   *module
	scope *scope
	top   *function

	// What declare found, by syntax node.
	scopes  map[int32]*scope
	fns     map[int32]*function
	classes map[int32]*class
	subs    map[int32]*file // macro bodies
	done    map[int32]bool  // functions and classes already evaluated

	includes []*module
	closure  []*module // every module included directly or not
	view     *view
}

func newFile(path string) *file {
	return &file{path: path, scopes: map[int32]*scope{}, fns: map[int32]*function{},
		classes: map[int32]*class{}, subs: map[int32]*file{}, done: map[int32]bool{}}
}

func (f *file) rule(n int32) *pack.Rule { return f.ps.RuleOf(f.t, n) }

type lang struct {
	*pack.Pack
	files   []*file
	mods    map[string]*module
	order   []*module
	byDir   map[string]*module
	globals map[string][]nodeID // names with global linkage
	merged  map[string]nodeID
	classes map[string][]*class
	methods map[string][]*function
	spaces  map[string]*class // namespaces by full name
	hidden  map[string]bool
	config  *projectConfig
}

// module is a set of files that share one top-level scope.
type module struct {
	key     string
	dir     string
	lang    *lang
	files   []*file
	scope   *scope
	exports map[string]nodeID
	names   []string // explicitly exported names, in source order
	stars   []*module
	cjs     nodeID // what module.exports was set to
	index   int32
}

type scopeKind uint8

const (
	blockScope scopeKind = iota
	functionScope
	classScope
	moduleScope
	fileScope
)

type scope struct {
	kind     scopeKind
	parent   *scope
	vars     map[string]nodeID
	classes  map[string]*class
	cls      *class
	attached *class    // class of a method that is written outside it
	fn       *function // set on the scope of a function
	outer    map[string]bool
	wild     []*module
	wildCls  []nodeID
	file     *file
}

type param struct {
	name string
	node nodeID
	rest bool
	at   int32 // syntax node
	pat  int32 // pattern to bind, or -1
}

type function struct {
	index       int32
	id          string
	name        string
	qual        string
	kind        string
	f           *file
	node        int32
	cls         *class
	parent      *function
	scope       *scope
	params      []param
	ret, this   nodeID
	recv        nodeID // the variable that names the receiver
	hasBody     bool
	getter      bool
	setter      bool
	static      bool
	classMethod bool
	lexicalThis bool
	local       bool
	typeAt      int32
	asClass     *class
	wrapped     []nodeID // what decorators returned for it
}

type class struct {
	index    int32
	id       string
	name     string
	qual     string
	f        *file
	iface    bool
	space    bool
	scope    *scope
	methods  map[string][]*function
	down     map[string]nodeID      // see inSubclasses
	over     map[string][]*function // see overrides
	setters  map[string]*function   // called by x.name = y
	members  map[string]nodeID
	declared map[string]bool
	fields   []string
	baseRefs []nodeID
	bases    []*class
	extBases []string
	subs     []*class
	mroCache []*class
	implOf   []*class
	implDone bool
}

type importRef struct {
	f  *file
	n  int32
	sc *scope
}

type attachment struct {
	fn     *function
	path   []string
	sc     *scope
	method bool
}

type engine struct {
	opt      Options
	langs    []*lang
	mods     []*module
	fns      []*function
	classes  []*class
	ids      map[string]int
	fnByID   map[string]*function
	clsByID  map[string]*class
	imports  []importRef
	attach   []attachment
	problems []graph.Problem

	returnRules map[string]nodeID // by outside function
	sitesOf     map[*file][]*site

	solver
}

// Scan reads a project and returns its call graph.
func Scan(ctx context.Context, opt Options) (*graph.Graph, error) {
	e := &engine{opt: opt, ids: map[string]int{}, fnByID: map[string]*function{}, clsByID: map[string]*class{}}
	e.solver.init()
	if err := e.loadFiles(ctx); err != nil {
		return nil, err
	}
	for _, l := range e.langs {
		for _, m := range l.order {
			for _, f := range m.files {
				e.declareFile(f)
			}
		}
	}
	e.attachMethods()
	e.assignIDs()
	e.linkGlobals()
	for _, im := range e.imports {
		e.bindImport(im)
	}
	for _, l := range e.langs {
		l.closeIncludes()
	}
	for _, l := range e.langs {
		for _, m := range l.order {
			for _, f := range m.files {
				e.evalFile(f)
			}
		}
	}
	if err := e.applyRules(); err != nil {
		return nil, err
	}
	e.run()
	entries := e.findEntries()
	g := e.report()
	g.Entries = entries
	return g, nil
}

// loadFiles finds, parses and groups the source files.
func (e *engine) loadFiles(ctx context.Context) error {
	found, err := e.discover()
	if err != nil {
		return err
	}
	for _, p := range e.opt.Packs {
		var files []*file
		for _, d := range found {
			if d.pack == p {
				files = append(files, newFile(d.path))
			}
		}
		if len(files) == 0 {
			continue
		}
		if err := p.Start(ctx, e.opt.Runtime); err != nil {
			return err
		}
		l := &lang{Pack: p, mods: map[string]*module{}, byDir: map[string]*module{}, globals: map[string][]nodeID{},
			merged: map[string]nodeID{}, classes: map[string][]*class{}, methods: map[string][]*function{},
			spaces: map[string]*class{}, hidden: map[string]bool{}}
		e.langs = append(e.langs, l)
		if err := e.parseAll(ctx, l, files); err != nil {
			return err
		}
		l.config = e.readConfig(l)
		for _, f := range l.files {
			e.group(f)
		}
		if p.Modules.Resolve == "dotted" {
			e.addFolders(l)
		}
	}
	return nil
}

func (e *engine) parseAll(ctx context.Context, l *lang, files []*file) error {
	workers := min(runtime.GOMAXPROCS(0), 8, len(files))
	jobs := make(chan *file)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			parsers := map[int]*syntax.Parser{}
			for f := range jobs {
				f.err = e.parse(ctx, l, f, parsers)
			}
			for _, p := range parsers {
				p.Close(ctx)
			}
		}()
	}
	for _, f := range files {
		jobs <- f
	}
	close(jobs)
	wg.Wait()
	for _, f := range files { // in path order, whatever order parsing finished in
		if f.err != nil {
			e.problem(f.path, "skipped: "+f.err.Error())
			continue
		}
		f.lang = l
		l.files = append(l.files, f)
		if n, line := syntaxErrors(f.t); n > 0 {
			e.problem(f.path, fmt.Sprintf("%d syntax error(s), first at line %d; calls near them may be missing", n, line))
		}
	}
	return ctx.Err()
}

func syntaxErrors(t *syntax.Tree) (n, line int) {
	for _, nd := range t.Nodes {
		if nd.Error {
			if n == 0 {
				line, _ = t.Position(nd.Start)
			}
			n++
		}
	}
	return
}

func (e *engine) parse(ctx context.Context, l *lang, f *file, parsers map[int]*syntax.Parser) error {
	src, err := e.readSource(f.path)
	if err != nil {
		return err
	}
	i := l.ParserFor(f.path)
	f.ps = l.Parser(i)
	run := func(src []byte) (*syntax.Tree, error) {
		p := parsers[i]
		if p == nil {
			var err error
			if p, err = f.ps.NewParser(ctx); err != nil {
				return nil, err
			}
			parsers[i] = p
		}
		t, err := p.Parse(ctx, src)
		if err != nil { // the parser may be broken now; use a fresh one next time
			p.Close(ctx)
			delete(parsers, i)
		}
		return t, err
	}
	if f.t, err = run(src); err != nil {
		return err
	}
	errors, _ := syntaxErrors(f.t)
	for _, re := range l.Fixes {
		if errors == 0 {
			break
		}
		if !re.Match(src) {
			continue
		}
		fixed := slices.Clone(src)
		for _, m := range re.FindAllIndex(src, -1) {
			for i := m[0]; i < m[1]; i++ { // same length, so positions stay right
				if fixed[i] != '\n' && fixed[i] != '\r' {
					fixed[i] = ' '
				}
			}
		}
		t, err := run(fixed)
		if err != nil {
			return err
		}
		if n, _ := syntaxErrors(t); n < errors {
			f.t, src, errors = t, fixed, n
		}
	}
	// Macro bodies are plain text to a parser. Parse them as statements.
	for n := range f.t.Nodes {
		n := int32(n)
		r := f.rule(n)
		if r.Do != "macro" {
			continue
		}
		body := r.Body.One(f.t, n)
		if body < 0 {
			continue
		}
		prefix, suffix, _ := strings.Cut(r.Text, "%")
		t, err := run([]byte(prefix + f.t.Text(body) + suffix))
		if err != nil {
			return err
		}
		t.Embed(f.t, int(f.t.Nodes[body].Start)-len(prefix))
		sub := newFile(f.path)
		sub.ps, sub.t, sub.lang = f.ps, t, l
		f.subs[n] = sub
	}
	return nil
}

func (e *engine) problem(file, msg string) {
	e.problems = append(e.problems, graph.Problem{File: file, Message: msg})
}

// group puts a file into its module.
func (e *engine) group(f *file) {
	l := f.lang
	dir := path.Dir(f.path)
	key := f.path
	pkg := ""
	if l.Modules.Unit != "file" {
		f.t.Children(0, func(c int32) bool {
			if r := f.rule(c); r.Do == "package" {
				if n := r.Name.One(f.t, c); n >= 0 {
					pkg = f.t.Text(n)
				}
				return false
			}
			return true
		})
		key = pkg
		if l.Modules.Unit == "directory" {
			key = dir + " " + pkg
		}
	}
	m := l.mods[key]
	if m == nil {
		m = e.newModule(l, key, dir)
		m.scope = &scope{kind: moduleScope, vars: map[string]nodeID{}, classes: map[string]*class{}}
		if l.Modules.Unit == "directory" && (l.byDir[dir] == nil || strings.HasSuffix(l.byDir[dir].key, "_test")) {
			l.byDir[dir] = m
		}
	}
	m.files = append(m.files, f)
	f.mod = m
	f.scope = m.scope
	if l.Modules.Unit != "file" {
		f.scope = &scope{kind: fileScope, parent: m.scope, vars: map[string]nodeID{}, classes: map[string]*class{}}
	}
	f.scope.file = f
	for _, n := range sortedSubs(f.subs) {
		f.subs[n].mod, f.subs[n].scope = m, f.scope
	}
}

func (e *engine) newModule(l *lang, key, dir string) *module {
	m := &module{key: key, dir: dir, lang: l, exports: map[string]nodeID{}, index: int32(len(e.mods))}
	m.cjs = e.newNode()
	e.mods = append(e.mods, m)
	l.mods[key] = m
	l.order = append(l.order, m)
	return m
}

func sortedSubs(m map[int32]*file) []int32 {
	var out []int32
	for k := range m {
		out = append(out, k)
	}
	sortInts(out)
	return out
}
