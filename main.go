// Command calltrail builds a call graph from source code without running it.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"calltrail/internal/engine"
	"calltrail/internal/graph"
	"calltrail/internal/pack"
	"calltrail/internal/rules"
	"calltrail/internal/syntax"
)

const version = graph.Version

const usage = `calltrail builds a call graph from source code without running it.

  calltrail scan [folder] [-o graph.json]     write the call graph
  calltrail callers <function> [folder]       who calls it
  calltrail callees <function> [folder]       what it calls
  calltrail path <from> <to> [folder]         a shortest chain of calls
  calltrail languages                         list the installed languages
  calltrail pack <folder> <file.calltrail>    bundle a language folder
  calltrail version

A function is an id such as "src/db.py#Client.query" or the end of one, such
as "Client.query". Answers are JSON on standard output.

Options
  -o file            scan: write here instead of standard output
  -graph file        queries: read a saved graph instead of scanning
  -depth n           callers, callees: how many calls away (default 1, 0 = no limit)
  -min level         queries: ignore links below possible, likely, certain or rule
  -rules file        default: calltrail/rules.yaml in the folder, if it exists
  -languages folder  default: the languages folder next to this program, or
                     the CALLTRAIL_LANGUAGES environment variable
  -strict            fail if a rule matches nothing

Exit status: 0 success, 1 error, 2 wrong usage, 3 unused rule with -strict.
`

type options struct {
	out, graph, min, rules, languages string
	depth                             int
	strict                            bool
}

type usageError struct{ error }

var errUnused = errors.New("some rules matched nothing")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "calltrail:", err)
	var u usageError
	switch {
	case errors.As(err, &u):
		os.Exit(2)
	case errors.Is(err, errUnused):
		os.Exit(3)
	}
	os.Exit(1)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return usageError{errors.New("no command given")}
	}
	cmd := args[0]
	var o options
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.out, "o", "", "")
	fs.StringVar(&o.graph, "graph", "", "")
	fs.StringVar(&o.min, "min", "possible", "")
	fs.StringVar(&o.rules, "rules", "", "")
	fs.StringVar(&o.languages, "languages", "", "")
	fs.IntVar(&o.depth, "depth", 1, "")
	fs.BoolVar(&o.strict, "strict", false, "")
	var pos []string
	for rest := args[1:]; ; { // options may come before or after names
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				cmd = "help"
				break
			}
			return usageError{err}
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	want := func(least, most int) error {
		if len(pos) < least || len(pos) > most {
			return usageError{fmt.Errorf("wrong number of arguments; see calltrail help")}
		}
		return nil
	}

	switch cmd {
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	case "version":
		fmt.Fprintln(stdout, "calltrail", version)
		return nil
	case "pack":
		if err := want(2, 2); err != nil {
			return err
		}
		return pack.Write(pos[0], pos[1])
	case "languages":
		if err := want(0, 0); err != nil {
			return err
		}
		packs, err := openPacks(o)
		if err != nil {
			return err
		}
		for _, p := range packs {
			var ext []string
			for _, d := range p.Parsers {
				ext = append(ext, d.Extensions...)
			}
			fmt.Fprintf(stdout, "%-12s %-8s %s\n", p.Name, p.Version, strings.Join(ext, " "))
		}
		return nil
	case "scan":
		if err := want(0, 1); err != nil {
			return err
		}
		return scanCommand(ctx, o, folder(pos, 0), stdout, stderr)
	case "callers", "callees":
		if err := want(1, 2); err != nil {
			return err
		}
		return query(ctx, o, folder(pos, 1), pos[:1], stdout, func(g *graph.Graph, ids [][]string, min int) any {
			return g.Walk(ids[0], o.depth, min, cmd == "callers")
		})
	case "path":
		if err := want(2, 3); err != nil {
			return err
		}
		return query(ctx, o, folder(pos, 2), pos[:2], stdout, func(g *graph.Graph, ids [][]string, min int) any {
			if p := g.Path(ids[0], ids[1], min); p != nil {
				return p
			}
			return []graph.Step{}
		})
	}
	return usageError{fmt.Errorf("unknown command %q; see calltrail help", cmd)}
}

