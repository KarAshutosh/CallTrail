package engine

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"calltrail/internal/graph"
	"calltrail/internal/pack"
	"calltrail/internal/rules"
	"calltrail/internal/syntax"
)

var update = flag.Bool("update", false, "rewrite the expected results in testdata")

func scanDir(t *testing.T, root, ruleText string) (*graph.Graph, error) {
	t.Helper()
	ctx := context.Background()
	paths, err := pack.Find("../../packs")
	if err != nil {
		t.Fatal(err)
	}
	var packs []*pack.Pack
	for _, p := range paths {
		x, err := pack.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		packs = append(packs, x)
	}
	rf := &rules.File{}
	if ruleText != "" {
		if rf, err = rules.Parse([]byte(ruleText)); err != nil {
			return nil, err
		}
	}
	rt, err := syntax.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close(ctx)
	return Scan(ctx, Options{Files: os.DirFS(root), Packs: packs, Rules: rf, Tool: "test", Runtime: rt})
}

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func lines(g *graph.Graph) string {
	var b strings.Builder
	for _, c := range g.Calls {
		fmt.Fprintf(&b, "%s:%d %s", c.File, c.Line, c.Text)
		if c.Implicit != "" {
			fmt.Fprintf(&b, " [%s]", c.Implicit)
		}
		b.WriteString(" ->")
		for _, t := range c.Targets {
			fmt.Fprintf(&b, " %s (%s, %s)", t.To, t.Confidence, t.Reason)
		}
		if len(c.Targets) == 0 {
			b.WriteString(" " + c.Status + " " + strings.Join(append(c.External, c.Constructs...), " "))
		}
		b.WriteString("\n")
	}
	for _, p := range g.Problems {
		fmt.Fprintf(&b, "problem: %s: %s\n", p.File, p.Message)
	}
	return b.String()
}

// TestLanguages compares each project in testdata with its reviewed result.
func TestLanguages(t *testing.T) {
	for _, name := range []string{"python", "javascript", "go", "java", "c-cpp"} {
		t.Run(name, func(t *testing.T) {
			g, err := scanDir(t, filepath.Join("testdata", name), "")
			if err != nil {
				t.Fatal(err)
			}
			got := lines(g)
			file := filepath.Join("testdata", name+".txt")
			if *update {
				if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
			for i, l := range strings.Split(got, "\n") {
				if i >= len(want) || want[i] != l {
					t.Fatalf("line %d differs\n got: %s\nwant: %s", i+1, l, strings.Join(want[min(i, len(want)):min(i+1, len(want))], ""))
				}
			}
		})
	}
}

func TestSameResultEveryTime(t *testing.T) {
	var first []byte
	for i, procs := range []int{1, 2, runtime.NumCPU(), runtime.NumCPU()} {
		old := runtime.GOMAXPROCS(procs)
		g, err := scanDir(t, "testdata", "")
		runtime.GOMAXPROCS(old)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		if err := graph.Encode(&b, g); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = b.Bytes()
		} else if !bytes.Equal(first, b.Bytes()) {
			t.Fatalf("run %d with %d threads gave another result", i, procs)
		}
	}
}

var shop = map[string]string{
	"shop.py": `import stripe

class Cash:
    def pay(self): self.log()
    def log(self): pass

class Card:
    def pay(self): self.log()
    def log(self): pass

def load(name, registry=None):
    return registry[name]

def checkout(name):
    p = load(name)
    p.pay()

def order(p):
    p.pay()

def hook():
    pass

stripe.on_event(hook)
order(Cash())
order(Card())
`}

