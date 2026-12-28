from functools import partial


class Lock:
    def __enter__(self):
        return self

    def __exit__(self, *args):
        pass

    def held(self):
        pass


class Money:
    def __add__(self, other):
        return self

    def __len__(self):
        return 1


class Account:
    @property
    def total(self):
        return 0

    @total.setter
    def total(self, value):
        pass

    @classmethod
    def make(cls):
        return cls()


class Savings(Account):
    def __init__(self):
        super().__init__()


def job(x):
    pass


def main(**kwargs):
    with Lock() as lock:
        lock.held()
    Money() + Money()
    len(Money())
    a = Account()
    a.total
    a.total = 3
    Savings.make()
    partial(job, 1)()
    kwargs["f"]()
    list(map(job, [1]))
    getattr(lock, "held")()


main(f=job)
