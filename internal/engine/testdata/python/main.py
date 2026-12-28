from app.db import Pg, helper as h
import app.db as d
import os
def deco(f):
    def wrap(*a): return f(*a)
    return wrap
@deco
def run(cb):
    p = Pg("x"); p.connect(); cb(); d.helper()
    os.path.join("a")
    unknown_thing.go()
handlers = {"a": h, "b": lambda: run(h)}
def dispatch(k): handlers[k]()
run(h)
for f in [h, dispatch]: f(1)
