"""从五个独立 CLI 构建购物车，逐宿主验证后采样。外部工具只用于验收与组件封装。"""
import base64
from importlib.metadata import version as package_version
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

from wasmtime_host import HERE, check, component, wrap, wt

ROOT = HERE.parents[2]
OUT = HERE.parent / 'out' / 'wasm'
IMPL = ROOT / 'impls'
NODE = os.getenv('NODE', 'node')
DOTNET = os.getenv('DOTNET', 'dotnet')
EXE = '.exe' if os.name == 'nt' else ''


def run(*args, cwd=OUT):
    return subprocess.run(args, cwd=cwd, capture_output=True, encoding='utf-8',
                          errors='replace', timeout=180, check=True).stdout


def build():
    os.environ['PYTHONPATH'] = str(IMPL / 'python/src') + os.pathsep + os.getenv('PYTHONPATH', '')
    commands = {
        'go': [os.getenv('LANG_GO', 'lang-go')],
        'typescript': [NODE, IMPL / 'typescript/dist/cli/main.js'],
        'python': [sys.executable, '-c', 'from lang_py.cli.main import main; raise SystemExit(main())'],
        'rust': [os.getenv('LANG_RS', IMPL / ('rust/target/release/lang-cli' + EXE))],
        'csharp': [DOTNET, IMPL / 'csharp/src/Lang.Cli/bin/Release/net10.0/Lang.Cli.dll'],
    }
    modules, builds = {}, {}
    source = (HERE.parent / 'main.lang-go').read_bytes()
    probe = (HERE / 'probe.lang-go').read_bytes()
    for name, cmd in commands.items():
        with tempfile.TemporaryDirectory(dir=OUT) as d:
            path = Path(d)
            test = path / 'probe'
            test.mkdir()
            (test / 'main.lang-go').write_bytes(probe)
            run(*cmd, 'build', 'wasm', cwd=test)
            run(NODE, HERE / 'probe.mjs', test / 'out/main.wasm')
            if name == 'go':
                run(*cmd, 'build', 'wasm', '--no-opt', cwd=test)
                run(NODE, HERE / 'probe.mjs', test / 'out/main.wasm')
            # 同一个名字不能同时导出函数和线性内存。拒绝编译时也不能覆盖上次的产物。
            previous = (test / 'out/main.wasm').read_bytes()
            (test / 'main.lang-go').write_text('struct Row { x: int }\nfn memory(r: Row): int => r.x\n', encoding='utf-8')
            try:
                run(*cmd, 'build', 'wasm', cwd=test)
            except subprocess.CalledProcessError as err:
                if err.returncode != 1 or 'memory' not in err.stderr:
                    raise
            else:
                raise AssertionError(f'{name} 应拒绝重名导出')
            if (test / 'out/main.wasm').read_bytes() != previous:
                raise AssertionError(f'{name} 编译失败后改写了上次的产物')
            (path / 'main.lang-go').write_bytes(source)
            start = time.perf_counter_ns()
            run(*cmd, 'build', 'wasm', cwd=d)
            ms = (time.perf_counter_ns() - start) / 1e6
            modules[name] = (path / 'out/main.wasm').read_bytes()
            (OUT / (name + '.wasm')).write_bytes(modules[name])
            builds[name] = dict(buildMs=ms, bytes=len(modules[name]))
    return modules, builds


def main():
    OUT.mkdir(parents=True, exist_ok=True)
    version = run(NODE, '-v').strip()
    if not version.startswith('v24.'):
        raise RuntimeError(f'验收需要 Node.js 24，当前 {version}')
    modules, builds = build()
    print('build', builds, flush=True)
    run(NODE, HERE / 'fixtures.mjs', OUT / 'fixtures.json')
    fixtures = json.loads((OUT / 'fixtures.json').read_text(encoding='utf-8'))
    driver = wt.wat2wasm((HERE / 'adapter.wat').read_text(encoding='utf-8'))
    (OUT / 'adapter.wasm').write_bytes(driver)

    def b64(b):
        return base64.b64encode(b).decode('ascii')

    payload = dict(modules={k: b64(v) for k, v in modules.items()}, adapter=b64(driver), fixtures=fixtures)
    script = (HERE / 'host.js').read_text(encoding='utf-8')
    script += '\nconst result = runCart(' + json.dumps(payload, separators=(',', ':')) + ');'
    (OUT / 'node.cjs').write_text(script + '\nconsole.log(JSON.stringify(result))', encoding='utf-8')
    node = json.loads(run(NODE, OUT / 'node.cjs'))
    print('Node', version, node, flush=True)
    page = OUT / 'browser.html'
    page.write_text('<!doctype html><meta charset=utf-8><body><script>try {\n' + script +
                    '\nresult.browser = navigator.userAgent; document.body.textContent = JSON.stringify(result);'
                    '} catch (e) {document.body.textContent = String(e.stack)}</script>', encoding='utf-8')
    with tempfile.TemporaryDirectory(ignore_cleanup_errors=True) as profile:
        html = run(os.environ['CHROMIUM'], '--headless', '--no-first-run', '--disable-background-networking',
                   '--user-data-dir=' + profile, '--dump-dom', page.as_uri())
    body = html.split('<body>', 1)[-1].split('</body>', 1)[0]
    if not body.startswith('{'):
        raise RuntimeError('Chromium: ' + body[:800])
    chromium = json.loads(body)
    browser = chromium.pop('browser')
    print('Chromium', browser, chromium, flush=True)
    service = {}
    engine = wt.Engine()
    for name, wasm in modules.items():
        data = wrap(wasm, driver)
        (OUT / (name + '.component.wasm')).write_bytes(data)
        service[name] = check(engine, component.Component(engine, data), fixtures, name)
        print('Wasmtime', name, service[name], flush=True)
    for host in (node, chromium, service):
        if host.keys() != modules.keys() or any(r['count'] != 78255 for r in host.values()):
            raise RuntimeError('验收矩阵不完整')
    report = dict(builds=builds, nodeVersion=version, browser=browser,
                  wasmtimeVersion=package_version('wasmtime'), pythonVersion=sys.version.split()[0],
                  node=node, chromium=chromium, wasmtime=service)
    (OUT / 'report.json').write_text(json.dumps(report, indent=2) + '\n', encoding='utf-8')


if __name__ == '__main__':
    try:
        main()
    except subprocess.CalledProcessError as error:
        print((error.stderr or error.stdout or '')[:2000], file=sys.stderr)
        raise
