"""P3：跨前端证明、线程复用、直接对象与多目录批处理。"""
import os
from pathlib import Path
import platform
import subprocess
import sys
from tempfile import TemporaryDirectory

from boundaries import check
from test_next import WORK, BODY, DRAIN
from verify import CLI, EXE, HERE, run, same

PAIR = """fn bound(x: int, z: int): int requires x + z <= 10 { return x }
fn f(x: int, y: int, z: int): int requires x - y <= 3, y + z <= 7 { return bound(x,z) }
"""
ARRAY = """fn add(xs: [int]) with APPEND { push(xs,42) }
fn setFirst(xs: [int]) with UPDATE { xs[0] = 7 }
"""
REJECT = {
    "sum-over": PAIR + "fn main() { println(f(5,2,6)) }",
    "sum-unproved": PAIR.replace("<= 7", "<= 8") + "fn main() { println(f(5,2,5)) }",
    "sum-overflow": PAIR + "fn main() { println(bound(9223372036854775807,1)) }",
    "difference-underflow": PAIR + "fn main() { println(f(9223372036854775807,-1,0)) }",
    "append-only": ARRAY.replace("with UPDATE", "with APPEND") + "fn main() {}",
    "update-only": ARRAY.replace("with APPEND", "with UPDATE") + "fn main() {}",
    "read-only": "var n = 0\nfn change() { n = 2 }\nfn main() with READ { change() }",
}


def suite(host, cli):
    check(host, cli, "sum-edge", "println(f(5,2,5))", "5\n", None, PAIR)
    check(host, cli, "sum-mirror", "println(f(5,2,5))", "5\n", None,
          PAIR.replace("x + z", "z + x"))
    check(host, cli, "lower", "println(test(-2,1))", "-2\n", None,
          "fn test(x: int, y: int): int requires x - y >= -3 { return x }\n")
    check(host, cli, "state", "var xs: [int] = []\nadd(xs)\nsetFirst(xs)\nprintln(xs[0])",
          "7\n", None, ARRAY)
    check(host, cli, "waves", BODY.split("for i")[0] + "for wave in 0..3 {\n" +
          BODY[BODY.index("for i"):] + DRAIN + "\n}", "42\n43\n44\n45\n" * 3, None, WORK, True)
    check(host, cli, "integer", "println(6*7,-1,9223372036854775807)", "42 -1 9223372036854775807\n", None)
    for name, text in REJECT.items():
        reason = b"requires unproved" if name.startswith(("sum", "difference")) else b"effect not allowed"
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "main.lang-go").write_text(text)
            for args in ("check --json", "check --contracts", "run", "verify --wasm --json",
                         "build", "build js", "build wasm", "build llvm", "build native"):
                r = subprocess.run([*cli, *args.split()], cwd=root, capture_output=True, timeout=90)
                if r.returncode != 1 or reason not in r.stdout + r.stderr:
                    raise AssertionError((host, name, args, r.returncode, r.stdout[:300], r.stderr[:300]))
            assert not any(p.is_file() for p in (root / "out").rglob("*"))
            print(host, name, "rejected", flush=True)
    with TemporaryDirectory() as tmp:
        root = Path(tmp)
        paths = [root / str(i) for i in range(3)]
        for i, path in enumerate(paths):
            path.mkdir()
            (path / "main.lang-go").write_text(WORK + "fn main() {\n" +
                BODY.replace("bias: 40", f"bias: {40+i}") + DRAIN + "\n}")
        batch = [sys.executable, "-I", "-S", HERE / "batch.py", host]
        run([*batch, *paths[:2]], root)
        for i, path in enumerate(paths[:2]):
            same(run([path / ("out/main" + EXE)], root),
                 "".join(f"{n+i}\n" for n in range(42,46)).encode(), host)
        (paths[2] / "main.lang-go").write_text(REJECT["sum-over"])
        run([*batch, paths[2]], root, status=1, error="requires unproved")
        assert not (paths[2] / "out").exists()
        print(host, "batch separation and rejection OK", flush=True)
        if sys.platform == "darwin" and platform.machine() == "arm64":
            direct = HERE / "out" / host / "direct"
            (root / "main.lang-go").write_text("fn main() { println(6*7,-1) }")
            run([*cli, "build", "llvm"], root)
            ir = (root / "out/main.ll").read_bytes()
            assert run([direct], root, input_data=ir).startswith(bytes.fromhex("cffaedfe"))
            run([direct], root, status=2, input_data=ir.replace(b"mul i64", b"sdiv i64"))
            run([direct], root, status=2, input_data=ir[:ir.index(b"@lg_main")])
            print(host, "arm64 object and unsupported IR OK", flush=True)


if __name__ == "__main__":
    for key, command in CLI.items():
        suite(key, command)