func folder(pos []string, i int) string {
	if len(pos) > i {
		return pos[i]
	}
	return "."
}

func openPacks(o options) ([]*pack.Pack, error) {
	dir := o.languages
	if dir == "" {
		dir = os.Getenv("CALLTRAIL_LANGUAGES")
	}
	if dir == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir = filepath.Join(filepath.Dir(exe), "languages")
	}
	paths, err := pack.Find(dir)
	if err != nil {
		return nil, fmt.Errorf("no languages folder: %w", err)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no language files (*%s) in %s", pack.Extension, dir)
	}
	var packs []*pack.Pack
	name, ext := map[string]string{}, map[string]string{}
	for _, path := range paths {
		p, err := pack.Open(path)
		if err != nil {
			return nil, err
		}
		if other, ok := name[p.Name]; ok {
			return nil, fmt.Errorf("%s and %s are both for %s", other, path, p.Name)
		}
		name[p.Name] = path
		for _, d := range p.Parsers {
			for _, x := range d.Extensions {
				if other, ok := ext[x]; ok {
					return nil, fmt.Errorf("%s and %s both claim %s files", other, path, x)
				}
				ext[x] = path
			}
		}
		packs = append(packs, p)
	}
	return packs, nil
}

func scan(ctx context.Context, o options, dir string) (*graph.Graph, error) {
	if info, err := os.Stat(dir); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return nil, err
	}
	packs, err := openPacks(o)
	if err != nil {
		return nil, err
	}
	path := o.rules
	if path == "" {
		path = filepath.Join(root, filepath.FromSlash(rules.Path))
	}
	rf, err := rules.Load(path, o.rules != "")
	if err != nil {
		return nil, err
	}
	rt, err := syntax.NewRuntime(ctx)
	if err != nil {
		return nil, err
	}
	defer rt.Close(ctx)
	return engine.Scan(ctx, engine.Options{Files: os.DirFS(root), Packs: packs, Rules: rf, Tool: version, Runtime: rt})
}

func scanCommand(ctx context.Context, o options, dir string, stdout, stderr io.Writer) error {
	g, err := scan(ctx, o, dir)
	if err != nil {
		return err
	}
	if o.out == "" {
		if err := graph.Encode(stdout, g); err != nil {
			return err
		}
	} else {
		var buf bytes.Buffer
		if err := graph.Encode(&buf, g); err != nil {
			return err
		}
		if err := os.WriteFile(o.out, buf.Bytes(), 0o644); err != nil {
			return err
		}
	}
	s := g.Summary
	fmt.Fprintf(stderr, "%d files, %d functions, %d calls: %d resolved, %d external, %d unresolved\n",
		s.Files, s.Functions, s.Calls, s.Resolved, s.External, s.Unresolved)
	if n := len(g.Problems); n > 0 {
		fmt.Fprintf(stderr, "%d problem(s), listed under \"problems\"\n", n)
	}
	if len(g.Rules.Unused) > 0 {
		fmt.Fprintf(stderr, "rules that matched nothing: %s\n", strings.Join(g.Rules.Unused, ", "))
		if o.strict {
			return errUnused
		}
	}
	return nil
}

func query(ctx context.Context, o options, dir string, names []string, stdout io.Writer, answer func(*graph.Graph, [][]string, int) any) error {
	min, ok := graph.Rank[o.min]
	if !ok {
		return usageError{fmt.Errorf("-min must be possible, likely, certain or rule")}
	}
	var g *graph.Graph
	if o.graph != "" {
		f, err := os.Open(o.graph)
		if err != nil {
			return err
		}
		defer f.Close()
		if g, err = graph.Read(f); err != nil {
			return fmt.Errorf("%s: %w", o.graph, err)
		}
	} else {
		var err error
		if g, err = scan(ctx, o, dir); err != nil {
			return err
		}
	}
	var ids [][]string
	for _, n := range names {
		found := g.Find(n)
		if len(found) == 0 {
			return fmt.Errorf("no function is called %q", n)
		}
		ids = append(ids, found)
	}
	return graph.Encode(stdout, answer(g, ids, min))
}
