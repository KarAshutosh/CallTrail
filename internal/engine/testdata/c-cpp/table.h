typedef int dispatch_fn(int);
struct ssh { int x; dispatch_fn *dispatch[10]; };
void set(struct ssh *, int, dispatch_fn *);
