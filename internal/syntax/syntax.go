// Package syntax runs language parsers and gives read-only access to the
// syntax trees they produce.
package syntax

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// Runtime hosts parser modules. A parser gets no files, network, clock or
// environment: only the source text it is handed.
type Runtime struct {
	rt wazero.Runtime
}

// NewRuntime caches compiled parsers under the user cache directory, because
// compiling a large grammar takes seconds and loading it again takes none.
func NewRuntime(ctx context.Context) (*Runtime, error) {
	cfg := wazero.NewRuntimeConfig().WithMemoryLimitPages(32768) // 2 GiB
	if dir, err := os.UserCacheDir(); err == nil {
		if cache, err := wazero.NewCompilationCacheWithDir(filepath.Join(dir, "calltrail")); err == nil {
			cfg = cfg.WithCompilationCache(cache)
		}
	}
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return nil, err
	}
	return &Runtime{rt}, nil
}

func (r *Runtime) Close(ctx context.Context) { r.rt.Close(ctx) }

// Grammar is a compiled parser. It is safe to share; each goroutine makes its
// own Parser from it.
type Grammar struct {
	rt     *Runtime
	mod    wazero.CompiledModule
	Kinds  []string // node kind by symbol id
	Fields []string // field name by field id
}

func (r *Runtime) Load(ctx context.Context, wasm []byte) (*Grammar, error) {
	mod, err := r.rt.CompileModule(ctx, wasm)
	if err != nil {
		return nil, fmt.Errorf("not a usable parser: %w", err)
	}
	g := &Grammar{rt: r, mod: mod}
	p, err := g.NewParser(ctx)
	if err != nil {
		return nil, err
	}
	defer p.Close(ctx)
	if v, err := p.call(ctx, "cw_abi"); err != nil || v != 1 {
		return nil, fmt.Errorf("parser interface version %d, want 1 (%v)", v, err)
	}
	if g.Kinds, err = p.names(ctx, "cw_symbol_count", "cw_symbol_name", 0); err != nil {
		return nil, err
	}
	if g.Fields, err = p.names(ctx, "cw_field_count", "cw_field_name", 1); err != nil {
		return nil, err
	}
	return g, nil
}

// Parser parses one file at a time.
type Parser struct {
	g   *Grammar
	mod api.Module
}

func (g *Grammar) NewParser(ctx context.Context) (*Parser, error) {
	cfg := wazero.NewModuleConfig().WithName("").WithStartFunctions("_initialize").
		WithStdout(io.Discard).WithStderr(io.Discard)
	mod, err := g.rt.rt.InstantiateModule(ctx, g.mod, cfg)
	if err != nil {
		return nil, fmt.Errorf("starting parser: %w", err)
	}
	return &Parser{g, mod}, nil
}

func (p *Parser) Close(ctx context.Context) { p.mod.Close(ctx) }

func (p *Parser) call(ctx context.Context, name string, args ...uint64) (uint32, error) {
	fn := p.mod.ExportedFunction(name)
	if fn == nil {
		return 0, fmt.Errorf("parser does not export %s", name)
	}
	out, err := fn.Call(ctx, args...)
	if err != nil || len(out) == 0 {
		return 0, err
	}
	return uint32(out[0]), nil
}

func (p *Parser) names(ctx context.Context, count, name string, first uint32) ([]string, error) {
	n, err := p.call(ctx, count)
	if err != nil {
		return nil, err
	}
	out := make([]string, first, n+first)
	for i := first; i < n+first; i++ {
		ptr, err := p.call(ctx, name, uint64(i))
		if err != nil {
			return nil, err
		}
		var s []byte
		for ptr != 0 {
			b, ok := p.mod.Memory().ReadByte(ptr)
			if !ok || b == 0 {
				break
			}
			s = append(s, b)
			ptr++
		}
		out = append(out, string(s))
	}
	return out, nil
}

