#include "table.h"
static int handler(int x) { return x; }
int init(struct ssh *s) { set(s, 3, &handler); return 0; }
int run3(int n) { int (*tab[3])(int); tab[n] = handler; int (**q)(int) = tab; return (*q[1])(2); }
