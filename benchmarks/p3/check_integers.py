"""核对五套编译器的 Wasm 与 LLVM 整数运算，包括值句柄边界和 i64 回绕。"""
from pathlib import Path
from random import Random
import os
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "native"))
from verify import CLI, EXE


def program():
    source = """struct Point {
    x: int
    y: int
}

fn calc(p: Point) {
    let a = p.x
    let b = p.y
    println((a + b) * (a - b), a & b, a | b, a ^ b)
    println(a < b, a <= b, a > b, a >= b, a == b, a != b)
}

fn main() {
"""
    rng = Random(267)
    edge = 1 << 30
    sign = 1 << 63
    limits = [-sign + 1, -edge - 1, -edge, -edge + 1, -1, 0, 1, edge - 1, edge, sign - 1]
    pairs = [(a, b) for a in limits for b in limits]
    pairs.extend((rng.randrange(1 - sign, sign), rng.randrange(1 - sign, sign)) for _ in range(80))
    expected = []
    for a, b in pairs:
        source += f"    calc(Point{{x: {a}, y: {b}}})\n"
        value = ((a + b) * (a - b) + sign) % (2 * sign) - sign
        expected.append(f"{value} {a & b} {a | b} {a ^ b}")
        expected.append(f"{a < b} {a <= b} {a > b} {a >= b} {a == b} {a != b}".lower())
    return source + "}\n", ("\n".join(expected) + "\n").encode()


def main():
    source, expected = program()
    with tempfile.TemporaryDirectory() as temp:
        for name, cli in CLI.items():
            for target in ("wasm", "native"):
                path = Path(temp) / name / target
                path.mkdir(parents=True)
                (path / "main.lang-go").write_text(source, encoding="utf-8")
                subprocess.run([*cli, "build", target], cwd=path, check=True, timeout=180)
                command = [path / ("out/main" + EXE)] if target == "native" else [
                    os.getenv("NODE", "node"), ROOT / "runtime/wasm/run.cjs", "out/main.wasm"
                ]
                got = subprocess.check_output(command, cwd=path, timeout=60)
                if got != expected:
                    raise AssertionError((name, target, "整数输出不一致"))
                print(name, target, "180 pairs OK", flush=True)


if __name__ == "__main__":
    main()
