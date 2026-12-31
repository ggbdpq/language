"""从各套独立 CLI 构建现有运行样例，每个实例只执行一次。"""

import base64
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

from component_link import link

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NODE = os.getenv("NODE", "node")
RUNTIME = Path(os.getenv("LANG_WASM_RUNTIME", HERE / "lang_rt.wasm"))
IMPL = ROOT / "impls"
sys.path.insert(0, str(IMPL / "python/src"))
from lang_py.conformance.manifest import parse_manifest
from lang_py.contract.rules import rule_of

COMMANDS = {
    "go": [os.getenv("LANG_GO", "lang-go")],
    "typescript": [NODE, IMPL / "typescript/dist/cli/main.js"],
    "python": [
        sys.executable,
        "-c",
        "from lang_py.cli.main import main; raise SystemExit(main())",
    ],
    "rust": [
        os.getenv(
            "LANG_RS",
            IMPL
            / "rust/target/debug"
            / ("lang-cli.exe" if os.name == "nt" else "lang-cli"),
        )
    ],
    "csharp": [
        os.getenv("DOTNET", "dotnet"),
        IMPL / "csharp/src/Lang.Cli/bin/Release/net10.0/Lang.Cli.dll",
    ],
}


def cases(mode="run"):
    for manifest in sorted((ROOT / "conformance").rglob("case.yaml")):
        case = parse_manifest(manifest.read_text(encoding="utf-8"))
        if case.mode == mode:
            yield manifest.parent, case.expect


def copy_source(src, dest):
    # 防止读到旧产物，编译目录也不包含清单和预期输出。
    for source in src.rglob("*.lang-go"):
        path = dest / source.relative_to(src)
        path.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source, path)


def diagnostics(name, suite, out):
    for source, expected in suite:
        dest = out / name / source.relative_to(ROOT / "conformance")
        copy_source(source, dest)
        result = run([*COMMANDS[name], "check", "--json"], dest)
        report = json.loads(result.stdout)
        want = sorted(
            (d.code, d.rule_id or rule_of(d.code), d.severity, d.line)
            for d in expected.diagnostics
        )
        got = sorted(
            (
                d["code"],
                d["ruleId"],
                d["severity"],
                d["primarySpan"]["start"]["line"] if d["primarySpan"] else 0,
            )
            for d in report["diagnostics"]
        )
        if (
            result.returncode != 1
            or result.stderr
            or report["kind"] != "check"
            or report["success"] is not False
            or got != want
        ):
            raise AssertionError((name, source, "check", got, want, result.stderr))
        built = run([*COMMANDS[name], "build", "wasm"], dest)
        lines = re.findall(r"第(\d+)行: \[(E\d{4})\]", built.stderr)
        if (
            built.returncode != 1
            or built.stdout
            or (dest / "out/main.wasm").exists()
            or sorted((code, int(line)) for line, code in lines)
            != sorted((code, line) for code, _, _, line in want)
        ):
            raise AssertionError((name, source, "build wasm", built, want))
    print(name, "diagnostics", len(suite), "/", len(suite), flush=True)


def run(cmd, cwd, *, check=False, **kwargs):
    return subprocess.run(
        cmd,
        cwd=cwd,
        check=check,
        capture_output=True,
        encoding="utf-8",
        errors="replace",
        timeout=120,
        **kwargs,
    )


def build(name, suite, out):
    artifacts = {}
    for i, (path, _) in enumerate(suite):
        if i % 30 == 0:
            print(name, "build", i, "/", len(suite), flush=True)
        key = path.relative_to(ROOT / "conformance").as_posix()
        target = out / name / key
        copy_source(path, target)
        proc = run([*COMMANDS[name], "build", "wasm"], target)
        if proc.returncode:
            print(
                name,
                key,
                "compile",
                (proc.stderr or proc.stdout).strip()[:240],
                flush=True,
            )
            continue
        artifacts[key] = (target / "out/main.wasm").read_bytes()
    return artifacts


