#include "w.hpp"
#include <memory>
#include <vector>
using namespace ui;
Widget::Widget(int x) { n = x; }
void Widget::draw() { helper(); }
namespace ui { void Button::draw() { show(); } Widget* Widget::make() { return new Button(); } }
void helper2(std::unique_ptr<Widget> w) { w->draw(); auto l = [&](int i) { w->show(); }; l(1); }
int go() { Button b; b.show(); ui::Widget::make()->draw(); std::vector<Widget*> v; v[0]->draw(); for (auto x : v) x->show(); Widget q(1); return 0; }
