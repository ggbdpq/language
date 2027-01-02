"""P4：跨后端语义、整数紧闭包和原生链接。绝不拿默认 LLVM 结果充当 ARM64 结果。"""
from pathlib import Path
from tempfile import TemporaryDirectory
import os
import platform
import shutil
import subprocess
import sys

from boundaries import check
from verify import CLI, run, same

ARM = sys.platform == "darwin" and platform.machine() == "arm64"
BOUND = "fn bound(x: int, y: int): int requires x + y <= 10 { return x }\n"
TEST = "fn test(x: int, y: int): int requires x + x <= 9, y + y <= 13 { return bound(x,y) }\n"
SUM = """fn sum(xs: [int]): int {
    var total = 0
    for n in xs {
        if n < 0 { continue }
        total += n
    }
    return total
}
"""
FACT = """fn fact(n: int): int {
    if n <= 1 { return 1 }
    return n * fact(n-1)
}
"""
GOOD = [
    ("tight", BOUND + TEST, "println(test(4,6))", "4\n"),
    ("unary", BOUND + TEST.replace("x + x <= 9, y + y <= 13", "x <= 4, y <= 6"),
     "println(test(4,6))", "4\n"),
    ("negative-odd", BOUND.replace("<= 10", "<= -1") +
     TEST.replace("<= 9", "<= -1").replace("<= 13", "<= 1"), "println(test(-1,0))", "-1\n"),
    ("recursive", FACT, "println(fact(8))", "40320\n"),
    ("array", SUM, "let xs = [1,2,-3,4]\nxs[1] = 37\nprintln(sum(xs))", "42\n"),
    ("empty", SUM, "var xs: [int] = []\nprintln(sum(xs))", "0\n"),
    ("grow", SUM, "var xs: [int] = []\nfor i in 0..1025 { push(xs,i) }\nprintln(sum(xs))", "524800\n"),
    ("args8", "fn last(a:int,b:int,c:int,d:int,e:int,f:int,g:int,h:int): int { return h - a }\n",
     "println(last(1,2,3,4,5,6,7,8))", "7\n"),
]
MAIN = "fn main() { println(test(4,6)) }"
BAD = {
    "weak": BOUND + TEST.replace("<= 9", "<= 10") + MAIN,
    "assign": BOUND + TEST.replace("return bound(x,y)", "var z = x\nz = 7\nreturn bound(z,y)") + MAIN,
    "join": BOUND + TEST.replace("return bound(x,y)", "var z = x\nif x > 0 { z = 7 }\nreturn bound(z,y)") + MAIN,
    "overflow": BOUND + TEST.replace("x + x <= 9, y + y <= 13",
                                     "x <= 9223372036854775806, y <= 6") + MAIN,
    "read": """let xs: [int] = []
fn leaf(): int { return len(xs) }
fn middle(): int { return leaf() }
fn main() with pure { middle() }
""",
    "cycle": """fn a(n: int) { if n > 0 { b(n-1) } }
fn b(n: int) { a(n)
println(n) }
fn main() with pure { a(2) }
""",
}


def native(cli, root, ok):
    env = dict(os.environ, LANG_GO_ARM64="1", LANG_GO_ARM64_STRICT="1", PATH=str(root / "missing"))
    cmd = [shutil.which(str(cli[0])) or cli[0], *cli[1:], "build", "native"]
    r = subprocess.run(cmd, env=env, cwd=root, capture_output=True, timeout=120)
    if r.returncode != (0 if ok else 1):
        raise AssertionError((cmd, r.returncode, r.stdout, r.stderr[:400]))
    return r.stderr


def suite(host, cli):
    for label, prefix, body, want in GOOD:
        check(host, cli, label, body, want, None, prefix, True)
        if ARM:
            with TemporaryDirectory() as tmp:
                root = Path(tmp)
                (root / "main.lang-go").write_text(prefix + "fn main() {\n" + body + "\n}")
                native(cli, root, True)
                exe = root / "out/main"
                assert exe.read_bytes()[:4] == bytes.fromhex("cffaedfe")
                run(["/usr/bin/codesign", "--verify", "--strict", exe], root)
                same(run([exe], root), want.encode(), label)
    for label, src in BAD.items():
        reason = b"effect not allowed" if label in ("read", "cycle") else b"requires unproved"
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "main.lang-go").write_text(src)
            for args in ("check --json", "check --contracts", "run", "verify --wasm --json",
                         "build", "build js", "build wasm", "build llvm", "build native"):
                r = subprocess.run([*cli, *args.split()], cwd=root, capture_output=True, timeout=90)
                if r.returncode != 1 or reason not in r.stdout + r.stderr:
                    raise AssertionError((host, label, args, r.returncode, r.stdout[:300], r.stderr[:300]))
            if ARM:
                assert reason in native(cli, root, False)
            assert not any(p.is_file() for p in (root / "out").rglob("*"))
            print(host, label, "rejected", flush=True)
    if ARM:
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            main = root / "main.lang-go"
            exe = root / "out/main"
            (root / "library.lang-go").write_text(SUM)
            for body, reason in [("let a = [1]\nprintln(a[-1])", "index out of bounds"),
                                 ("let a = [1]\nprintln(a[1])", "index out of bounds"),
                                 ("var d = 0\nprintln(42/d)", "division by zero")]:
                main.write_text("fn main() {\n" + body + "\n}")
                native(cli, root, True)
                same(run([exe], root, status=1, error=reason), b"", reason)
                print(host, body.splitlines()[-1], "trap OK", flush=True)
            main.write_text("fn main() { println(sum([40,2])) }")
            native(cli, root, True)
            same(run([exe], root), b"42\n", host)
            main.write_text('var n = 40\nfn main() { n += 2\nprintln("神血", n) }')
            native(cli, root, True)
            same(run([exe], root), "神血 42\n".encode(), host)
            print(host, "UTF-8 and global relocation OK", flush=True)
            main.write_text("fn main() {\nvar x = 0\n" + "x += 1\n" * 300 + "println(x)\n}")
            native(cli, root, True)
            same(run([exe], root), b"300\n", host)
            print(host, "large frame OK", flush=True)
            before = exe.read_bytes()
            main.write_text("fn main() { println(unknownName) }")
            assert b"[E2" in native(cli, root, False)
            assert exe.read_bytes() == before
            print(host, "multi-file and atomic failure OK", flush=True)
            lib = root / "lib"
            lib.mkdir()
            (lib / "f.lang-go").write_text('import "./f"\nfn f(): int { return 42 }')
            main.write_text('import "./lib"\nfn main() { println(f()) }')
            assert b"cycle" in native(cli, root, False) and exe.read_bytes() == before
            print(host, "import cycle rejected", flush=True)
            (lib / "f.lang-go").write_text("fn f(): int { return 42 }")
            main.write_text('import "./lib"\nimport "./lib/f"\nfn main() { println(f()) }')
            native(cli, root, True)
            same(run([exe], root), b"42\n", host)
            print(host, "import alias OK", flush=True)


if __name__ == "__main__":
    for name, command in CLI.items():
        suite(name, command)