def js(artifacts, out, browser):
    encoded = {k: base64.b64encode(v).decode() for k, v in artifacts.items()}
    code = (HERE / "host.cjs").read_text(encoding="utf-8")
    rt = base64.b64encode(RUNTIME.read_bytes()).decode()
    code += f"""
const bytes = s => Uint8Array.from(atob(s), c => c.charCodeAt(0))
const rt = new WebAssembly.Module(bytes('{rt}'))
const inputs = {json.dumps(encoded)}
"""
    code += """
const results = {}
for (const [name, value] of Object.entries(inputs)) {
    try { results[name] = [execute(bytes(value), rt), '', 0] }
    catch (e) { results[name] = ['', String(e.stack), 1] }
}
"""
    if not browser:
        script = out / "cases.cjs"
        script.write_text(
            code + "\nconsole.log(JSON.stringify(results))", encoding="utf-8"
        )
        result = run([NODE, script], out, check=True).stdout
    else:
        page = out / "cases.html"
        page.write_text(
            "<!doctype html><meta charset=utf-8><body><script>"
            + code
            + "\ndocument.body.textContent=btoa(unescape(encodeURIComponent(JSON.stringify(results))))</script>",
            encoding="utf-8",
        )
        with tempfile.TemporaryDirectory(ignore_cleanup_errors=True) as profile:
            dom = run(
                [
                    os.environ["CHROMIUM"],
                    "--headless",
                    "--no-first-run",
                    "--disable-background-networking",
                    "--user-data-dir=" + profile,
                    "--dump-dom",
                    page.as_uri(),
                ],
                out,
                check=True,
            ).stdout
        result = base64.b64decode(dom.split("<body>")[1].split("</body>")[0])
    return json.loads(result)


def service(artifacts):
    import wasmtime as wt
    from wasmtime import component

    engine = wt.Engine()
    rt = RUNTIME.read_bytes()
    template = wt.wat2wasm((HERE / "command.wat").read_text(encoding="utf-8"))
    results = {}
    with component.Linker(engine) as linker:
        linker.add_wasip2()
        for key, data in artifacts.items():
            with wt.Store(engine) as store:
                store.set_wasi(wt.WasiConfig())
                try:
                    binary = link(template, rt, data)
                    compiled = component.Component(engine, binary)
                    instance = linker.instantiate(store, compiled)
                    fn = instance.get_func(store, "run")
                    output = fn(store)
                    fn.post_return(store)
                    results[key] = [output, "", 0]
                except (wt.WasmtimeError, wt.Trap) as err:
                    results[key] = ["", str(err), 1]
    return results


def check(name, suite, out):
    artifacts = build(name, suite, out)
    expected = {
        p.relative_to(ROOT / "conformance").as_posix(): [
            e.stdout,
            e.stderr,
            e.exit_code,
        ]
        for p, e in suite
    }
    passed = True
    for host in ("node", "chromium", "wasmtime"):
        results = (
            service(artifacts)
            if host == "wasmtime"
            else js(artifacts, out, host == "chromium")
        )
        got = 0
        for key, want in expected.items():
            actual = results.get(key)
            if actual == want:
                got += 1
            else:
                print(
                    name, host, key, "got", repr(actual)[:240], "want", repr(want)[:100]
                )
        print(name, host, got, "/", len(expected), flush=True)
        passed &= got == len(expected) and len(results) == len(expected)
    return passed


if __name__ == "__main__":
    os.environ["PYTHONPATH"] = (
        str(IMPL / "python/src") + os.pathsep + os.getenv("PYTHONPATH", "")
    )
    suite = list(cases())
    negative = list(cases("check"))
    if len(suite) < 121 or len(negative) < 31:
        raise RuntimeError(f"样例数量不足 run={len(suite)} check={len(negative)}")
    with tempfile.TemporaryDirectory(ignore_cleanup_errors=True) as temp:
        ok = []
        for name in sys.argv[1:] or COMMANDS:
            ok.append(check(name, suite, Path(temp)))
            diagnostics(name, negative, Path(temp))
    sys.exit(0 if all(ok) else 1)
