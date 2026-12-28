package store

type Mem struct{}

func New() *Mem                    { return &Mem{} }
func (m *Mem) Get(k string) string { return "" }
func (m *Mem) Close()              {}

type Half struct{}

func (m *Half) Close() {}
