package syntax

import (
	"context"
	"fmt"
	"syscall/js"
)

// Runtime lets the browser run the parsers. They are WebAssembly, and running
// them with the WebAssembly engine of this program would be a hundred times slower.
// A parser gets no files, network, clock or environment here either.
type Runtime struct{}

func NewRuntime(ctx context.Context) (*Runtime, error) { return &Runtime{}, nil }
func (r *Runtime) Close(ctx context.Context)           {}

type Grammar struct {
	mod    js.Value
	Kinds  []string
	Fields []string
}

func (r *Runtime) Load(ctx context.Context, wasm []byte) (g *Grammar, err error) {
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("not a usable parser: %v", x)
		}
	}()
	u := js.Global().Get("Uint8Array").New(len(wasm))
	js.CopyBytesToJS(u, wasm)
	g = &Grammar{mod: js.Global().Get("WebAssembly").Get("Module").New(u)}
	p, err := g.NewParser(ctx)
	if err != nil {
		return nil, err
	}
	if v, err := p.call(ctx, "cw_abi"); err != nil || v != 1 {
		return nil, fmt.Errorf("parser interface version %d, want 1 (%v)", v, err)
	}
	if g.Kinds, err = p.names(ctx, "cw_symbol_count", "cw_symbol_name", 0); err != nil {
		return nil, err
	}
	g.Fields, err = p.names(ctx, "cw_field_count", "cw_field_name", 1)
	return g, err
}

type Parser struct {
	g  *Grammar
	ex js.Value
}

// nothing answers what a parser asks of its system, such as writing to a file.
var nothing = js.FuncOf(func(js.Value, []js.Value) any { return 0 })

func (g *Grammar) NewParser(ctx context.Context) (*Parser, error) {
	im := js.Global().Get("Object").New()
	l := js.Global().Get("WebAssembly").Get("Module").Call("imports", g.mod)
	for i := 0; i < l.Length(); i++ {
		m, n := l.Index(i).Get("module").String(), l.Index(i).Get("name").String()
		if im.Get(m).IsUndefined() {
			im.Set(m, js.Global().Get("Object").New())
		}
		im.Get(m).Set(n, nothing)
	}
	p := &Parser{g, js.Global().Get("WebAssembly").Get("Instance").New(g.mod, im).Get("exports")}
	if f := p.ex.Get("_initialize"); !f.IsUndefined() {
		f.Invoke()
	}
	return p, nil
}

func (p *Parser) Close(ctx context.Context) {}

func (p *Parser) call(ctx context.Context, name string, args ...uint64) (out uint32, err error) {
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("%v", x)
		}
	}()
	a := make([]any, len(args))
	for i, v := range args {
		a[i] = float64(v)
	}
	r := p.ex.Call(name, a...)
	if r.Type() != js.TypeNumber {
		return 0, nil
	}
	return uint32(int64(r.Float())), nil
}

// mem is the memory of the parser. It has to be asked for again after every
// call, because memory that has grown is a new object.
func (p *Parser) mem(at, n uint32) js.Value {
	return js.Global().Get("Uint8Array").New(p.ex.Get("memory").Get("buffer"), at, n)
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
		s := []byte{}
		if ptr != 0 {
			m := js.Global().Get("Uint8Array").New(p.ex.Get("memory").Get("buffer"))
			end := m.Call("indexOf", 0, ptr).Int()
			s = make([]byte, end-int(ptr))
			js.CopyBytesToGo(s, m.Call("subarray", ptr, end))
		}
		out = append(out, string(s))
	}
	return out, nil
}

func (p *Parser) write(at uint32, b []byte) bool {
	return js.CopyBytesToJS(p.mem(at, uint32(len(b))), b) == len(b)
}

func (p *Parser) read(at, n uint32) ([]byte, bool) {
	b := make([]byte, n)
	return b, js.CopyBytesToGo(b, p.mem(at, n)) == int(n)
}
