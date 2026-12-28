#include "ops.h"
#include <stdio.h>
static int my_open(int f) { return CALL(f); }
static void my_close(void) { printf("x"); }
static struct ops o1 = { .open = my_open, .close = my_close };
static struct ops tab[] = { { "a", my_open, my_close }, { "b", 0, my_close } };
typedef int (*cb_t)(int);
int run(struct ops *o) { cb_t f = my_open; f(1); o->open(1); tab[0].close(); return do_call(2); }
int main(void) { return run(&o1); }
