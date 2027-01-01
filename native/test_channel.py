"""补充 152 项之外的通道跨后端验收。"""
from pathlib import Path
from tempfile import TemporaryDirectory
from verify import CLI, EXE, run, same

worker = """fn relay(a: chan[int], b: chan[int]) {
    send(b, recv(a))
}
fn produce(a: chan[int]) { send(a, 42) }
fn chain(a: chan[int], b: chan[int]) {
    go produce(a)
    send(b, recv(a))
}
"""
empty = 'Err(error{msg: "channel 空"})'
cases = [
    ("go relay(a,b)\nsend(a,42)\nprintln(recv(b))", "Ok(Ok(42))"),
    ("send(a,42)\ngo relay(a,b)\nprintln(recv(b))", "Ok(Ok(42))"),
    ("go chain(a,b)\nprintln(recv(b))", "Ok(Ok(42))"),
    ("go relay(a,b)\nprintln(recv(b))", f"Ok({empty})"),
    ("println(recv(a))", empty),
    ("send(a,1)\ngo produce(a)\nprintln(recv(a))\nprintln(recv(a))", "Ok(1)\nOk(42)"),
    ("for i in 0..1024 { send(a,i) }\nprintln(recv(a))\nsend(a,1024)\nprintln(recv(a))", "Ok(0)\nOk(1)"),
]


def program(body):
    return worker + "fn main() {\nlet a = makeChan()\nlet b = makeChan()\n" + body + "\n}\n"


if __name__ == "__main__":
    with TemporaryDirectory() as tmp:
        root = Path(tmp)
        for host, cli in CLI.items():
            for i, (body, expected) in enumerate(cases):
                (root / "main.lang-go").write_text(program(body), encoding="utf-8")
                run([*cli, "verify", "--wasm", "--json"], root)
                same(run([*cli, "run"], root), (expected + "\n").encode(), (host, i))
                run([*cli, "build", "native"], root)
                same(run([root / ("out/main" + EXE)], root), (expected + "\n").encode(), (host, i))
                print(host, i, "OK")
