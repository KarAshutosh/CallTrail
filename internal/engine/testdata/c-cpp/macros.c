#include "x.h"
struct q {
	int n;
	TAILQ_HEAD(, item) items;
	void (*cb)(int);
};
static void on_cb(int x) {}
void wire(struct q *q) { q->cb = on_cb; }
void fire(struct q *q) { q->cb(1); }
