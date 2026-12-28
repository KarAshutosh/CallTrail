package main

import (
	st "ex.com/g/store"
	"fmt"
	"net/http"
)

type Store interface {
	Get(k string) string
	Close()
}
type H func(string) string

func (h H) Do(s string) string { return h(s) }

type srv struct {
	s Store
	*logger
	hs map[string]H
}
type logger struct{}

func (l *logger) Log(m string) { fmt.Println(m) }
func up(s string) string       { return s }
func (s *srv) handle(w http.ResponseWriter, r *http.Request) {
	s.Log("x")
	s.s.Get("k")
	s.hs["up"]("a")
	for _, h := range s.hs {
		h.Do("z")
	}
}
func new2() (*srv, error) { return &srv{s: st.New(), hs: map[string]H{"up": up}}, nil }
func main() {
	x, err := new2()
	if err != nil {
		panic(err)
	}
	http.HandleFunc("/", x.handle)
	defer func() { x.s.Close() }()
	var s Store = &st.Mem{}
	s.Close()
	H(up).Do("q")
	go Map[int](nil)
}
func Map[T any](x []T) {}
