class Base:
    def connect(self): return self.open()
    def open(self): pass
class Pg(Base):
    def __init__(self, url): self.url = url
    def open(self): return helper()
def helper(): return 1
