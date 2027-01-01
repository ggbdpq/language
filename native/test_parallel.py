"""P1：执行五路差分和原生产物，分别检查缓存、跨文件证明以及越界拒绝。"""
from pathlib import Path
from tempfile import TemporaryDirectory
import subprocess

from boundaries import check
from test_frontend import GET, DIV
from verify import CLI, EXE, run, same

WORK = """fn worker(i: int, ch: chan[int]) {
    var x = i
    for j in 0..32 { x += j }
    send(ch, x)
}
"""
AT = "fn at(xs: [int], i: int): int requires i >= 0, i < len(xs) { return xs[i] }\n"
ARRAY = "var xs: [int] = []\npush(xs, 42)\n"
BOUNDED = DIV + """fn safe(n: int): int {
    if n > 0 {
        if n < 100 { return divide(84, n + 1) }
    }
    return 0
}
"""
IMPORT = 'import "./math"\n'
REJECT = {
    "overflow": DIV + "fn f(n: int): int requires n > 0 { return divide(84,n+1) }\nfn main() { println(f(2)) }",
    "negative": AT + "fn main() {\n" + ARRAY + "println(at(xs,-1))\n}",
    "past-end": AT + "fn main() {\n" + ARRAY + "println(at(xs,1))\n}",
    "empty": AT + "fn main() {\nvar xs: [int] = []\nprintln(at(xs,0))\n}",
    "rebind": AT + "fn main() {\n" + ARRAY + "var ys: [int] = []\nxs = ys\nprintln(at(xs,0))\n}",
    "cross-file": IMPORT + "fn main() { println(divide(84,0)) }",
}


def suite(host, cli):
    check(host, cli, "ordered", """let ch = makeChan()
for i in 0..32 { go worker(i,ch) }
send(ch, -2)
for i in 0..34 { println(get(ch)) }""",
          "-2\n" + "".join(f"{496+i}\n" for i in range(32)) + "-1\n", None, WORK + GET, True)
    check(host, cli, "abandoned", """let ch = makeChan()
go worker(0,ch)
for i in 0..1024 { send(ch,i) }""", "", None, WORK, True)
    check(host, cli, "full-at-receive", """let ch = makeChan()
let other = makeChan()
go worker(0,ch)
for i in 0..1024 { send(ch,i) }
get(other)""", None, "channel 缓冲已满（1024）", WORK + GET, True)
    check(host, cli, "addition", "println(safe(2))\nprintln(safe(100))", "28\n0\n", None, BOUNDED)
    check(host, cli, "array", ARRAY + "println(at(xs,0))", "42\n", None, AT)
    check(host, cli, "siblings", "println(divide(84,2))", "42\n", None, IMPORT, module=DIV)
    with TemporaryDirectory() as tmp:
        root = Path(tmp)
        main = root / "main.lang-go"
        exe = root / ("out/main" + EXE)
        main.write_text(AT + "fn main() {\n" + ARRAY + "println(at(xs,0))\n}")
        run([*cli, "build", "llvm"], root)
        ir = (root / "out/main.ll").read_text()
        assert "call i64 @array_get(" not in ir and "call i64 @array_proved(" in ir
        main.write_text(IMPORT + "fn main() { println(divide(84,2)) }")
        for src, result in [(DIV, b"42\n"), (DIV, b"42\n"), (DIV.replace("x / d", "x + d"), b"86\n")]:
            (root / "math.lang-go").write_text(src)
            run([*cli, "build", "native"], root)
            same(run([exe], root), result, host)
        print(host, "dependency rebuild OK", flush=True)
    for label, src in REJECT.items():
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "main.lang-go").write_text(src)
            if label == "cross-file":
                (root / "math.lang-go").write_text(DIV)
            for args in ("check --json", "check --contracts", "run", "verify --wasm --json",
                         "build", "build js", "build wasm", "build llvm", "build native"):
                r = subprocess.run([*cli, *args.split()], cwd=root, capture_output=True, timeout=90)
                if r.returncode != 1 or b"requires unproved" not in r.stdout + r.stderr:
                    raise AssertionError((host, label, args, r.returncode, r.stdout[:300], r.stderr[:300]))
            assert not any(p.is_file() for p in (root / "out").rglob("*"))
            print(host, label, "rejected", flush=True)


if __name__ == "__main__":
    for key, command in CLI.items():
        suite(key, command)
