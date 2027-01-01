// Package pack loads language files. A language file teaches calltrail one
// language: a parser plus a description of what the parser's nodes mean.
package pack

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"calltrail/internal/syntax"

	"gopkg.in/yaml.v3"
)

const (
	Extension  = ".calltrail"
	definition = "language.yaml"
	maxFile    = 64 << 20
)

// Definition is the content of language.yaml. LANGUAGES.md documents it.
type Definition struct {
	Format   int
	Name     string
	Version  string
	Parsers  []ParserDef
	SkipDirs []string `yaml:"skip_dirs"`
	SkipEnds []string `yaml:"skip_files_ending"`
	// Repairs are regular expressions for text that the parser cannot read, such
	// as macros. In a file with syntax errors, matches are blanked out, one
	// expression after the other, wherever that leaves fewer errors.
	Repairs []string
	Modules Modules
	Meaning Meaning
	Library map[string]Model
	Nodes   yaml.Node
	// Implicit lists the methods that syntax calls without naming them, by node
	// kind: a + b calls a.__add__(b).
	Implicit yaml.Node
	// When says which syntax decides whether, or how often, the code in it runs.
	When map[string]*When
	Web  Web
}

// When describes one kind of node that code can be inside of.
type When struct {
	Word string // if, loop, case, error or finally
	Test string // the field with the condition, which itself always runs
	Else string // the field that runs when the condition is false
	Body string // only code in this field counts; empty means everything except Test
}

// Web says how programs written in this language talk over addresses, and what
// a framework calls without the code saying so. The patterns are matched with
// the text of a call, and the group "verb" gives the method.
type Web struct {
	Routes   string // calls that give an address to a function: app.get("/x", f)
	Requests string // calls that ask for an address: http.get("/x")
	Verb     string // where a request without a verb in its name says it: method: "POST"
	Marks    string // decorators and annotations with a verb and a path: @Get("/x")
	Prefix   string // the same on a class, for all routes in it
	Pages    string // in a list of pages: group path, and class
	// Templates are files with HTML that belong to a class.
	Templates struct {
		File, Text string   // in the decorator: groups file and text
		Lifecycle  []string // methods that the framework calls by name
	}
}

// Patterns are the expressions of Web, compiled.
type Patterns struct {
	Routes, Requests, Verb, Marks, Prefix, Pages, File, Text *regexp.Regexp
}

type ParserDef struct {
	File       string
	Extensions []string
}

// Modules says how files refer to each other.
type Modules struct {
	Unit        string   // file, directory or package: what shares one top-level scope
	Resolve     string   // relative, dotted, package, go or include
	Extensions  []string // tried when an import leaves the extension out
	Index       []string // files that stand for their directory
	Explicit    bool     // only exported names are visible to importers
	ImportCall  string   `yaml:"import_call"` // like require_call, but the result is the module itself
	RequireCall string   `yaml:"require_call"`
	ExportsVar  string   `yaml:"exports_variable"`
	ModuleVar   string   `yaml:"module_variable"`
	Roots       []string // extra directories that imports may start from
}

