"""批量编译静态布局程序。一次加载 Python 前端，不复用用户分析结果。"""
import hashlib
import os
from pathlib import Path
import subprocess
import sys
import tempfile

HOME = Path(__file__).resolve().parent
sys.path.insert(0, str(HOME))
from lower import DiagnosticList, LangError, LexError, ParseError, format_diags, load_analyze, typed_source


def build(root, install):
    # 不切换工作目录，工具、输入和发布位置均为绝对路径。
    _, analyzed = load_analyze(str(root))
    source = typed_source(analyzed.prog)
    if not source:
        raise ValueError(f"{root}: expected static layout")
    out = root / "out"
    out.mkdir(exist_ok=True)
    if out.is_symlink() or not out.is_dir():
        raise ValueError(f"{root}: expected output directory")
    with tempfile.TemporaryDirectory(dir=out) as tmp:
        ir = Path(tmp) / "main.ll"
        binary = Path(tmp) / ("main.exe" if os.name == "nt" else "main")
        flags = ["clang++", "-O3", "-Wno-override-module"]
        opts = ["-std=c++17", "-fwrapv", "-ffp-contract=off", "-fdebug-compilation-dir=."]
        header = install / "stdlib.pch"
        if header.exists():
            opts.extend(["-include-pch", str(header)])
        subprocess.run([*flags, *opts, "-S", "-emit-llvm", "-x", "c++", "-", "-o", ir],
                       input=source.encode(), check=True, timeout=120)
        subprocess.run([*flags, ir, install / "runtime.o", "-o", binary], check=True, timeout=120)
        binary.replace(out / binary.name)
        print(out / binary.name, flush=True)


def main(host, roots):
    if host not in ("go", "typescript", "rust", "python", "csharp") or not roots:
        raise ValueError("usage: batch.py HOST DIR [DIR ...]")
    install = HOME / "out" / host
    stamp = hashlib.sha256()
    for name in ("compiler.lang-go", "runtime.c", "lower.py", "typed.py", "values.cpp", "direct.c", "arm64.go", "../impls/go/armfront/lower.go", "driver.mjs"):
        stamp.update((HOME / name).read_bytes())
    if (install / "stamp").read_text() != stamp.hexdigest():
        raise ValueError("bootstrap required")
    os.environ.update(LANG_GO_NATIVE_HOME=str(HOME), LANG_GO_PROOF_HOST=host)
    for root in roots:
        build(Path(root).resolve(strict=True), install)


if __name__ == "__main__":
    try:
        main(sys.argv[1] if len(sys.argv) > 1 else "", sys.argv[2:])
    except DiagnosticList as error:
        sys.exit(format_diags(error.diags))
    except (LangError, LexError, ParseError, ValueError, OSError, subprocess.SubprocessError) as error:
        sys.exit(str(error))
