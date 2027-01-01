"""P2：并行签名、跨目录证明、效果上限和脱离宿主的标量核心。"""
import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

from boundaries import check
from test_frontend import GET
from verify import CLI, EXE, HERE, run

WORK = """struct Config { bias: int }
fn calc(ch: chan[int], xs: [int], cfg: Config, id: int) {
    var n = cfg.bias + id
    for v in xs { n += v }
    send(ch, n)
}
""" + GET
BODY = """let ch = makeChan()
var xs: [int] = []
let cfg = Config{bias: 40}
push(xs, 2)
for i in 0..4 { go calc(ch,xs,cfg,i) }
"""
DRAIN = "for i in 0..4 { println(get(ch)) }"
GUARD = "fn guard(a: int, b: int): int with pure requires a < b { return a }\n"
REL = "fn f(x: int, y: int): int with pure requires x <= y, x != y { return guard(x,y) }\n"
IO = "fn write() with IO { println(42) }\nfn middle() { write() }\n"
REJECT = {
    "equal": (GUARD + REL + "fn main() { println(f(2,2)) }", "requires unproved"),
    "weak": (GUARD + REL.replace(", x != y", "") + "fn main() { println(f(2,3)) }", "requires unproved"),
    "indirect": (IO + "fn main() with pure { middle() }", "effect not allowed"),
    "global": ("var n = 0\nfn main() with IO { n += 1 }", "effect not allowed"),
    "write": ("fn f(xs: [int]) with pure { push(xs,1) }\nfn main() {}", "effect not allowed"),
}


def suite(host, cli):
    check(host, cli, "mixed", BODY + DRAIN, "42\n43\n44\n45\n", None, WORK, True)
    check(host, cli, "empty", BODY.replace("push(xs, 2)", "") + DRAIN, "40\n41\n42\n43\n", None, WORK, True)
    check(host, cli, "after-spawn", BODY + "push(xs,1)\n" + DRAIN, "43\n44\n45\n46\n", None, WORK)
    check(host, cli, "effects", "middle()", "42\n", None, IO)
    check(host, cli, "relation", "println(f(2,3))", "2\n", None, GUARD + REL)
    check(host, cli, "nested", "println(f(2,3))", "2\n", None, 'import "./lib"\n',
          module={"lib/lib.lang-go": 'import "./sub"\n' + REL, "lib/sub/util.lang-go": GUARD})
    for label, (src, reason) in REJECT.items():
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "main.lang-go").write_text(src)
            for args in ("check --json", "check --contracts", "run", "verify --wasm --json",
                         "build", "build js", "build wasm", "build llvm", "build native"):
                r = subprocess.run([*cli, *args.split()], cwd=root, capture_output=True, timeout=90)
                if r.returncode != 1 or reason.encode() not in r.stdout + r.stderr:
                    raise AssertionError((host, label, args, r.returncode, r.stdout[:300], r.stderr[:300]))
            assert not any(p.is_file() for p in (root / "out").rglob("*"))
            print(host, label, "rejected", flush=True)
    with TemporaryDirectory() as tmp:
        root = Path(tmp)
        main = root / "main.lang-go"
        main.write_text(WORK + "fn main() {\n" + BODY + DRAIN + "\n}")
        run([*cli, "build", "llvm"], root)
        ir = (root / "out/main.ll").read_text()
        assert "pthread_create" in ir or "_M_start_thread" in ir or "std6thread" in ir
        seed = HERE / "out" / host / ("compiler" + EXE)
        main.write_text(GUARD + REL + "fn main() { println(f(2,3)) }")
        env = dict(os.environ, PATH=str(root))
        ll = subprocess.run([seed], env=env, input=main.read_bytes(), capture_output=True, check=True).stdout
        assert b"@lg_main" in ll
        if os.name != "nt" and host == "go":
            subprocess.run([*cli, "build", "llvm"], env=env, cwd=root, check=True)
            assert ll == (root / "out/main.ll").read_bytes()
            out = root / "rebuilt"
            run(["sh", HERE / "rebuild.sh", seed, out], root)
            assert (out / "stage2.ll").read_bytes() == (seed.parent / "stage2.ll").read_bytes()
            run(["sh", HERE / "rebuild.sh", seed, out], root, status=2)
        print(host, "parallel IR and standalone core OK", flush=True)


if __name__ == "__main__":
    for key, command in CLI.items():
        suite(key, command)
