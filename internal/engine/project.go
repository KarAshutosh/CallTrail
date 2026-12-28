package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"calltrail/internal/pack"
	"calltrail/internal/rules"
)

const maxSource = 4 << 20

func sortInts(s []int32) { slices.Sort(s) }

type foundFile struct {
	path string // relative to the root, with forward slashes
	pack *pack.Pack
}

// discover lists source files in path order. Hidden folders, links and the
// folders that a language file names (such as node_modules) are left out.
func (e *engine) discover() ([]foundFile, error) {
	skip := map[string]bool{}
	for _, p := range e.opt.Packs {
		for _, d := range p.SkipDirs {
			skip[d] = true
		}
	}
	var ignore []func(string) bool
	for _, g := range e.opt.Rules.Ignore {
		re, err := rules.Glob(g)
		if err != nil {
			return nil, err
		}
		ignore = append(ignore, re.MatchString)
	}
	var out []foundFile
	err := filepath.WalkDir(e.opt.Root, func(p string, d fs.DirEntry, err error) error {
		rel, relErr := filepath.Rel(e.opt.Root, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if err != nil {
			if rel == "." {
				return err
			}
			e.problem(rel, "skipped: cannot be read")
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if rel == "." {
			return nil
		}
		for _, m := range ignore {
			if m(rel) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || skip[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		for _, p := range e.opt.Packs {
			if p.ParserFor(d.Name()) >= 0 {
				out = append(out, foundFile{rel, p})
				break
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, err
}

func (e *engine) readSource(rel string) ([]byte, error) {
	p := filepath.Join(e.opt.Root, filepath.FromSlash(rel))
	info, err := os.Stat(p)
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	if info.Size() > maxSource {
		return nil, fmt.Errorf("larger than %d MB", maxSource>>20)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	if bytes.IndexByte(b[:min(len(b), 8000)], 0) >= 0 {
		return nil, errors.New("not a text file")
	}
	// Git on Windows may check files out with CRLF. Without this the byte
	// columns are equal but text that spans lines is not.
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")), nil
}

// projectConfig is what build files say about where imports lead.
type projectConfig struct {
	goModules []goModule        // longest path first
	packages  map[string]string // npm package name to folder
	entries   map[string]string // folder to entry file
	aliases   map[string]*aliasConfig
	suffixes  map[string][]*module // include: files by base name
	folders   []string             // every folder with sources, for absolute imports
}

type goModule struct{ path, dir string }

type aliasConfig struct {
	base  string
	paths []aliasPath
}

type aliasPath struct {
	from string
	to   []string
}

func (e *engine) readConfig(l *lang) *projectConfig {
	c := &projectConfig{packages: map[string]string{}, entries: map[string]string{}, aliases: map[string]*aliasConfig{},
		suffixes: map[string][]*module{}}
	dirs := map[string]bool{".": true}
	for _, f := range l.files {
		for d := path.Dir(f.path); !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	var sorted []string
	for d := range dirs {
		sorted = append(sorted, d)
	}
	sort.Strings(sorted)
	c.folders = sorted
	read := func(dir, name string) []byte {
		b, _ := os.ReadFile(filepath.Join(e.opt.Root, filepath.FromSlash(dir), name))
		return b
	}
	for _, d := range sorted {
		switch l.Modules.Resolve {
		case "go":
			for _, line := range strings.Split(string(read(d, "go.mod")), "\n") {
				if f := strings.Fields(line); len(f) >= 2 && f[0] == "module" {
					c.goModules = append(c.goModules, goModule{strings.Trim(f[1], `"`), d})
				}
			}
		case "relative":
			var pkg struct{ Name, Main, Module, Source string }
			if json.Unmarshal(read(d, "package.json"), &pkg) == nil {
				if pkg.Name != "" {
					c.packages[pkg.Name] = d
				}
				for _, m := range []string{pkg.Source, pkg.Module, pkg.Main} {
					if m != "" && c.entries[d] == "" {
						c.entries[d] = path.Join(d, m)
					}
				}
			}
			for _, name := range []string{"tsconfig.json", "jsconfig.json"} {
				var ts struct {
					CompilerOptions struct {
						BaseURL string `json:"baseUrl"`
						Paths   map[string][]string
					}
				}
				if json.Unmarshal(plainJSON(read(d, name)), &ts) != nil {
					continue
				}
				o := ts.CompilerOptions
				if o.BaseURL == "" && len(o.Paths) == 0 {
					continue
				}
				a := &aliasConfig{base: path.Join(d, o.BaseURL)}
				for from, to := range o.Paths {
					a.paths = append(a.paths, aliasPath{from, to})
				}
				sort.Slice(a.paths, func(i, j int) bool { // the most specific pattern wins
					x, y := a.paths[i].from, a.paths[j].from
					if len(x) != len(y) {
						return len(x) > len(y)
					}
					return x < y
				})
				c.aliases[d] = a
				break
			}
		}
	}
	sort.SliceStable(c.goModules, func(i, j int) bool { return len(c.goModules[i].path) > len(c.goModules[j].path) })
	return c
}

// plainJSON removes the comments and trailing commas that tsconfig.json allows.
func plainJSON(b []byte) []byte {
	var out []byte
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '"':
			j := i + 1
			for j < len(b) && b[j] != '"' {
				if b[j] == '\\' {
					j++
				}
				j++
			}
			j = min(j, len(b)-1)
			out = append(out, b[i:j+1]...)
			i = j
		case bytes.HasPrefix(b[i:], []byte("//")):
			for i < len(b) && b[i] != '\n' {
				i++
			}
		case bytes.HasPrefix(b[i:], []byte("/*")):
			end := bytes.Index(b[i+2:], []byte("*/"))
			if end < 0 {
				return out
			}
			i += end + 3
		case b[i] == '}' || b[i] == ']':
			out = append(bytes.TrimRight(out, " \t\r\n"), b[i])
			if n := len(out); n > 1 && out[n-2] == ',' {
				out = append(out[:n-2], b[i])
			}
		default:
			out = append(out, b[i])
		}
	}
	return out
}

// addFolders makes a module for each folder of a Python-like package tree that
// has no index file, so that "import folder.file" works.
func (e *engine) addFolders(l *lang) {
	for _, d := range l.config.folders {
		if l.fileModule(d) == nil {
			m := e.newModule(l, d, d)
			m.scope = &scope{kind: moduleScope, vars: map[string]nodeID{}, classes: map[string]*class{}}
		}
	}
}

// fileModule finds the file that an import path without extension means.
func (l *lang) fileModule(p string) *module {
	p = path.Clean(p)
	if strings.HasPrefix(p, "../") {
		return nil
	}
	if m := l.mods[p]; m != nil && len(m.files) > 0 {
		return m
	}
	for _, x := range l.Modules.Extensions {
		if m := l.mods[p+x]; m != nil {
			return m
		}
	}
	// TypeScript imports name the compiled file: ./a.js means ./a.ts.
	if x := path.Ext(p); x != "" && slices.Contains(l.Modules.Extensions, x) {
		for _, y := range l.Modules.Extensions {
			if m := l.mods[strings.TrimSuffix(p, x)+y]; m != nil {
				return m
			}
		}
	}
	if entry := l.config.entries[p]; entry != "" && entry != p {
		if m := l.mods[entry]; m != nil {
			return m
		}
		for _, x := range l.Modules.Extensions {
			if m := l.mods[entry+x]; m != nil {
				return m
			}
		}
	}
	for _, i := range l.Modules.Index {
		if m := l.mods[path.Join(p, i)]; m != nil {
			return m
		}
	}
	return l.mods[p] // a folder module
}

// resolve finds the module that an import in f names, or nil if it is outside
// the project.
func (l *lang) resolve(f *file, spec string) *module {
	dir := path.Dir(f.path)
	switch l.Modules.Resolve {
	case "relative":
		if strings.HasPrefix(spec, ".") {
			return l.fileModule(path.Join(dir, spec))
		}
		for d := dir; ; d = path.Dir(d) {
			if a := l.config.aliases[d]; a != nil {
				for _, p := range a.paths {
					pre, post, star := strings.Cut(p.from, "*")
					if !star && spec != p.from || !strings.HasPrefix(spec, pre) || !strings.HasSuffix(spec, post) || len(spec) < len(pre)+len(post) {
						continue
					}
					for _, to := range p.to {
						if m := l.fileModule(path.Join(a.base, strings.Replace(to, "*", spec[len(pre):len(spec)-len(post)], 1))); m != nil {
							return m
						}
					}
				}
				if m := l.fileModule(path.Join(a.base, spec)); m != nil {
					return m
				}
			}
			if d == "." || d == "/" {
				break
			}
		}
		for name := spec; name != "." && name != "/"; name = path.Dir(name) {
			if d, ok := l.config.packages[name]; ok {
				rest := strings.TrimPrefix(strings.TrimPrefix(spec, name), "/")
				if m := l.fileModule(path.Join(d, rest)); m != nil {
					return m
				}
				return l.fileModule(path.Join(d, "src", rest))
			}
		}
	case "dotted":
		rest := strings.TrimLeft(spec, ".")
		p := strings.ReplaceAll(rest, ".", "/")
		if up := len(spec) - len(rest); up > 0 {
			base := dir
			for ; up > 1; up-- {
				base = path.Dir(base)
			}
			return l.fileModule(path.Join(base, p))
		}
		// Absolute imports start from a folder on Python's path. That is not
		// recorded anywhere, so try the importing file's folders, then the usual ones.
		for d := dir; ; d = path.Dir(d) {
			if m := l.fileModule(path.Join(d, p)); m != nil && m.key != f.path {
				return m
			}
			for _, r := range l.Modules.Roots {
				if m := l.fileModule(path.Join(d, r, p)); m != nil {
					return m
				}
			}
			if d == "." || d == "/" {
				return nil
			}
		}
	case "go":
		for _, g := range l.config.goModules {
			if rest, ok := strings.CutPrefix(spec, g.path); ok && (rest == "" || rest[0] == '/') {
				return l.byDir[path.Join(g.dir, rest)]
			}
		}
	case "package":
		return l.mods[spec]
	case "include":
		if m := l.mods[path.Join(dir, spec)]; m != nil {
			return m
		}
		// Include folders are build settings. Take the file whose path ends like
		// this and that shares the most leading folders with the includer.
		if len(l.config.suffixes) == 0 {
			for _, m := range l.order {
				b := path.Base(m.key)
				l.config.suffixes[b] = append(l.config.suffixes[b], m)
			}
		}
		var best *module
		bestShared := -1
		for _, m := range l.config.suffixes[path.Base(spec)] {
			if m.key == spec || strings.HasSuffix(m.key, "/"+strings.TrimLeft(path.Clean(spec), "./")) {
				if n := shared(m.key, f.path); n > bestShared {
					best, bestShared = m, n
				}
			}
		}
		return best
	}
	return nil
}

func shared(a, b string) int {
	x, y := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return n
}

func (l *lang) closeIncludes() {
	for _, f := range l.files {
		seen := map[*module]bool{f.mod: true}
		queue := slices.Clone(f.includes)
		for i := 0; i < len(queue); i++ {
			m := queue[i]
			if seen[m] {
				continue
			}
			seen[m] = true
			f.closure = append(f.closure, m)
			for _, g := range m.files {
				queue = append(queue, g.includes...)
			}
		}
		for _, n := range sortedSubs(f.subs) {
			f.subs[n].closure = f.closure
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
