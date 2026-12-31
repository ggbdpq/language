"""五个独立 JS 种子 → 同一原生核心。只认实际执行结果，不接受跳过。"""
from hashlib import sha256
from pathlib import Path
import os
import subprocess
import sys
import tempfile

EXE = ".exe" if os.name == "nt" else ""
HERE = Path(__file__).resolve().parent
IMPL = HERE.parent / "impls"
os.environ["LANG_GO_NATIVE_HOME"] = str(HERE)
os.environ["PYTHONPATH"] = str(IMPL / "python/src") + os.pathsep + os.getenv("PYTHONPATH", "")
CLI = {
    "go": [os.getenv("LANG_GO", "lang-go")],
    "typescript": ["node", IMPL / "typescript/dist/cli/main.js"],
    "python": [sys.executable, "-c", "from lang_py.cli.main import main; raise SystemExit(main())"],
    "rust": [os.getenv("LANG_RS", IMPL / "rust/target/debug/lang-cli")],
    "csharp": ["dotnet", IMPL / "csharp/src/Lang.Cli/bin/Release/net10.0/Lang.Cli.dll"],
}


def run(cmd, cwd, status=0, input_data=None, error=""):
    r = subprocess.run(cmd, cwd=cwd, capture_output=True, input=input_data, timeout=180)
    if r.returncode != status or error.encode() not in r.stderr:
        raise AssertionError((cmd, r.returncode, r.stdout[:500], r.stderr[:1000]))
    return r.stdout


def same(a, b, key):
    if a != b:
        raise AssertionError((key, str(a)[:250], str(b)[:250]))


divide = "fn div(x: int, d: int): int requires d > 0 { return x / d }\n"
bad = {
    "constant": (divide + "fn main() { println(div(42, 0)) }", "requires unproved"),
    "unproved": (divide + "fn f(n: int): int { return div(1, n) }", "requires unproved"),
    "reassign": (divide + "fn f(x: int): int {\nvar n = x\nif n > 0 {\nn = 0\nreturn div(1, n)\n}\nreturn 0\n}", "requires unproved"),
    "join": (divide + "fn f(b: bool): int {\nvar n = 1\nif b { n = 0 }\nreturn div(1, n)\n}", "requires unproved"),
    "loop": (divide + "fn f(): int {\nvar n = 1\nwhile n >= 0 {\ndiv(1, n)\nn = 0\n}\nreturn 0\n}", "requires unproved"),
    "wrong-order": ("fn f(i: int, n: int): int requires i < n { return i }\nfn main() { f(5, 5) }", "requires unproved"),
    "post": ("fn f(): int ensures result > 0 { return -5 }", "ensures unproved"),
    "early": ("fn f(b: bool): int ensures result > 0 {\nif b { return 0 }\nreturn 1\n}", "ensures unproved"),
    "wrap": ("fn f(x: int): int ensures result > x { return x + 1 }", "ensures unproved"),
    "immutable": ("fn main() {\nlet x = 1\nx = 2\n}", "immutable"),
    "type": ("fn main() { println(1 + true) }", "expected int"),
    "truncated": ("fn main() {", "unexpected EOF"),
    "missing": ("fn main() { notDeclared() }", "missing argument"),
}
traps = {
    'println(1 / 0)': 'division by zero',
    'println([2, 3][0] / 0)': 'division by zero',
    'println([1][2])': 'index out of bounds',
    'println({"x": 1}["y"])': 'missing key',
    'println(jsonParse("[1,]"))': 'invalid JSON',
    'println(jsonStringify({1: "x"}))': 'JSON object key must be string',
}


def workload(name):
    path = HERE.parent / "benchmarks" / name
    return ((path / "main.lang-go").read_text(encoding="utf-8"),
            (path / "stdout.txt").read_text(encoding="utf-8"))


