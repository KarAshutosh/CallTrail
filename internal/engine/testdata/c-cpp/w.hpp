namespace ui { class Widget { public: Widget(int); virtual ~Widget(); virtual void draw(); void show() { draw(); } static Widget* make(); protected: int n; };
class Button : public Widget { public: Button() : Widget(3) {} void draw() override; }; }