func TestRules(t *testing.T) {
	tests := []struct {
		name, rule string
		want       []string // lines that must be there
		not        []string // text that must not
	}{
		{"none", "", []string{
			"shop.py:16 p.pay -> shop.py#Card.pay (possible, name match) shop.py#Cash.pay (possible, name match)",
			"shop.py:19 p.pay -> shop.py#Card.pay (possible, method) shop.py#Cash.pay (possible, method)",
			"shop.py:24 stripe.on_event -> shop.py#hook (possible, callback)"}, nil},
		{"remove", "remove: {from: 'shop.py#order', to: '**Card.pay'}",
			[]string{"shop.py:19 p.pay -> shop.py#Cash.pay (likely, method)"}, nil},
		{"remove one line only", "remove: {from: 'shop.py#order', to: '**.pay', line: 19}",
			[]string{"shop.py:16 p.pay -> shop.py#Card.pay (possible, name match) shop.py#Cash.pay (possible, name match)"},
			[]string{"shop.py:19 p.pay -> shop.py#"}},
		{"remove callback", "remove: {from: '**', to: 'shop.py#hook'}", nil, []string{"shop.py#hook ("}},
		{"add", "add: {from: 'shop.py#load', to: 'shop.py#hook'}", []string{"shop.py#hook (rule, rule)"}, nil},
		{"set", "set: {from: 'shop.py#checkout', call: 'p.pay', to: ['shop.py#Card.pay']}",
			[]string{"shop.py:16 p.pay -> shop.py#Card.pay (rule, rule)"}, nil},
		{"set to nothing", "set: {from: 'shop.py#checkout', call: 'p.pay', to: []}", nil, []string{"shop.py:16 p.pay -> shop.py#"}},
		{"set outside", "set: {from: 'shop.py#checkout', call: 'p.pay', to: ['external:bank.pay']}",
			[]string{"shop.py:16 p.pay -> external bank.pay"}, nil},
		{"type", "type: {in: 'shop.py#checkout', name: p, is: 'shop.py#Card'}",
			[]string{"shop.py:16 p.pay -> shop.py#Card.pay (likely, method)"}, nil},
		{"returns", "returns: {of: 'shop.py#load', is: 'shop.py#Cash'}",
			[]string{"shop.py:16 p.pay -> shop.py#Cash.pay (likely, method)"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text := ""
			if tt.rule != "" {
				text = "version: 1\nrules:\n  - id: r\n    " + tt.rule + "\n"
			}
			g, err := scanDir(t, write(t, shop), text)
			if err != nil {
				t.Fatal(err)
			}
			got := lines(g)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in\n%s", w, got)
				}
			}
			for _, w := range tt.not {
				if strings.Contains(got, w) {
					t.Errorf("unwanted %q in\n%s", w, got)
				}
			}
			if tt.rule != "" && (len(g.Rules.Applied) != 1 || len(g.Rules.Unused) != 0) {
				t.Errorf("rule use: %+v", g.Rules)
			}
		})
	}
}

// A correction must also correct everything that follows from it.
func TestRulesPropagate(t *testing.T) {
	g, err := scanDir(t, write(t, map[string]string{"a.py": `
def target(): pass
def pick(n): return target
def make(): return lookup("x")
def run():
    f = make()
    f()
`}), "version: 1\nrules:\n  - id: r\n    set: {from: 'a.py#make', call: lookup, to: ['a.py#pick']}\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := "a.py:7 f -> a.py#target (likely, value)"; !strings.Contains(lines(g), want) {
		t.Errorf("missing %q in\n%s", want, lines(g))
	}
}

func TestRuleMistakes(t *testing.T) {
	for _, tt := range []struct{ name, text, want string }{
		{"contradiction", "- {id: a, add: {from: 'shop.py#order', to: 'shop.py#hook'}}\n- {id: b, remove: {from: 'shop.py#order', to: 'shop.py#hook'}}", "b"},
		{"two answers", "- {id: a, set: {from: 'shop.py#order', call: p.pay, to: []}}\n- {id: b, set: {from: 'shop.py#order', call: p.pay, to: ['shop.py#hook']}}", "b"},
		{"unknown key", "- {id: a, delete: {from: x}}", "delete"},
		{"two actions", "- {id: a, remove: {to: x}, add: {from: x, to: y}}", "a"},
		{"no action", "- {id: a}", "a"},
		{"same id", "- {id: a, remove: {to: x}}\n- {id: a, remove: {to: y}}", "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := scanDir(t, write(t, shop), "version: 1\nrules:\n"+tt.text+"\n")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got error %v, want one that mentions %q", err, tt.want)
			}
		})
	}
}

