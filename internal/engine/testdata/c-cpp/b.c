#include "ops.h"
static int my_open(int z) { return z; }
int do_call(int x) { return my_open(x); }
