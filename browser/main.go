//go:build js

// Command browser is calltrail for web pages and workers. It reads files that
// the page hands over and sends nothing anywhere. calltrail.js loads it.
package main

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"syscall/js"
	"testing/fstest"

	"calltrail/internal/engine"
	"calltrail/internal/graph"
	"calltrail/internal/pack"
	"calltrail/internal/rules"
	"calltrail/internal/syntax"
)

func bytesOf(v js.Value) []byte {
	b := make([]byte, v.Length())
	js.CopyBytesToGo(b, v)
	return b
}

// scan takes [[path, Uint8Array]...], [[name, Uint8Array]...] with the language
// files, and the text of a rules file. It returns the graph as JSON in bytes.
func scan(args []js.Value) (out []byte, err error) {
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("%v", x)
		}
	}()
	ctx := context.Background()
	files := fstest.MapFS{}
	for i := 0; i < args[0].Length(); i++ {
		f := args[0].Index(i)
		files[f.Index(0).String()] = &fstest.MapFile{Data: bytesOf(f.Index(1)), Mode: 0o644}
	}
	var packs []*pack.Pack
	for i := 0; i < args[1].Length(); i++ {
		f := args[1].Index(i)
		p, err := pack.OpenBytes(f.Index(0).String(), bytesOf(f.Index(1)))
		if err != nil {
			return nil, err
		}
		packs = append(packs, p)
	}
	sort.Slice(packs, func(i, j int) bool { return packs[i].Name < packs[j].Name })
	text := []byte(args[2].String())
	if len(text) == 0 {
		text = []byte("version: 1\nrules: []\n")
	}
	rf, err := rules.Parse(text)
	if err != nil {
		return nil, err
	}
	rt, err := syntax.NewRuntime(ctx)
	if err != nil {
		return nil, err
	}
	g, err := engine.Scan(ctx, engine.Options{Files: files, Packs: packs, Rules: rf, Tool: graph.Version, Runtime: rt})
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	err = graph.Encode(&b, g)
	return b.Bytes(), err
}

func main() {
	js.Global().Set("calltrailScan", js.FuncOf(func(_ js.Value, args []js.Value) any {
		b, err := scan(args)
		if err != nil {
			return err.Error()
		}
		u := js.Global().Get("Uint8Array").New(len(b))
		js.CopyBytesToJS(u, b)
		return u
	}))
	js.Global().Get("calltrailReady").Invoke()
	select {}
}