// Node is one syntax node. Nodes are stored in source order, so the first
// child of node i is i+1 and its next sibling is at Next.
type Node struct {
	Kind  uint16
	Field uint16
	Start uint32
	End   uint32
	Next  uint32
	Named bool
	Error bool
}

type Tree struct {
	Src    []byte
	Nodes  []Node
	Kinds  []string
	Fields []string
	lines  []uint32
	shift  int // added to offsets to get positions in the enclosing file
}

func (p *Parser) Parse(ctx context.Context, src []byte) (*Tree, error) {
	ptr, err := p.call(ctx, "cw_alloc", uint64(len(src)))
	if err != nil {
		return nil, err
	}
	if ptr == 0 || !p.mod.Memory().Write(ptr, src) {
		return nil, fmt.Errorf("parser is out of memory")
	}
	at, err := p.call(ctx, "cw_parse", uint64(ptr), uint64(len(src)))
	if err != nil {
		return nil, err
	}
	if at == 0 {
		return nil, fmt.Errorf("parser returned no tree")
	}
	n, err := p.call(ctx, "cw_node_count")
	if err != nil {
		return nil, err
	}
	raw, ok := p.mod.Memory().Read(at, n*16)
	if !ok {
		return nil, fmt.Errorf("parser returned an invalid tree")
	}
	t := &Tree{Src: src, Nodes: make([]Node, n), Kinds: p.g.Kinds, Fields: p.g.Fields}
	for i := range t.Nodes {
		b := raw[i*16:]
		next := binary.LittleEndian.Uint32(b[12:])
		nd := Node{
			Kind:  binary.LittleEndian.Uint16(b),
			Field: binary.LittleEndian.Uint16(b[2:]),
			Start: binary.LittleEndian.Uint32(b[4:]),
			End:   binary.LittleEndian.Uint32(b[8:]),
			Next:  next & 0x3fffffff,
			Named: next&0x80000000 != 0,
			Error: next&0x40000000 != 0,
		}
		// Parsers come from add-on files, so their output is checked, not trusted.
		if nd.Next <= uint32(i) || nd.Next > n || nd.Start > nd.End || int(nd.End) > len(src) ||
			int(nd.Field) >= len(t.Fields) && nd.Field != 0 {
			return nil, fmt.Errorf("parser returned an invalid tree")
		}
		t.Nodes[i] = nd
	}
	if _, err := p.call(ctx, "cw_free", uint64(ptr)); err != nil {
		return nil, err
	}
	t.lines = append(t.lines, 0)
	for i, c := range src {
		if c == '\n' {
			t.lines = append(t.lines, uint32(i+1))
		}
	}
	return t, nil
}

// Embed marks t as a fragment of outer: offsets in t plus shift are offsets in
// outer, and positions are reported against outer.
func (t *Tree) Embed(outer *Tree, shift int) { t.lines, t.shift = outer.lines, shift }

// Text returns the source text of node i.
func (t *Tree) Text(i int32) string { n := t.Nodes[i]; return string(t.Src[n.Start:n.End]) }

// KindName returns "" for unknown kinds such as syntax errors.
func (t *Tree) KindName(i int32) string {
	if k := int(t.Nodes[i].Kind); k < len(t.Kinds) {
		return t.Kinds[k]
	}
	return ""
}

func (t *Tree) FieldName(i int32) string { return t.Fields[t.Nodes[i].Field] }

// Position returns the 1-based line and byte column of an offset.
func (t *Tree) Position(offset uint32) (line, col int) {
	o := int(offset) + t.shift
	if o < 0 {
		o = 0
	}
	l := sort.Search(len(t.lines), func(i int) bool { return int(t.lines[i]) > o })
	return l, o - int(t.lines[l-1]) + 1
}

// Children calls f for each direct child until f returns false.
func (t *Tree) Children(i int32, f func(c int32) bool) {
	for c, end := i+1, int32(t.Nodes[i].Next); c < end; c = int32(t.Nodes[c].Next) {
		if !f(c) {
			return
		}
	}
}
