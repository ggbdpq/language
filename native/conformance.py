"""五套 CLI × 所有 run/check。编译目录只有源文件，不包含期望。"""
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from pathlib import Path
import os
import json
import re
import shutil
import subprocess
import sys
import tempfile

from verify import CLI, EXE, HERE, IMPL

sys.path.insert(0, str(IMPL / "python/src"))
from lang_py.conformance.manifest import parse_manifest
from lang_py.contract.rules import rule_of


def build(command, root, target):
    env = None
    if target == "native" and os.getenv("LANG_GO_ARM64_STRICT") == "1":
        if os.getenv("LANG_GO_ARM64") != "1":
            raise RuntimeError("strict conformance requires LANG_GO_ARM64=1")
        command = [shutil.which(str(command[0])) or command[0], *command[1:]]
        env = dict(os.environ, PATH=str(root / "empty-path"))
    return subprocess.run([*command, "build", target], cwd=root, env=env,
                          capture_output=True, timeout=120)


def diagnostic_key(d):
    # Rust/C# 的无锚诊断显式为 null；缺字段不是无锚，必须失败。
    span = d["primarySpan"]
    line = 0 if span is None else span["start"]["line"]
    if type(line) is not int:
        raise ValueError("expected integer diagnostic line")
    return d["code"], d["ruleId"], d["severity"], line


def check_diagnostics(command, root, expect):
    r = subprocess.run([*command, "check", "--json"], cwd=root, capture_output=True, timeout=120)
    if r.returncode != 1 or r.stderr:
        raise RuntimeError(("check", r.returncode, r.stdout, r.stderr))
    payload = json.loads(r.stdout)
    if payload["kind"] != "check" or payload["success"] is not False:
        raise RuntimeError(("unexpected check envelope", payload))
    # 排序而不是去重：一条漏报、多报或重复报告都要失败。
    got = sorted(diagnostic_key(d) for d in payload["diagnostics"])
    want = sorted((d.code, d.rule_id or rule_of(d.code), d.severity, d.line)
                  for d in expect.diagnostics)
    if got != want:
        raise RuntimeError(("diagnostics", got, want))

    # 前端正确不代表原生构建正确。两条路径都要拒绝，并完整报告所有码和行。
    expected = sorted((code, line) for code, _, _, line in want)
    for target in ("llvm", "native"):
        r = build(command, root, target)
        pairs = re.findall(r"^第(\d+)行: \[(E\d{4})\]", r.stderr.decode(), re.MULTILINE)
        actual = sorted((code, int(line)) for line, code in pairs)
        if r.returncode != 1 or r.stdout or actual != expected:
            raise RuntimeError((target, r.returncode, r.stdout, r.stderr, expected))
        if any((root / "out" / f).exists() for f in ("main.ll", "main" + EXE)):
            raise RuntimeError((target, "published output despite diagnostics"))
    # 解释器必须先静态检查，不能执行到错误分支之前就以成功退出。
    for args in (["run"], ["verify", "--wasm", "--json"], ["build"], ["build", "js"], ["build", "wasm"]):
        r = subprocess.run([*command, *args], cwd=root, capture_output=True, timeout=120)
        if r.returncode != 1 or not (r.stdout + r.stderr).strip() or any(p.is_file() for p in (root / "out").rglob("*")):
            raise RuntimeError((args, r.returncode, r.stdout, r.stderr))
    return tuple(got), "check=1 run=1 verify=1 go=1 js=1 wasm=1 llvm=1 native=1"


def check(host, source, case):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        for f in source.rglob("*.lang-go"):
            dest = root / f.relative_to(source)
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(f, dest)
        if case.mode == "check":
            return check_diagnostics(CLI[host], root, case.expect)
        strict = os.getenv("LANG_GO_ARM64_STRICT") == "1"
        for target in (("native", "llvm") if strict else ("llvm", "native")):
            r = build(CLI[host], root, target)
            if strict and target == "native":
                if r.stderr or (root / "out/main.ll").exists():
                    raise RuntimeError(("strict native", r.returncode, r.stderr))
                subprocess.run(["/usr/bin/codesign", "--verify", "--strict", root / "out/main"],
                               check=True, capture_output=True, timeout=10)
            if r.returncode:
                raise RuntimeError((target, r.returncode, r.stdout, r.stderr))
        ir = (root / "out/main.ll").read_bytes()
        if not re.search(rb"^define (?:dso_local )?(?:noundef )?i64 @lg_main\(\)", ir, re.MULTILINE):
            raise RuntimeError("missing LLVM entry point")
        r = subprocess.run([root / ("out/main" + EXE)], cwd=root, capture_output=True, timeout=10)
        got = r.returncode, r.stdout, r.stderr
        expect = case.expect
        want = expect.exit_code, expect.stdout.encode(), expect.stderr.encode()
        if got != want:
            raise RuntimeError((got, want))
        return sha256(ir).hexdigest(), got


def main():
    suite = HERE.parent / "conformance"
    cases = []
    for source in sorted(suite.glob("*/*")):
        if source.is_dir():
            case = parse_manifest((source / "case.yaml").read_text(encoding="utf-8"))
            cases.append((source, case))
    totals = Counter(c.mode for _, c in cases)
    if totals["run"] < 121 or totals["check"] < 31 or len(CLI) != 5:
        raise SystemExit("incomplete conformance suite or missing compiler")
    passed = {h: Counter() for h in CLI}
    equal = Counter()
    with ThreadPoolExecutor(max_workers=len(CLI)) as pool:
        for source, case in cases:
            jobs = {h: pool.submit(check, h, source, case) for h in CLI}
            results = {}
            for h, job in jobs.items():
                try:
                    key, got = job.result()
                except (OSError, subprocess.TimeoutExpired, RuntimeError, ValueError, KeyError, TypeError) as exc:
                    print("FAIL", h, source.relative_to(suite), exc, flush=True)
                    continue
                passed[h][case.mode] += 1
                results[h] = key
                print("PASS", h, source.relative_to(suite), key, got, flush=True)
            if len(results) == len(CLI) and len(set(results.values())) == 1:
                equal[case.mode] += 1
            elif len(set(results.values())) > 1:
                print("divergence:", source, results, flush=True)
    for h, n in passed.items():
        print(f"{h}: {sum(n.values())}/{len(cases)} "
              f"(run {n['run']}/{totals['run']}, check {n['check']}/{totals['check']})")
    print(f"identical IR: {equal['run']}/{totals['run']}")
    print(f"identical diagnostics: {equal['check']}/{totals['check']}")
    return int(equal != totals or any(n != totals for n in passed.values()))


if __name__ == "__main__":
    sys.exit(main())
