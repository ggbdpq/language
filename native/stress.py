"""闭包逃逸、插入顺序和循环临时值回收的回归检查。"""
from pathlib import Path
from tempfile import TemporaryDirectory
from cart import measure, run, CLI

src="""fn factory(step: int): fn(): int {
    var n = 0
    return fn(): int {
        n += step
        return n
    }
}
fn main() {
    let m = {"z": 0, "a": 0}
    let c = factory(3)
    for i in 0..COUNT {
        m["a"] = c()
        m["z"] = i
    }
    println(keys(m), m["a"], m["z"])
}
"""

with TemporaryDirectory() as tmp:
    baseline = {}
    for n in (1000, 100000):
        d = Path(tmp) / str(n)
        d.mkdir()
        (d / 'main.lang-go').write_text(src.replace('COUNT', str(n)))
        want = f'["z", "a"] {3*n} {n-1}\n'.encode()
        for host, cmd in CLI.items():
            run([*cmd, 'build', 'native'], d)
            rss = measure(d / 'out/main', want, True)
            print(host, n, rss, 'MiB', want)
            if rss > baseline.setdefault(host, rss) + 8:
                raise RuntimeError(host, "RSS grew by more than 8 MiB")