// Meaning holds language facts that no single syntax node carries.
type Meaning struct {
	SelfParameter        bool              `yaml:"self_parameter"`
	ImplicitThis         bool              `yaml:"implicit_this"`
	Constructors         []string          // method names that construct
	CallMethod           string            `yaml:"call_method"`
	StructuralInterfaces bool              `yaml:"structural_interfaces"`
	GlobalLinkage        bool              `yaml:"global_linkage"`
	TagNamespace         bool              `yaml:"tag_namespace"`
	StaticTypes          bool              `yaml:"static_types"` // a declared type is always true
	Primitives           []string          // types that hold neither objects nor functions
	PointerIndex         bool              `yaml:"pointer_index"` // p[0] may be *p
	StrictArity          bool              `yaml:"strict_arity"`
	Conversions          bool              // calling a type converts its argument
	FunctionConstructors bool              `yaml:"function_constructors"`
	FunctionObjects      bool              `yaml:"function_objects"` // any method of a function value calls it
	ConstructOnDeclare   bool              `yaml:"construct_on_declare"`
	TransparentTypes     []string          `yaml:"transparent_types"`
	StaticMarkers        []string          `yaml:"static_markers"`
	ClassMarkers         []string          `yaml:"class_markers"`
	PropertyMarkers      []string          `yaml:"property_markers"`
	HiddenMarkers        []string          `yaml:"hidden_markers"`
	SuperCall            string            `yaml:"super_call"`
	FunctionMethods      map[string]string `yaml:"function_methods"` // name: call, apply or bind
	MaxNameMatches       int               `yaml:"max_name_matches"`
	SetterMarkers        []string          `yaml:"setter_markers"`     // decorators ending in one of these
	GetAttribute         string            `yaml:"get_attribute"`      // f(x, "name") is x.name
	NewFunctions         []string          `yaml:"new_functions"`      // built-in functions whose first argument is the type to make
	InstanceFunctions    []string          `yaml:"instance_functions"` // library functions that return an object of the class they are given
	NoCallbacks          []string          `yaml:"no_callbacks"`       // library names whose functions never call their arguments
	Wrappers             []string          // library functions that return their first argument, changed a little
	ArgumentMethods      map[string]string `yaml:"argument_methods"` // len: __len__ means len(x) calls x.__len__()
	IndexGet             string            `yaml:"index_get"`        // method behind x[i]
	IndexSet             string            `yaml:"index_set"`        // method behind x[i] = y
}

// Model describes a library method by name, for receivers whose code is not in
// the project.
type Model struct {
	Calls   string // "", first or all: which function arguments it calls
	With    string // elements or self: what it passes to them; arguments: the elements of the other arguments
	Stores  bool   // keeps its arguments as elements of the receiver
	Merges  bool   // keeps the elements of its arguments
	Returns string // self, element, results, entries, list, or joined: all elements and further arguments
}

// Rule gives one kind of syntax node its meaning.
type Rule struct {
	Do string

	Name, Params, Body, Type, Function, Object, Args, To, Value, Items, Bases,
	Source, Alias, Definition, Default, Namespace, Wildcard, Receiver, Key,
	Static, Getter, Setter, Rest, Local, Member, Markers, Abstract *Sel

	Expression  bool // function used as a value
	LexicalThis bool `yaml:"lexical_this"`
	Interface   bool
	Hoist       bool // declared for the whole function
	Declares    bool
	Single      bool // a list with one item is that item
	Calls       bool // declarator that makes a function
	Constructor bool
	Modules     bool // import: the items are modules
	Pairs       bool // each: second target gets the elements
	LowerSkip   bool `yaml:"skip_lowercase"`
	Text        string
}

// Implicit is one method call that a node makes on one of its parts.
type Implicit struct {
	On       *Sel              // the object
	Call     []string          // methods, each called on the result of the one before
	Operator map[string]string // instead of Call: operator token to method
	With     *Sel              // the argument
	To       *Sel              // the variable that gets the result
	When     *Sel              // only if this is present
}

// Method picks the methods to call for a node.
func (x *Implicit) Method(t *syntax.Tree, n int32) []string {
	if x.When != nil && x.When.One(t, n) < 0 {
		return nil
	}
	if x.Operator == nil {
		return x.Call
	}
	var out []string
	t.Children(n, func(k int32) bool {
		if !t.Nodes[k].Named {
			if m := x.Operator[t.Text(k)]; m != "" {
				out = []string{m}
			}
		}
		return out == nil
	})
	return out
}

// Sel finds nodes relative to a node. Alternatives are separated by "|", steps
// by "/". A step is a field name, ":kind", "'token'", "*" (all named children)
// or "." (the node itself).
type Sel struct {
	src  string
	alts [][]step
}