// Code changes, so a rule about a function that is gone is reported, not fatal.
func TestRuleForMissingFunction(t *testing.T) {
	g, err := scanDir(t, write(t, shop), "version: 1\nrules:\n  - {id: a, set: {from: 'shop.py#order', call: p.pay, to: ['shop.py#Cash.pay', 'old.py#hook']}}\n")
	if err != nil {
		t.Fatal(err)
	}
	got := lines(g)
	if !strings.Contains(got, "rule a: not used, because there is no function old.py#hook; did you mean shop.py#hook?") {
		t.Errorf("no suggestion in\n%s", got)
	}
	if strings.Contains(got, "(rule,") || len(g.Rules.Unused) != 1 {
		t.Errorf("the rule was used in part:\n%s", got)
	}
}

func TestTypeRuleReplaces(t *testing.T) {
	g, err := scanDir(t, write(t, map[string]string{"a.py": `
class A:
    def f(self): pass
class B:
    def f(self): pass
top = A()
top.f()
`}), "version: 1\nrules:\n  - {id: r, type: {in: 'a.py', name: top, is: 'a.py#B'}}\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := "a.py:7 top.f -> a.py#B.f (likely, method)\n"; !strings.Contains(lines(g), want) {
		t.Errorf("missing %q in\n%s", want, lines(g))
	}
}

func TestUnusedRuleAndIgnore(t *testing.T) {
	files := map[string]string{"gen/x.py": "def g(): pass\n"}
	for k, v := range shop {
		files[k] = v
	}
	g, err := scanDir(t, write(t, files), "version: 1\nignore: ['gen/**']\nrules:\n  - {id: old, remove: {from: 'gone.py#f', to: '**'}}\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Rules.Unused) != 1 || g.Rules.Unused[0] != "old" {
		t.Errorf("unused rules: %v", g.Rules.Unused)
	}
	if g.Summary.Files != 1 {
		t.Errorf("%d files, want 1", g.Summary.Files)
	}
}

func TestJavaScriptApp(t *testing.T) {
	g, err := scanDir(t, write(t, map[string]string{
		"search.service.ts": "export class SearchService { find2 () {} }\n",
		"page.ts":           "export function open () {}\n",
		"app.ts": `import { inject } from '@angular/core'
import { SearchService } from './search.service'
class Other { delete () {} }
class C {
  private readonly search = inject(SearchService)
  go () { this.search.find2() }
}
import('./page').then(m => m.open())
app.route('/a').get(x).delete(y)
const f = () => {}
Math.max(f, 1)
const table: any = { known: f }
table[key] = () => {}
table.known()
`}), "")
	if err != nil {
		t.Fatal(err)
	}
	got := lines(g)
	for _, w := range []string{
		"app.ts:6 this.search.find2 -> search.service.ts#SearchService.find2 (likely, method)",
		"app.ts:8 m.open -> page.ts#open (",
		"app.ts:11 Math.max -> external Math.max",
		"app.ts:14 table.known -> app.ts#f (likely, value)",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in\n%s", w, got)
		}
	}
	if strings.Contains(got, "Other.delete") {
		t.Errorf("a library object was matched with a project method:\n%s", got)
	}
}

// Code that once made the analysis run without end.
func TestTerminates(t *testing.T) {
	g, err := scanDir(t, write(t, map[string]string{
		"a.py": "o = {}\no['self'] = o\nlib.call(o)\nx = lib.start()\nwhile x:\n    x = x.next\n    x = x()\n",
		"b.js": "let a = []; a.push(a); a.forEach(a.forEach); a.map(a.map)\nlet f = () => f; f()()()\nlet e = {'': f}; e['']()\n",
	}), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Calls) == 0 {
		t.Error("no calls")
	}
}

// entries writes each entry on one line.
func entries(g *graph.Graph) string {
	var b strings.Builder
	for _, x := range g.Entries {
		fmt.Fprintf(&b, "%s:%d %s %s", x.File, x.Line, x.Kind, x.Name)
		if x.Of != "" {
			b.WriteString(" of " + x.Of)
		}
		b.WriteString(" -> " + strings.Join(x.To, ", ") + "\n")
	}
	return b.String()
}