static_case = workload("p3")
checks = [
    ((HERE / "example/main.lang-go").read_text(), "42 1 0\n"),
    workload("p0"),
    workload("p1"),
    workload("p2"),
    workload("p4"),
    static_case,
    ("""fn add(x: int, b: int): int => x + b
fn index(i: int, n: int): int requires i >= 0, i < n { return i }
fn main() {
    let n = 5
    var sum = 0
    for i in 0..n {
        if i == 2 { continue }
        sum += index(i, n)
    }
    sum |> add(34) |> println
}
""", "42\n"),
    ("""fn fib(n: int): int {
    if n < 2 { return n }
    return fib(n - 1) + fib(n - 2)
}
fn main() {
    var a: [int] = []
    push(a, fib(10))
    a[0] = a[0] + 1
    var n = 0
    while n < 8 {
        n += 1
        if n == 2 { continue }
        if n == 4 { break }
    }
    println(a[0], n, false && 1 / 0 == 1, true || 1 / 0 == 0)
    println("n=" + str(n), (-9223372036854775807 - 1) / -1)
}
""", "56 4 false true\nn=4 -9223372036854775808\n"),
    ((HERE.parent / "benchmarks/checkout/main.lang-go").read_text() +
     "\nfn main() { println(checkout(10999, 1000, 1), checkout(10998, 1000, 1)) }\n", "8900 9499\n"),
    (r"""struct Counter { n: int }
fn step(c: Counter): fn(): int {
    return fn(): int {
        c.n += 2
        return c.n
    }
}
fn main() {
    let c = Counter{n: 11}
    let next = step(c)
    println(next(), next(), c.n, "a中🙂"[1:3])
    let m = jsonParse("{\"z\":false,\"a\":[1,null]}")
    println(jsonStringify(m))
    let xs = [7, 8, 9]
    var n = 0
    for x in xs {
        if x == 8 { continue }
        n += x
    }
    println(n, true || xs[99] == 0)
}
""", '13 15 11 中🙂\n{"a":[1,null],"z":false}\n16 true\n'),
]


def verify(host, command, path):
    run([*command, "bootstrap"], path)
    out = HERE / "out" / host
    ir = (out / "stage0.ll").read_bytes()
    for i in [1, 2]:
        same(ir, (out / f"stage{i}.ll").read_bytes(), f"stage{i}")
    # 改变输入验证自举编译器不是只会回放自己的 IR。
    changed = (HERE / "compiler.lang-go").read_bytes() + b"\nfn extra(): int => 73\n"
    if b"define i64 @lg_extra()" not in run([out / ("compiler" + EXE)], path, input_data=changed):
        raise AssertionError("compiler ignored appended function")
    hashes = [sha256(ir).hexdigest()]
    main = path / "main.lang-go"
    executable = path / ("out/main" + EXE)
    ll = path / "out/main.ll"
    for i, (src, want) in enumerate(checks):
        main.write_text(src)
        same(run([*command, "check", "--contracts"], path), b"contracts: ok\n", host)
        run([*command, "build", "llvm"], path)
        data = ll.read_bytes()
        if src == static_case[0] and b"@lg_v_" in data:
            raise AssertionError("immutable function alias prevented static layout")
        hashes.append(sha256(data).hexdigest())
        if i == 0 and b"call void @rt_nonzero" in data:
            raise AssertionError("proved division retains dynamic check")
        run([*command, "build", "native"], path)
        same(run([executable], path), want.encode(), i)
    saved = (ll.read_bytes(), executable.read_bytes())
    for name, (src, msg) in bad.items():
        main.write_text(src)
        for args in [("check", "--contracts"), ("build", "llvm"), ("build", "native")]:
            run([*command, *args], path, 1, error=msg)
        same((ll.read_bytes(), executable.read_bytes()), saved, name)
    for statement, message in traps.items():
        main.write_text("fn main() { " + statement + " }\n")
        run([*command, "build", "native"], path)
        run([executable], path, 1, error=message)
    print(host, "fixed point", hashes[0], len(ir), "bytes;",
          len(checks), "positive,", len(bad), "negative,", len(traps), "runtime traps OK", flush=True)
    return hashes


if __name__ == "__main__":
    reference = None
    for name, cmd in CLI.items():
        with tempfile.TemporaryDirectory() as d:
            hashes = verify(name, cmd, Path(d))
            if reference is not None:
                same(hashes, reference, name)
            reference = hashes
    print("5/5: identical compiler and program LLVM IR")
