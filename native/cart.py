"""同一驱动、独立逐单真值；编译、校验轮和 RSS 采样不计入计时。"""
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
import re
from statistics import median
import subprocess
import sys
import tempfile
import time

from verify import CLI, HERE

CART = HERE.parent / "benchmarks/cart"


def run(cmd, cwd):
    result = subprocess.run(cmd, cwd=cwd, capture_output=True, timeout=180)
    if result.returncode:
        raise RuntimeError(cmd, result.returncode, result.stderr[:2000])
    return result


def fixtures(check):
    code = r"""
import fs from 'node:fs'
import { driver } from './driver.mjs'
import { cases, sizes, expected, orderCount } from './cases.mjs'
const check = process.argv[1] === 'check'
const source = file => fs.readFileSync(file, 'utf8') + driver(file, check)
const lines = check ? cases.map(c => c[3]) : []
for (const n of sizes) {
    let sum = 0
    for (const due of expected(n, orderCount(n, check))) {
        sum += due
        if (check) lines.push(due)
    }
    lines.push(sum)
}
console.log(JSON.stringify([source('main.lang-go'),source('cart.ichor'),lines.join('\n')+'\n']))
"""
    return json.loads(run(["node", "--input-type=module", "-e", code, "check" if check else "timed"], CART).stdout)


def build(root, check):
    src, other, output = fixtures(check)
    commands = {}
    hashes = set()
    for host, cli in CLI.items():
        folder = root / host
        folder.mkdir()
        (folder / "main.lang-go").write_text(src, encoding="utf-8")
        run([*cli, "build", "llvm"], folder)
        ir = (folder / "out/main.ll").read_bytes()
        if b"@lg_v_" in ir or b"@lg_main(" not in ir:
            raise RuntimeError("expected unboxed native code")
        hashes.add(sha256(ir).hexdigest())
        run([*cli, "build", "native"], folder)
        commands[host] = folder / "out/main"
    if len(hashes) != 1:
        raise RuntimeError("different IR")
    print(root.name, "input", sha256(src.encode()).hexdigest(), sha256(other.encode()).hexdigest(),
          "5 identical LLVM IR", hashes.pop(), flush=True)
    ichor = root / "ichor"
    ichor.mkdir()
    (ichor / "cart.ichor").write_text(other, encoding="utf-8")
    runtime = Path(os.environ["ICHOR_SRC"]) / "runtime/runtime.ichor"
    run([os.environ["ICHOR"], "emit-llvm", "cart.ichor", "cart.ll", "--rt", runtime,
         "--arch", "portable"], ichor)
    run(["clang", "-O3", "-Wno-override-module", "cart.ll", "-lm", "-o", "cart"], ichor)
    commands["Ichor"] = ichor / "cart"
    return commands, output.encode()


def measure(exe, expected, rss=False):
    cmd = [exe]
    if os.getenv("LOCALSB"):
        cmd = ["/usr/bin/sandbox-exec", "-f", os.environ["LOCALSB"], exe]
    mac = sys.platform == "darwin"
    if rss:
        cmd = ["/usr/bin/time", "-l" if mac else "-v", *cmd]
    start = time.perf_counter_ns()
    r = run(cmd, exe.parent)
    ms = (time.perf_counter_ns() - start) / 1e6
    if r.stdout != expected or (not rss and r.stderr):
        raise RuntimeError(exe, "incorrect result", r.stdout[:200], r.stderr[:300])
    if not rss:
        return ms
    pattern = rb"(\d+)\s+maximum resident set size" if mac else rb"Maximum resident set size \(kbytes\):\s*(\d+)"
    return int(re.search(pattern, r.stderr)[1]) / (1048576 if mac else 1024)


def main():
    print(platform.platform(), "process wall time, 1 warmup + 12 rotations, 5 separate RSS samples")
    with tempfile.TemporaryDirectory() as tmp:
        for check in (True, False):
            folder = Path(tmp) / ("verify" if check else "timed")
            folder.mkdir()
            cmds, expected = build(folder, check)
            for exe in cmds.values():
                measure(exe, expected)
            print("all six outputs verified", len(expected.splitlines()), sha256(expected).hexdigest(), flush=True)
        print("600000 orders, group checksums:", expected.splitlines())
        names = list(cmds)
        for rss, rounds in ((False, 12), (True, 5)):
            samples = {name: [] for name in names}
            for i in range(rounds):
                for name in names[i % len(names):] + names[:i % len(names)]:
                    samples[name].append(measure(cmds[name], expected, rss))
            for name, data in samples.items():
                print(name, "MiB" if rss else "ms", round(median(data), 4), "raw", data, flush=True)


if __name__ == "__main__":
    main()
