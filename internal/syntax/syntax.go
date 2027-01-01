// Package syntax runs language parsers and gives read-only access to the
// syntax trees they produce.
package syntax

import (
	"context"
	"encoding/binary"
	"fmt"
	"sort"
)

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
	if ptr == 0 || !p.write(ptr, src) {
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
	raw, ok := p.read(at, n*16)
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
