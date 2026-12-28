package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"calltrail/internal/graph"
	"calltrail/internal/pack"
)

func cli(args ...string) (string, string, error) {
	var out, errOut bytes.Buffer
	err := run(context.Background(), args, &out, &errOut)
	return out.String(), errOut.String(), err
}

func project(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CALLTRAIL_LANGUAGES", "packs")
	os.WriteFile(filepath.Join(dir, "a.py"), []byte("def c(): pass\ndef b(): c()\ndef a(): b()\na()\n"), 0o644)
	return dir
}

func TestQueries(t *testing.T) {
	dir := project(t)
	saved := filepath.Join(dir, "graph.json")
	if _, msg, err := cli("scan", dir, "-o", saved); err != nil || !strings.Contains(msg, "1 files, 4 functions, 3 calls: 3 resolved") {
		t.Fatalf("scan: %v %s", err, msg)
	}
	steps := func(args ...string) string {
		t.Helper()
		out, _, err := cli(args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		var ss []graph.Step
		if err := json.Unmarshal([]byte(out), &ss); err != nil {
			t.Fatalf("%v: %v in %s", args, err, out)
		}
		var b []string
		for _, s := range ss {
			b = append(b, strings.TrimPrefix(s.From, "a.py#")+">"+strings.TrimPrefix(s.To, "a.py#"))
		}
		return strings.Join(b, " ")
	}
	for _, tt := range []struct {
		want string
		args []string
	}{
		{"b>c", []string{"callers", "c", dir}},
		{"b>c a>b <module>>a", []string{"callers", "c", "-depth", "0", "-graph", saved}},
		{"a>b", []string{"callees", "a.py#a", "-graph", saved}},
		{"a>b b>c", []string{"path", "a", "c", "-graph", saved}},
		{"", []string{"path", "c", "a", "-graph", saved}},
		{"", []string{"callers", "c", "-min", "rule", "-graph", saved}},
	} {
		if got := steps(tt.args...); got != tt.want {
			t.Errorf("%v: got %q, want %q", tt.args, got, tt.want)
		}
	}
	if _, _, err := cli("callers", "nothing", "-graph", saved); err == nil {
		t.Error("an unknown function must be an error")
	}
}

func TestRulesFileIsRead(t *testing.T) {
	dir := project(t)
	os.Mkdir(filepath.Join(dir, "calltrail"), 0o755)
	file := filepath.Join(dir, "calltrail", "rules.yaml")
	os.WriteFile(file, []byte("version: 1\r\nrules:\r\n  - id: not-really\r\n    remove: {from: 'a.py#b', to: 'a.py#c'}\r\n"), 0o644)
	out, _, err := cli("callers", "c", dir)
	if err != nil || strings.TrimSpace(out) != "[]" {
		t.Errorf("got %s, %v", out, err)
	}
	os.WriteFile(file, []byte("version: 1\nrules:\n  - {id: stale, remove: {to: 'gone.py#x'}}\n"), 0o644)
	if _, msg, err := cli("scan", dir, "-strict"); !errors.Is(err, errUnused) || !strings.Contains(msg, "stale") {
		t.Errorf("got %v %s", err, msg)
	}
}

// A language file must work the same as the folder it was made from.
func TestPack(t *testing.T) {
	dir := project(t)
	want, _, err := cli("scan", dir)
	if err != nil {
		t.Fatal(err)
	}
	langs := t.TempDir()
	if _, _, err := cli("pack", "packs/python", filepath.Join(langs, "python"+pack.Extension)); err != nil {
		t.Fatal(err)
	}
	got, _, err := cli("scan", dir, "-languages", langs)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("a packed language gives another result")
	}
}

func TestWrongUsage(t *testing.T) {
	project(t)
	for _, args := range [][]string{{}, {"fly"}, {"callers"}, {"scan", "a", "b"}, {"scan", "-nope"}, {"callers", "x", "-min", "sure"}} {
		var u usageError
		if _, _, err := cli(args...); !errors.As(err, &u) {
			t.Errorf("%v: got %v, want a usage error", args, err)
		}
	}
	if _, _, err := cli("scan", "does-not-exist"); err == nil {
		t.Error("a missing folder must be an error")
	}
}