type step struct {
	op  byte // f, k, t, *, .
	ids []uint16
}

func (s *Sel) UnmarshalYAML(n *yaml.Node) error { return n.Decode(&s.src) }

func (s *Sel) bind(g *syntax.Grammar, unknown func(string)) {
	for _, alt := range strings.Split(s.src, "|") {
		var steps []step
		ok := true
		for _, w := range strings.Split(strings.TrimSpace(alt), "/") {
			st := step{op: 'f'}
			names := g.Fields
			switch {
			case w == "." || w == "*":
				st.op = w[0]
			case strings.HasPrefix(w, ":"):
				st.op, w, names = 'k', w[1:], g.Kinds
			case len(w) > 2 && w[0] == '\'' && w[len(w)-1] == '\'':
				st.op, w, names = 't', w[1:len(w)-1], g.Kinds
			}
			if st.op != '.' && st.op != '*' {
				for i, name := range names {
					if name == w {
						st.ids = append(st.ids, uint16(i))
					}
				}
				if len(st.ids) == 0 {
					unknown(w)
					ok = false
				}
			}
			steps = append(steps, st)
		}
		if ok {
			s.alts = append(s.alts, steps)
		}
	}
}

func has(ids []uint16, id uint16) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// All returns the nodes of the first alternative that finds any.
func (s *Sel) All(t *syntax.Tree, n int32) []int32 {
	if s == nil {
		return nil
	}
	for _, steps := range s.alts {
		cur := []int32{n}
		for _, st := range steps {
			if st.op == '.' {
				continue
			}
			var next []int32
			for _, c := range cur {
				t.Children(c, func(k int32) bool {
					nd := t.Nodes[k]
					var hit bool
					switch st.op {
					case '*':
						hit = nd.Named
					case 'f':
						hit = nd.Field != 0 && has(st.ids, nd.Field) && nd.Named
					case 'k':
						hit = nd.Named && has(st.ids, nd.Kind)
					case 't':
						hit = !nd.Named && has(st.ids, nd.Kind)
					}
					if hit {
						next = append(next, k)
					}
					return true
				})
			}
			cur = next
		}
		if len(cur) > 0 {
			return cur
		}
	}
	return nil
}

// One returns the first match, or -1.
func (s *Sel) One(t *syntax.Tree, n int32) int32 {
	if all := s.All(t, n); len(all) > 0 {
		return all[0]
	}
	return -1
}

// Parser is one grammar of a language with its bound rules.
type Parser struct {
	*syntax.Grammar
	Rules []*Rule // by node kind; nil when the kind has no meaning of its own
	// Implicit calls by node kind.
	Implicit map[uint16][]*Implicit
	When     []*When // by node kind
}

// RuleOf never returns nil.
func (p *Parser) RuleOf(t *syntax.Tree, n int32) *Rule {
	nd := t.Nodes[n]
	if nd.Named && int(nd.Kind) < len(p.Rules) && p.Rules[nd.Kind] != nil {
		return p.Rules[nd.Kind]
	}
	return none
}

var none = &Rule{}

type Pack struct {
	Definition
	Fixes   []*regexp.Regexp // Repairs, compiled
	Find    Patterns
	SHA256  string // of every file in the language file
	files   map[string][]byte
	parsers []*Parser
}

func read(path string) (map[string][]byte, error) {
	files := map[string][]byte{}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if n := e.Name(); n == definition || strings.HasSuffix(n, ".wasm") {
				if files[n], err = os.ReadFile(filepath.Join(path, n)); err != nil {
					return nil, err
				}
			}
		}
		return files, nil
	}
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	return unzip(&z.Reader)
}

func unzip(z *zip.Reader) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(r, maxFile+1))
		r.Close()
		if err != nil {
			return nil, err
		}
		if len(b) > maxFile {
			return nil, fmt.Errorf("%s is larger than %d MB", f.Name, maxFile>>20)
		}
		files[f.Name] = b
	}
	return files, nil
}

