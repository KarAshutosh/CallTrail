package com.acme;
import java.util.*;
import static com.acme.Util.twice;
public class A extends Base implements Runnable {
  private final Repo repo; List<Shape> shapes = new ArrayList<>();
  A(Repo repo) { super(1); this.repo = repo; }
  public void run() { repo.save("x"); hook(); twice(2); for (Shape s : shapes) s.area(); shapes.get(0).area();
    shapes.forEach(s -> s.area()); shapes.stream().map(Shape::area).forEach(this::use); new Thread(() -> log()).start();
    Repo r = new Repo() { public void save(String s) { log(); } }; r.save("q"); String.valueOf(1); over(1); over("a", 2); Kind.ONE.go(); }
  void use(Object o) {} void log() {} void over(int a) {} void over(String a, int b) {}
  static class In { void f() { new A(null).run(); } }
}
