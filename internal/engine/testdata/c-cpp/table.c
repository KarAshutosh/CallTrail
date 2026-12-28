#include "table.h"
void set(struct ssh *ssh, int t, dispatch_fn *fn) { ssh->dispatch[t] = fn; }
int run(struct ssh *ssh, int t) { return (*ssh->dispatch[t])(1); }
struct plain { int (*tab[4])(int); };
int run2(struct plain *p) { return p->tab[1](2); }
static int h2(int x) { return x; }
void set2(struct plain *p) { p->tab[1] = h2; p->tab[2] = &h2; }
