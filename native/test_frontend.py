"""在原 152 项之外，跨五套 CLI 验证契约、Channel 解包和 LLVM 布局。"""
from pathlib import Path
import subprocess
import tempfile

from boundaries import check
from verify import CLI

GET = """fn get(ch: chan[int]): int {
    return match recv(ch) {
        Ok(v) => v
        Err(e) => -1
    }
}
"""
WORK = """fn work(id: int, ch: chan[int]) {
    var x = id
    for i in 0..16 { x = (x * 3 + 1) & 255 }
    send(ch, x)
}
"""
DIV = "fn divide(x: int, d: int): int requires d > 0 { return x / d }\n"
POSITIVE = [
    ("channel-return", GET, """let ch = makeChan()
println(get(ch))
send(ch, 0)
send(ch, -42)
println(get(ch))
println(get(ch))""", "-1\n0\n-42\n"),
    ("channel-text", GET.replace("int]", "string]").replace(": int {", ": string {").replace("-1", '""'),
     'let ch = makeChan()\nsend(ch, "text")\nprintln(get(ch))\nprintln(get(ch))', "text\n\n"),
    ("channel-tasks", WORK + GET, """let ch = makeChan()
for i in 0..4 { go work(i, ch) }
for i in 0..4 { println(get(ch)) }
println(get(ch))""", "".join(str((3**16 * i + (3**16 - 1)//2) & 255) + "\n" for i in range(4)) + "-1\n"),
    ("precondition", "// 中文注释\n" + DIV, "println(divide(84, 2))", "42\n"),
    ("guard", DIV + """fn safe(n: int): int {
if n > 0 { return divide(84, n) }
return 0
}
""", "println(safe(0))\nprintln(safe(2))", "0\n42\n"),
    ("postcondition", "fn id(n: int): int requires n >= 0 ensures result >= 0 { return n }\n",
     "println(id(0))", "0\n"),
    ("literal", "// requires n > 0\n", 'println("ensures result > 0")', "ensures result > 0\n"),
]
NEGATIVE = {
    "zero": DIV + "fn main() { println(divide(1, 0)) }",
    "unknown": DIV + "fn f(n: int): int { return divide(1,n) }\nfn main() { println(f(1)) }",
    "mutation": DIV + "fn main() {\nvar d = 1\nd = 0\nprintln(divide(1,d))\n}",
    "join": DIV + "fn f(n: int): int {\nvar d = 1\nif n == 0 { d = 0 }\nreturn divide(1,d)\n}\nfn main() { println(f(1)) }",
    "post": "fn f(): int ensures result > 0 { return 0 }\nfn main() { println(f()) }",
}


def suite(host, cli):
    for name, prefix, body, expected in POSITIVE:
        check(host, cli, name, body, expected, None, prefix, name == "channel-tasks")
    check(host, cli, "typed-full", "let ch = makeChan()\nfor i in 0..1025 { send(ch, i) }",
          None, "channel 缓冲已满（1024）", GET, True)
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        for name, source in NEGATIVE.items():
            (root / "main.lang-go").write_text(source, encoding="utf-8")
            reason = b"ensures unproved" if name == "post" else b"requires unproved"
            for args in ("check --json", "check --contracts", "run", "verify --wasm --json",
                         "build", "build js", "build wasm", "build llvm", "build native"):
                r = subprocess.run([*cli, *args.split()], cwd=root, capture_output=True, timeout=90)
                if r.returncode <= 0 or reason not in r.stdout + r.stderr:
                    raise AssertionError((host, name, args, r.returncode, r.stdout[:300], r.stderr[:300]))
            if any(p.is_file() for p in (root / "out").rglob("*")):
                raise AssertionError((host, name, "published a rejected program"))
            print(host, name, "rejected", flush=True)


if __name__ == "__main__":
    for key, command in CLI.items():
        suite(key, command)
