"""用 Wasmtime 原生组件接口封装同一个核心模块，启用 WASI Preview 2。"""
from pathlib import Path
import sys
import wasmtime as wt
from wasmtime import component

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parents[2] / "runtime/wasm"))
from component_link import link


def wrap(guest: bytes, driver: bytes) -> bytes:
    template = wt.wat2wasm((HERE / 'component.wat').read_text(encoding='utf-8'))
    return link(template, guest, driver)


def instantiate(engine, compiled):
    store = wt.Store(engine)
    store.set_wasi(wt.WasiConfig())
    linker = component.Linker(engine)
    linker.add_wasip2()
    instance = linker.instantiate(store, compiled)
    funcs = {k: instance.get_func(store, k) for k in ('checkout', 'batch', 'measure', 'pages')}

    def invoke(name, *args):
        fn = funcs[name]
        value = fn(store, *args)
        fn.post_return(store)
        return value

    return invoke


def check(engine, compiled, fixtures, name):
    import time
    from statistics import median

    def equal(got, want, key):
        if got != want:
            raise AssertionError(f'{name} {key}: got {got}, want {want}')

    def sample(n, fun):
        times = []
        for _ in range(8):
            start = time.perf_counter_ns()
            for _ in range(n):
                fun()
            times.append((time.perf_counter_ns() - start) / (1e6 * n))
        return median(times[1:])

    def code(value):
        if isinstance(value, str):
            return -1 - fixtures['errors'].index(value)
        if value < 0:
            raise AssertionError(f'{name} 非法成功金额 {value}')
        return value

    init = sample(1, lambda: instantiate(engine, compiled))
    call = instantiate(engine, compiled)
    pages = call('pages')
    count = 0
    for label, items, coupons, due in fixtures['samples']:
        equal(code(call('checkout', list(map(tuple, items)), list(map(tuple, coupons)))), due, label)
        count += 1

    _, items, coupons, due = fixtures['samples'][0]
    rows, discounts = list(map(tuple, items)), list(map(tuple, coupons))

    def single():
        equal(code(call('checkout', rows, discounts)), due, '单笔')

    single()
    equal(call('checkout', [(1, 3, 1)], discounts), 'NO_STOCK', '缺货传播')
    single()
    batch, runs = fixtures['batch'], fixtures['runs']
    groups = []
    for group in fixtures['groups']:
        n, answers = group['n'], group['answers']
        goods, offers = list(map(tuple, group['items'])), list(map(tuple, group['coupons']))
        groups.append((goods, offers, group['timed']))
        total = 0
        for i in range(0, len(answers), batch):
            k = min(batch, len(answers) - i)
            values = call('batch', goods, offers, i, k)
            equal(len(values), k, '输出数量')
            for j, value in enumerate(values):
                got = code(value)
                order = i + j
                if got != answers[order]:
                    qty = 13 if order % 53 == 0 else 1 + order % 9
                    equal(got, answers[order], f'fixtures.json n={n} order={order} row={order % n} qty={qty}')
                total += got
                count += 1
        equal(total, group['total'], '批量总和')
        equal(goods, list(map(tuple, group['items'])), '输入副本')
        count += 1
    equal(count, 78255, '输出项数')

    def measure():
        for goods, offers, total in groups:
            equal(call('measure', goods, offers, 0, batch, runs), total, '计时校验和')

    report = dict(count=count, initMs=init, singleMs=sample(40, single), batchMs=sample(1, measure), pages=pages)
    equal(call('pages'), pages, '临时内存稳定')
    return report
