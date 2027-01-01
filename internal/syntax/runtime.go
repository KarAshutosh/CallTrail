//go:build !js

package syntax

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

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

func (p *Parser) write(at uint32, b []byte) bool { return p.mod.Memory().Write(at, b) }

func (p *Parser) read(at, n uint32) ([]byte, bool) { return p.mod.Memory().Read(at, n) }
