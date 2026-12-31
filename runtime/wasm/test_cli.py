"""各实现的实际 CLI，覆盖默认四路、Wasm 第五路和错误报告。"""

import json
import os
import sys
import tempfile
from pathlib import Path

from check import COMMANDS, HERE, IMPL, NODE, ROOT, cases, run

PROGRAM = """struct P { x: int }
fn main() {
 let a = 7
 if true { let a = 9
 println(a) }
 println(a)
 var xs = [1]
 let ys = xs
 xs += [2]
 println(xs, ys)
 var p = P{x: 1}
 let r = &p
 p = P{x: 7}
 println(r.x)
 var total = 0
 for i in 1..1000000000 {
  if i < 3 { continue }
  total += i
  if i == 5 { break }
 }
 println(total)
 let ch = makeChan()
 println(recv(ch))
}
"""
OUTPUT = '9\n7\n[1, 2] [1, 2]\n7\n12\nErr(error{msg: "channel 空"})\n'
DIVIDE = """fn divide(n:int):int => 1 / n
fn main() { println(divide(0)) }
"""


def probe(name, path):
    probes = [(PROGRAM, OUTPUT, None), (DIVIDE, None, None)]
    for case in ("p0", "p1", "p2", "p3", "p4"):
        fixture = ROOT / "benchmarks" / case
        probes.append((
            (fixture / "main.lang-go").read_text(encoding="utf-8"),
            (fixture / "stdout.txt").read_text(encoding="utf-8"),
            case,
        ))
    for source, expected, case in probes:
        (path / "main.lang-go").write_text(source, encoding="utf-8")
        run([*COMMANDS[name], "build", "wasm"], path, check=True)
        if case in ("p1", "p2", "p3", "p4"):
            run([NODE, ROOT / "benchmarks" / case / "branches.cjs", "out/main.wasm"], path, check=True)
        if case in ("p2", "p3", "p4"):
            verify(name, path)
        result = run([NODE, HERE / "run.cjs", "out/main.wasm"], path)
        if expected is not None:
            assert (result.returncode, result.stdout, result.stderr) == (
                0,
                expected,
                "",
            ), (name, result)
        else:
            assert result.returncode and "整数除零" in result.stderr, (name, result)


def verify(name, path, *, wasm=True, runner=None, failure=None):
    env = dict(os.environ)
    if runner:
        env["LANG_WASM_RUNNER"] = str(runner)
    cmd = [*COMMANDS[name], "verify", "--json"]
    if wasm:
        cmd.append("--wasm")
    proc = run(cmd, path, env=env)
    try:
        report = json.loads(proc.stdout)
    except json.JSONDecodeError as error:
        raise AssertionError(
            (name, path.name, proc.returncode, proc.stdout[:500], proc.stderr[-1500:])
        ) from error
    success = report.get("success", report.get("passed"))
    info = (name, path.name, proc.stderr, report)
    assert not proc.stderr, info
    assert (proc.returncode == 0) == success == (failure is None), info
    assert report.get("wasm", False) is wasm, info
    stages = report["stages"]
    if failure:
        assert any(
            s["stage"] == failure
            and (s.get("outcome") == "failed" or s.get("ok") is False)
            for s in stages
        ), info
    else:
        assert len(stages) == 9 and all(
            not s.get("skipped")
            and (s.get("outcome") == "passed" or s.get("ok") is True)
            for s in stages
        ), info


def main():
    os.environ["PYTHONPATH"] = (
        str(IMPL / "python/src") + os.pathsep + os.getenv("PYTHONPATH", "")
    )
    hello = ROOT / "conformance/syntax/hello-world"
    suite = [path for path, _ in cases()] if "--all" in sys.argv else [hello]
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory)
        wrong = path / "wrong.cjs"
        wrong.write_text(
            "require('node:fs').readFileSync(process.argv[2] || 0);process.stdout.write('wrong\\n')",
            encoding="utf-8",
        )
        for name in COMMANDS:
            probe(name, path)
            print(name, "runtime OK", flush=True)
            verify(name, hello, wasm=False, runner=wrong)
            verify(name, hello, runner=wrong, failure="differential")
            verify(name, hello, runner=path / "missing.cjs", failure="execute")
            for case in suite:
                verify(name, case)
            print(
                name,
                len(suite),
                "five-way OK, default and negative checks OK",
                flush=True,
            )


if __name__ == "__main__":
    main()
