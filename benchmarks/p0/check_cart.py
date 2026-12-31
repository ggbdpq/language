"""把同一份购物车和逐单检查输入编译为 LLVM 原生程序和带运行时的 Wasm 程序。"""

import json
import os
import subprocess
import sys
import tempfile
from itertools import zip_longest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CART = ROOT / "benchmarks/cart"
NODE = os.getenv("NODE", "node")
sys.path.insert(0, str(ROOT / "native"))
from verify import CLI, EXE


def program(data):
    src = (CART / "main.lang-go").read_text(encoding="utf-8")
    errors = "".join(f'            "{s}" => -{i}\n' for i, s in enumerate(data["errors"], 1))
    src += """
fn cost(items: [Item], coupons: [Coupon]): int {
    return match checkout(items, coupons) {
        Ok(n) => n
        Err(e) => match e.msg {
""" + errors + """
            _ => -999
        }
    }
}

fn rows(n: int, x: Item): [Item] {
    var xs: [Item] = []
    for i in 0..n { push(xs, x) }
    return xs
}

fn batch(n: int) {
    var items: [Item] = []
    for i in 0..n {
        push(items, Item{price:(i*73+129)%700+20, qty:1+i%4, stock:12})
    }
    let coupons = [Coupon{kind:1, minimum:1000, value:1250}, Coupon{kind:2, minimum:5000, value:800}]
    var total = 0
    for i in 0..(n*9*53) {
        let j = i % n
        items[j].qty = if i % 53 == 0 { 13 } else { 1 + i % 9 }
        let due = cost(items, coupons)
        total += due
        println(due)
        items[j].qty = 1 + j % 4
    }
    println(total)
}

fn main() {
    let emptyItems: [Item] = []
    let emptyCoupons: [Coupon] = []
"""
    expected = []
    for _, items, coupons, answer in data["samples"]:
        xs = ["Item{price:%s,qty:%s,stock:%s}" % tuple(x) for x in items]
        cs = ["Coupon{kind:%s,minimum:%s,value:%s}" % tuple(x) for x in coupons]
        a = "[" + ",".join(xs) + "]" if xs else "emptyItems"
        if len(xs) > 1 and len(set(xs)) == 1:
            a = f"rows({len(xs)}, {xs[0]})"
        b = "[" + ",".join(cs) + "]" if cs else "emptyCoupons"
        src += f"    println(cost({a}, {b}))\n"
        expected.append(answer)
    for group in data["groups"]:
        src += f'    batch({group["n"]})\n'
        expected.extend(group["answers"])
        expected.append(group["total"])
    return src + "}\n", "".join(f"{n}\n" for n in expected).encode()


def main():
    with tempfile.TemporaryDirectory() as tmp:
        path = Path(tmp)
        fixture = path / "fixtures.json"
        subprocess.run([NODE, CART / "wasm/fixtures.mjs", fixture], check=True)
        src, expected = program(json.loads(fixture.read_text(encoding="utf-8")))
        for name, cli in CLI.items():
            for target in ("native", "wasm"):
                work = path / name / target
                work.mkdir(parents=True)
                (work / "main.lang-go").write_text(src, encoding="utf-8")
                subprocess.run([*cli, "build", target], cwd=work, check=True, timeout=180)
                cmd = [work / ("out/main" + EXE)] if target == "native" else [
                    NODE, ROOT / "runtime/wasm/run.cjs", "out/main.wasm"
                ]
                result = subprocess.run(cmd, cwd=work, stdout=subprocess.PIPE, check=True, timeout=300)
                if result.stdout != expected:
                    pairs = zip_longest(result.stdout.splitlines(True), expected.splitlines(True))
                    mismatch = next((i, a, b) for i, (a, b) in enumerate(pairs, 1) if a != b)
                    raise AssertionError((name, target, mismatch))
                print(name, target, len(expected.splitlines()), "OK", flush=True)


if __name__ == "__main__":
    main()
