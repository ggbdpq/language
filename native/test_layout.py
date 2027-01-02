"""严格 ARM64：字段顺序、迭代快照与回收后的 Result 载荷。"""
from pathlib import Path
from tempfile import TemporaryDirectory

from test_p4 import ARM, CLI, native, run, same

SOURCE = """struct Row {
    price: int
    qty: int
}
fn total(rows: [Row]): Result[int, error] {
    var sum = 0
    for row in rows { sum += row.price * row.qty }
    return Ok(sum)
}
fn failure(): Result[int, error] { return Err(err("kept")) }
fn prefix(xs: [Row]): int {
    var acc = 11
    for r in xs {
        if r.qty < 1 || r.price == 0 { return acc }
        acc += r.price * r.qty
    }
    return acc
}
fn scalar() {
    var xs = [1, 2]
    let original = xs
    xs = [9]
    var n = 9223372036854775807
    for i in 0..2048 {
        n += 1
        let scratch = [i, i]
    }
    println(n, original[0], xs[0])
}
fn success(): Result[int, error] { return Ok(100) }
fn guarded(start: Result[int, error], xs: [Row]): Result[int, error] {
    var net = start?
    for r in xs {
        if r.price < 0 || r.qty < 1 || r.qty > 100 { return Ok(r.qty) }
        let cut = net * r.qty / 100
        net -= if cut > r.price { r.price } else { cut }
    }
    return Ok(net)
}
fn produce(n: int): Result[int, error] {
    if n == 7 { return Err(err("seven")) }
    return Ok(n)
}
fn transit(n: int): Result[int, error] {
    var v = produce(n)?
    v += 1
    return Ok(v)
}
fn consume(n: int): int {
    return match transit(n) {
        Ok(v) => v
        Err(e) => -9
    }
}
fn limit(n: int): int {
    println(n)
    return n
}
fn ranges() {
    var stop = 5
    var sum = 0
    for i in limit(-3)..limit(stop) {
        stop = 0
        if i == 1 { continue }
        if i == 4 { break }
        sum += i % 3
    }
    for i in 5..2 { sum += i }
    println(sum)
    for i in 9223372036854775806..9223372036854775807 { println(i) }
    let xs = [Row{price: 2, qty: 1}]
    if len(xs) == 0 || len(xs) > 9 { return }
    let alias = xs
    push(alias, Row{price: 3, qty: 2})
    var n = 0
    for r in xs { n += r.price }
    println(n)
}
fn guardedDot(xs: [Row]): int {
    var n = 9
    for r in xs {
        if r.price < 1 || r.price > 1000000 { break }
        if r.qty > r.price { continue }
        n += r.price * r.qty
    }
    return n
}
fn main() {
    println(guardedDot([Row{price: 4, qty: 3}, Row{price: 5, qty: 6}, Row{price: 2, qty: 2}]))
    println(guardedDot([Row{price: 1000001, qty: 3}, Row{price: 2, qty: 2}]))
    ranges()
    println(consume(7), consume(3), transit(3))
    println(consume(4611686018427387903), consume(-4611686018427387904), consume(9223372036854775807))
    let discounts = [Row{price: 12, qty: 25}, Row{price: 99, qty: 50}]
    println(guarded(success(), discounts))
    println(guarded(success(), [Row{price: -1, qty: 37}]))
    println(match guarded(failure(), discounts) {
        Ok(n) => "lost"
        Err(e) => e.msg
    })
    scalar()
    var guard = [Row{price: 2, qty: 3}, Row{price: 0, qty: 4}, Row{price: 5, qty: 6}]
    println(prefix(guard))
    var sum = 7
    for r in guard {
        if r.price == 0 { continue }
        sum += r.price * r.qty
    }
    println(sum)
    guard[1].price = 9223372036854775807
    println(prefix(guard))
    var rows = [Row{price: 3, qty: 2}, Row{price: 5, qty: 4}]
    println(total(rows))
    for row in rows {
        rows[0].price = 9
        rows[1].price = 7
        println(row.price)
    }
    println(total(rows))
    var packed: [Row] = []
    let alias = packed
    for i in 0..4097 { push(packed, Row{price: i, qty: 2}) }
    alias[4096].qty += 1
    var extra = Row{price: 5, qty: 7}
    push(packed, extra)
    extra.price = 99
    println(len(alias), total(packed), alias[4097].price)
    let wide = [Row{price: 9223372036854775807, qty: 2}]
    println(total(wide))
    let snapshot = packed[4096]
    alias[4096].qty = 9
    println(snapshot.qty, packed[4096].qty)
    var saved = total(rows)
    for i in 0..3000 {
        if i == 1 { saved = failure() }
        let next = total(rows)
    }
    println(match saved {
        Ok(n) => "lost"
        Err(e) => e.msg
    })
}
"""

if __name__ == "__main__":
    if not ARM:
        raise SystemExit("requires Darwin ARM64")
    for host, cli in CLI.items():
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "main.lang-go").write_text(SOURCE, encoding="utf-8")
            native(cli, root, True)
            exe = root / "out/main"
            run(["/usr/bin/codesign", "--verify", "--strict", exe], root)
            binary = exe.read_bytes()
            if b"_lg_v_fold_" in binary or b"_lg_v_scan_begin\0" not in binary or b"_lg_v_scan_int\0" in binary:
                raise AssertionError(f"{host}: expected direct row loads")
            if b"_lg_v_mark\0" in binary or b"_lg_v_heap_top\0" not in binary or b"_lg_v_snapshot\0" not in binary:
                raise AssertionError(f"{host}: expected direct heap mark and compact snapshot")
            same(run([exe], root), b"25\n9\n-3\n5\n-1\n9223372036854775806\n5\n-9 4 Ok(4)\n4611686018427387904 -4611686018427387903 -9223372036854775808\nOk(44)\nOk(37)\nkept\n-9223372036854773761 1 9\n17\n43\n43\nOk(26)\n3\n7\nOk(46)\n4098 Ok(16785443) 5\nOk(-2)\n3 9\nkept\n", host)
            print(host, "layout OK")
