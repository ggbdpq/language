"""标量数组的跨函数生命周期和扩容边界。"""
from pathlib import Path
from tempfile import TemporaryDirectory
from verify import CLI, EXE, run, same

source = """fn make(): [int] {
    var xs: [int] = []
    push(xs, 42)
    return xs
}
fn fill(xs: [int]) {
    var scratch: [int] = []
    for i in 0..1025 {
        push(xs, i)
        push(scratch, i)
    }
}
fn reuse(n: int): int {
    var xs: [int] = []
    for i in 0..n { push(xs, i) }
    return len(xs)
}
fn main() {
    println(reuse(4097))
    println(reuse(0))
    println(reuse(9))
    let a = make()
    let alias = a
    fill(a)
    println(alias[0])
    println(alias[1025])
}
"""

if __name__ == "__main__":
    with TemporaryDirectory() as tmp:
        d = Path(tmp)
        for host, cli in CLI.items():
            for idx, status in [(1025, 0), (1026, 1), (-1, 1)]:
                (d / "main.lang-go").write_text(source.replace("alias[1025]", f"alias[{idx}]"))
                run([*cli, "build", "llvm"], d)
                run([*cli, "build", "native"], d)
                ir = (d / "out/main.ll").read_text()
                if "call void @rt_drop" not in ir:
                    raise AssertionError((host, "not exercising scalar cleanup"))
                out = run([d / ("out/main" + EXE)], d, status, error="index out of bounds" if status else "")
                if not status:
                    same(out, b"4097\n0\n9\n42\n1024\n", host)
            print(host, "alias, growth and bounds OK")
