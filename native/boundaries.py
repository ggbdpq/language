"""补充 152 项矩阵：运行时负例必须执行产物，不能把编译失败算作拒绝。"""
import json
import os
import subprocess
import tempfile
from pathlib import Path

from verify import CLI, HERE

RUNNER = HERE.parent / "runtime/wasm/run.cjs"
os.environ["LANG_WASM_RUNNER"] = str(RUNNER)
FILL = """let ch = makeChan()
for i in 0..1024 { send(ch, i) }
"""
CASES = [
    ("fifo", FILL + """println(recv(ch))
send(ch, 1024)
for i in 1..1024 { recv(ch) }
println(recv(ch))
""", "Ok(0)\nOk(1024)\n", None),
    ("full", FILL + 'send(ch, 1024)', None, "channel 缓冲已满（1024）"),
    ("json", """println(jsonStringify({"z": "<>&", "a": "plain"}))
println(jsonStringify([-0.0, 0.0, 1.0, -2.5]))
println(jsonStringify(-0.0))
""", r'{"a":"plain","z":"\u003c\u003e\u0026"}' + "\n[0,0,1,-2.5]\n0\n", None),
    ("invalid-json", 'println(jsonParse("{"))', None, "json"),
    ("numeric-key", "println(jsonStringify({1: 2}))", None, "key"),
    ("nested-key", "println(jsonStringify([{1: 2}]))", None, "key"),
]


def check(host, cli, case, body, expected, error, prefix='', static=False, module=None):
    with tempfile.TemporaryDirectory() as tmp:
        path = Path(tmp)
        if isinstance(module, dict):
            for name, text in module.items():
                (path / name).parent.mkdir(parents=True, exist_ok=True)
                (path / name).write_text(text, encoding="utf-8")
        elif module is not None:
            (path / "math.lang-go").write_text(module, encoding="utf-8")
        (path / "main.lang-go").write_text(prefix + "fn main() {\n" + body + "\n}\n", encoding="utf-8")

        def run(*cmd):
            return subprocess.run(cmd, cwd=path, capture_output=True, text=True, timeout=90)

        def execute(label, *cmd):
            result = run(*cmd)
            if error:
                message = result.stderr.lower()
                matches = ("对象键" in message or "object key" in message) if error == "key" else error in message
                ok = result.returncode > 0 and matches and not result.stdout
            else:
                ok = result.returncode == 0 and result.stdout == expected and not result.stderr
            if not ok:
                raise AssertionError((host, case, label, result.returncode, result.stdout, result.stderr[:500]))

        if static:
            built = run(*cli, "build", "llvm")
            if built.returncode or "@lg_v_" in (path / "out/main.ll").read_text():
                raise AssertionError((host, case, "expected unboxed LLVM", built.stderr))
        execute("AST", *cli, "run")
        for target, command in [
            ([], ["go", "run", "out/main.go"]),
            (["js"], ["node", "out/main.mjs"]),
            (["wasm"], ["node", RUNNER, "out/main.wasm"]),
            (["native"], [path / "out" / ("main.exe" if os.name == "nt" else "main")]),
        ]:
            built = run(*cli, "build", *target)
            if built.returncode:
                raise AssertionError((host, case, target, built.stderr))
            execute(target or "go", *command)
        if not error:
            # verify 同时运行 IR 解释器；负例在 AST 阶段已停止，不能据此判断其他后端。
            result = run(*cli, "verify", "--wasm", "--json")
            if result.returncode:
                raise AssertionError((host, case, result.stdout, result.stderr))
            report = json.loads(result.stdout)
            if not report.get("wasm") or not report.get("success", report.get("passed")):
                raise AssertionError(report)
        print(host, case, "OK", flush=True)


if __name__ == "__main__":
    for name, command in CLI.items():
        for row in CASES:
            check(name, command, *row)