// Open reads a language file (or an unpacked folder) without starting its parsers.
func Open(path string) (*Pack, error) {
	files, err := read(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return open(path, files)
}

// OpenBytes reads a language file that is already in memory.
func OpenBytes(name string, b []byte) (*Pack, error) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	files, err := unzip(z)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return open(name, files)
}

func open(path string, files map[string][]byte) (*Pack, error) {
	src, ok := files[definition]
	if !ok {
		return nil, fmt.Errorf("%s: no %s inside", path, definition)
	}
	p := &Pack{files: files}
	d := yaml.NewDecoder(bytes.NewReader(src))
	d.KnownFields(true)
	if err := d.Decode(&p.Definition); err != nil {
		return nil, fmt.Errorf("%s: %s: %w", path, definition, err)
	}
	if p.Format != 1 {
		return nil, fmt.Errorf("%s: format %d is not supported, want 1", path, p.Format)
	}
	if p.Name == "" || len(p.Parsers) == 0 {
		return nil, fmt.Errorf("%s: name and parsers are required", path)
	}
	for _, r := range p.Repairs {
		re, err := regexp.Compile("(?m)" + r)
		if err != nil {
			return nil, fmt.Errorf("%s: repairs: %w", path, err)
		}
		p.Fixes = append(p.Fixes, re)
	}
	for _, x := range []struct {
		to   **regexp.Regexp
		text string
	}{{&p.Find.Routes, p.Web.Routes}, {&p.Find.Requests, p.Web.Requests}, {&p.Find.Verb, p.Web.Verb}, {&p.Find.Marks, p.Web.Marks},
		{&p.Find.Prefix, p.Web.Prefix}, {&p.Find.Pages, p.Web.Pages}, {&p.Find.File, p.Web.Templates.File}, {&p.Find.Text, p.Web.Templates.Text}} {
		if x.text == "" {
			continue
		}
		re, err := regexp.Compile(x.text)
		if err != nil {
			return nil, fmt.Errorf("%s: web: %w", path, err)
		}
		*x.to = re
	}
	h := sha256.New()
	for _, n := range sortedKeys(files) {
		// Line endings are normalised so that a checkout on Windows gives the same hash.
		b := files[n]
		if n == definition {
			b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		}
		fmt.Fprintf(h, "%s %d\n", n, len(b))
		h.Write(b)
	}
	p.SHA256 = hex.EncodeToString(h.Sum(nil))
	if p.Meaning.MaxNameMatches == 0 {
		p.Meaning.MaxNameMatches = 8
	}
	return p, nil
}