func TestEntries(t *testing.T) {
	dir := write(t, map[string]string{
		"server.js": `const wrap = (f) => (q, s) => f(q, s)
function check () {}
function save () {}
function one () {}
const app = express()
app.post('/users', check, wrap(save))
app.get('/users/:id', one)
app.use('/users', check)
app.get('/a/:x', one)
app.get('/a/:y', save)
`,
		"web/login.ts": `@Component({ selector: 'x', templateUrl: './login.html' })
export class Login {
  host = env.server + '/users'
  ngOnInit () { this.http.get(this.host + '/' + this.id) }
  send () { this.http.post(` + "`${this.host}`" + `, {}) }
  title () { return 'x' }
  unclear () { this.http.get('/a/1') }
}
`,
		"web/login.html": "<h1>{{ title() }}</h1>\n<form (ngSubmit)=\"send()\"><a (click)=\"other.send()\"></a></form>\n",
		"web/routes.ts":  "import { Login } from './login'\nconst r = [{ path: 'login', component: Login }]\n",
		"api/a.py":       "@app.route('/py/<int:x>', methods=['GET', 'PUT'])\ndef py(x): pass\n",
		"api/A.java":     "@RequestMapping(\"/owners\")\nclass A {\n  @GetMapping(\"/{id}\")\n  void find() {}\n}\n",
		"api/a.go":       "package main\n\nimport \"net/http\"\n\nfunc list(w http.ResponseWriter, r *http.Request) {}\n\nfunc main() { http.HandleFunc(\"GET /go\", list) }\n",
	})
	g, err := scanDir(t, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	want := `api/A.java:3 route GET /owners/{id} -> api/A.java#A.find
api/a.go:7 route GET /go -> api/a.go#list
api/a.py:2 route GET /py/<int:x> -> api/a.py#py
api/a.py:2 route PUT /py/<int:x> -> api/a.py#py
server.js:6 route POST /users -> server.js#check, server.js#save
server.js:7 route GET /users/:id -> server.js#one
server.js:8 middleware USE /users -> server.js#check
server.js:9 route GET /a/:x -> server.js#one
server.js:10 route GET /a/:y -> server.js#save
web/login.html:1 render text of web/login.ts#Login -> web/login.ts#Login.title
web/login.html:2 event ngSubmit of web/login.ts#Login -> web/login.ts#Login.send
web/login.ts:4 lifecycle ngOnInit of web/login.ts#Login -> web/login.ts#Login.ngOnInit
web/routes.ts:2 page /login of web/login.ts#Login -> 
`
	if got := entries(g); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	links := map[string]string{}
	for _, c := range g.Calls {
		if c.Request != "" {
			var to []string
			for _, x := range c.Targets {
				to = append(to, x.To+" "+x.Reason)
			}
			links[c.Request] = strings.Join(to, ", ")
		}
	}
	for request, to := range map[string]string{"GET /users/*": "server.js#one address", "POST /users": "server.js#check address, server.js#save address", "GET /a/1": "server.js#one address, server.js#save address"} {
		if got, ok := links[request]; !ok || got != to {
			t.Errorf("%s reaches %q, want %q", request, got, to)
		}
	}
}

func TestWhen(t *testing.T) {
	dir := write(t, map[string]string{
		"a.js":   "function f (x) {\n  if (test(x)) { a() } else if (x > 1) { b() } else c()\n  for (const y of list()) { items.forEach(() => { if (y) d() }) }\n  try { e() } catch (err) { g() }\n}\n",
		"a.py":   "def f(x):\n    if x: a()\n    elif y: b()\n    else: c()\n",
		"a.go":   "package a\n\nfunc f(x int) {\n\tif x > 1 {\n\t\ta()\n\t} else {\n\t\tb()\n\t}\n}\n",
		"A.java": "class A { void f() { while (go()) { a(); } } }\n",
		"bad.c":  "void f(int x) { if (x) { ) @ a(); } }\n",
		"a.c":    "void f(int x) { if (x) a(); else b(); switch (x) { case 1: c(); } }\n",
	})
	g, err := scanDir(t, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range g.Calls {
		got = append(got, c.File+" "+c.Text+": "+strings.Join(c.When, " / "))
	}
	want := []string{
		"A.java go: ", "A.java a: while go()",
		"a.c a: if x", "a.c b: else x", "a.c c: case 1",
		"a.go a: if x > 1", "a.go b: else x > 1",
		"a.js test: ", "a.js a: if test(x)", "a.js b: else test(x) / if x > 1", "a.js c: else test(x) / else x > 1",
		"a.js list: ", "a.js items.forEach: loop", "a.js d: loop / if y", "a.js e: ", "a.js g: on error",
		"a.py a: if x", "a.py b: else x / if y", "a.py c: else x",
		"bad.c a: if x",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
