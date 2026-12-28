package com.acme;
abstract class Base { Base(int x) {} void hook() { tmpl(); } void tmpl() {} }
interface Repo { void save(String s); }
class Sql implements Repo { public void save(String s) { } }
interface Shape { double area(); }
record Sq(double w) implements Shape { public double area() { return w; } }
class Util { static int twice(int x) { return x*2; } }
enum Kind { ONE(1), TWO(2); Kind(int i) {} void go() {} }