func sortedKeys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Start compiles the parsers. It is called only for languages that a project uses.
func (p *Pack) Start(ctx context.Context, rt *syntax.Runtime) error {
	missing := map[string]int{}
	for _, def := range p.Parsers {
		wasm, ok := p.files[def.File]
		if !ok {
			return fmt.Errorf("language %s: parser %s is missing", p.Name, def.File)
		}
		g, err := rt.Load(ctx, wasm)
		if err != nil {
			return fmt.Errorf("language %s: %s: %w", p.Name, def.File, err)
		}
		var rules map[string]*Rule
		if err := strict(&p.Nodes, &rules); err != nil {
			return fmt.Errorf("language %s: nodes: %w", p.Name, err)
		}
		seen := map[string]bool{}
		unknown := func(s string) {
			if !seen[s] {
				seen[s] = true
				missing[s]++
			}
		}
		ps := &Parser{Grammar: g, Rules: make([]*Rule, len(g.Kinds))}
		for _, kind := range sortedRules(rules) {
			r := rules[kind]
			if r == nil || !roles[r.Do] {
				return fmt.Errorf("language %s: node %s: unknown meaning", p.Name, kind)
			}
			v := reflect.ValueOf(r).Elem()
			for i := 0; i < v.NumField(); i++ {
				if s, ok := v.Field(i).Interface().(*Sel); ok && s != nil {
					s.bind(g, unknown)
				}
			}
			found := false
			for i, k := range g.Kinds {
				if k == kind {
					ps.Rules[i], found = r, true
				}
			}
			if !found {
				unknown(kind)
			}
		}
		var implicit map[string][]*Implicit
		if err := strict(&p.Definition.Implicit, &implicit); err != nil {
			return fmt.Errorf("language %s: implicit: %w", p.Name, err)
		}
		ps.Implicit = map[uint16][]*Implicit{}
		for kind, list := range implicit {
			found := false
			for i, k := range g.Kinds {
				if k == kind {
					ps.Implicit[uint16(i)], found = list, true
				}
			}
			if !found {
				unknown(kind)
			}
			for _, x := range list {
				if x == nil || x.On == nil || len(x.Call) == 0 && len(x.Operator) == 0 {
					return fmt.Errorf("language %s: implicit: %s needs on, and call or operator", p.Name, kind)
				}
				for _, s := range []*Sel{x.On, x.With, x.To, x.When} {
					if s != nil {
						s.bind(g, unknown)
					}
				}
			}
		}
		ps.When = make([]*When, len(g.Kinds))
		for kind, w := range p.Definition.When {
			if w == nil || w.Word == "" {
				return fmt.Errorf("language %s: when: %s needs a word", p.Name, kind)
			}
			for _, name := range []string{w.Test, w.Else, w.Body} {
				if name != "" && !slices.Contains(g.Fields, name) {
					unknown(name)
				}
			}
			found := false
			for i, k := range g.Kinds {
				if k == kind {
					ps.When[i], found = w, true
				}
			}
			if !found {
				unknown(kind)
			}
		}
		p.parsers = append(p.parsers, ps)
	}
	// With several parsers a name may belong to only one of them.
	var bad []string
	for s, n := range missing {
		if n == len(p.Parsers) {
			bad = append(bad, s)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return fmt.Errorf("language %s: the parser has no node, field or token named %s", p.Name, strings.Join(bad, ", "))
	}
	return nil
}

func strict(n *yaml.Node, out any) error {
	b, err := yaml.Marshal(n)
	if err != nil {
		return err
	}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	return d.Decode(out)
}

func sortedRules(m map[string]*Rule) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ParserFor returns the parser index for a file name, or -1.
func (p *Pack) ParserFor(name string) int {
	for _, end := range p.SkipEnds {
		if strings.HasSuffix(name, end) {
			return -1
		}
	}
	for i, d := range p.Parsers {
		for _, e := range d.Extensions {
			if strings.HasSuffix(name, e) && len(name) > len(e) {
				return i
			}
		}
	}
	return -1
}

func (p *Pack) Parser(i int) *Parser { return p.parsers[i] }

var roles = map[string]bool{}

func init() {
	for _, r := range strings.Fields(`function class namespace declarator var assign param name member index
		this super call new element return yield list object pair keyword spread value await literal
		each import export scope comprehension generic container construct alias methodref decorated
		macro package global skip typeparam`) {
		roles[r] = true
	}
}

// Write bundles a folder into one language file. The same folder always gives
// the same bytes.
func Write(dir, out string) error {
	if _, err := Open(dir); err != nil {
		return err
	}
	files, err := read(dir)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, n := range sortedKeys(files) {
		w, err := z.CreateHeader(&zip.FileHeader{Name: n, Method: zip.Deflate})
		if err != nil {
			return err
		}
		if _, err := w.Write(files[n]); err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	return os.WriteFile(out, buf.Bytes(), 0o644)
}

// Find lists the language files in a folder, sorted by name. Unpacked folders
// count too, so a language can be worked on without bundling it.
func Find(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(p, definition)); err == nil {
				out = append(out, p)
			}
		} else if strings.HasSuffix(e.Name(), Extension) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}
