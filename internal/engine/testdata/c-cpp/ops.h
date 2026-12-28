struct ops { const char *n; int (*open)(int); void (*close)(void); };
int run(struct ops *o);
#define CALL(x) do_call((x))
int do_call(int);
