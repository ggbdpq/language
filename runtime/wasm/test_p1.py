"""五套 CLI，真实文件和回环 HTTP；缺失任一授权都必须拒绝。"""
import base64
from contextlib import closing
import http.client
import http.server
import json
import os
import tempfile
import threading
from pathlib import Path

from check import COMMANDS, HERE, NODE, run, js, service
from grants import execute

PROGRAM = """extern "go" {
    fn readFile(key: string): string
    fn writeFile(key: string, text: string)
    fn httpGet(url: string): string
    fn plus(n: int, d: int): int
}
fn main() {
    let data = readFile("input")
    writeFile("output", data)
    println(httpGet("URL"), data, plus(9007199254740993, 7))
}
"""
TASKS = """fn sendOne(ch: chan[int], n: int) { send(ch, n) }
fn relay(a: chan[int], b: chan[int]) { send(b, recv(a)) }
fn main() {
    let a = makeChan()
    let b = makeChan()
    go relay(a, b)
    send(a, 42)
    println(recv(b))
    go relay(a, b)
    go sendOne(a, 7)
    println(recv(b))
    for i in 0..1200 { go sendOne(a, i) }
    println(recv(a))
    for i in 1..1199 { recv(a) }
    println(recv(a))
    println(recv(a))
}
"""
TASK_OUTPUT = 'Ok(Ok(42))\nOk(Ok(7))\nOk(0)\nOk(1199)\nErr(error{msg: "channel 空"})\n'
EXPECTED = "local 文件 9007199254741000\n"

TEST = r"""
async function test(modules, runtime, url, read, write) {
    const grants = {
        readFiles: new Map([['input', read]]),
        writeFiles: new Map([['output', write]]),
        urls: new Set([url]),
        extern: new Map([['go.plus', (n, d) => n + d]])
    }
    for (const [name, mod] of Object.entries(modules)) {
        const value = await execute(mod, runtime, grants)
        if (value !== 'local 文件 9007199254741000\n') throw Error(name + ': ' + value)
        for (const [field, fn] of Object.entries({readFiles:'readFile', writeFiles:'writeFile', urls:'httpGet', extern:'plus'})) {
            try { await execute(mod, runtime, {...grants, [field]: undefined}) }
            catch (err) { if (err.message === 'missing capability: go.' + fn) continue; throw err }
            throw Error(name + ' did not deny ' + field)
        }
    }
}
"""


class Local(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        if self.path not in ("/", "/data"):
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.end_headers()
        self.wfile.write(self.server.page if self.path == "/" else b"local")


def build(root, name, cli, source):
    d = root / name
    d.mkdir()
    (d / "main.lang-go").write_text(source, encoding="utf-8")
    result = run([*cli, "build", "wasm"], d)
    if result.returncode:
        raise RuntimeError(name, result.stderr)
    return (d / "out/main.wasm").read_bytes()


def main(root, server):
    url = f"http://127.0.0.1:{server.server_port}/data"
    tasks, modules = {}, {}
    for name, cli in COMMANDS.items():
        tasks[name] = build(root, name, cli, TASKS)
        modules[name] = build(root, name + "-ffi", cli, PROGRAM.replace("URL", url))
    for results in (js(tasks, root, False), js(tasks, root, True), service(tasks)):
        for name in tasks:
            assert results[name] == [TASK_OUTPUT, "", 0], (name, results[name])
    print("FIFO, GC, nested scheduling and deadlock: 15/15")

    def get():
        with closing(http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=5)) as client:
            client.request("GET", "/data")
            return client.getresponse().read().decode()

    src, dest = root / "input", root / "output"
    src.write_text("文件", encoding="utf-8")
    grants = dict(reads={"input": lambda: src.read_text(encoding="utf-8")},
                  writes={"output": lambda data: dest.write_text(data, encoding="utf-8")},
                  urls={url: get}, extern={"go.plus": lambda x, y: x + y})
    for name, data in modules.items():
        assert execute(data, **grants) == EXPECTED, name
        assert dest.read_text(encoding="utf-8") == "文件"
        for key in grants:
            try:
                execute(data, **{**grants, key: {}})
            except PermissionError as e:
                assert "missing capability: go." in str(e)
            else:
                raise AssertionError((name, key))
    print("Wasmtime component grants: 25/25")

    encoded = {k: base64.b64encode(v).decode() for k, v in modules.items()}
    rt = base64.b64encode((HERE / "lang_rt.wasm").read_bytes()).decode()
    code = (HERE / "host.cjs").read_text(encoding="utf-8") + "\n" + TEST + f"""
const modules = {json.dumps(encoded)}
const bytes = s => Uint8Array.from(atob(s), c => c.charCodeAt(0))
for (const k in modules) modules[k] = bytes(modules[k])
const rt = new WebAssembly.Module(bytes('{rt}'))
const url = '{url}'
"""
    script = root / "test.cjs"
    script.write_text(code + """
const fs = require('node:fs/promises')
test(modules, rt, url, () => fs.readFile('input','utf8'), s => fs.writeFile('node-output',s))
    .then(() => console.log('ok')).catch(e => { console.error(e); process.exitCode = 1 })
""", encoding="utf-8")
    result = run([NODE, script], root)
    assert (result.returncode, result.stdout) == (0, "ok\n"), result.stderr
    assert (root / "node-output").read_text(encoding="utf-8") == "文件"
    print("Node grants: 25/25")
    server.page = ("<body><script>" + code + """
let copied
test(modules, rt, url, () => '文件', x => { copied = x })
    .then(() => document.body.textContent = copied)
    .catch(e => document.body.textContent = e.stack)
</script></body>""").encode()
    dom = run([os.environ["CHROMIUM"], "--headless", "--no-first-run",
               "--disable-background-networking", "--user-data-dir=" + str(root / "profile"),
               "--virtual-time-budget=15000", "--dump-dom", url[:-4]], root, check=True).stdout
    assert "<body>文件</body>" in dom, dom[-450:]
    print("Chromium grants: 25/25")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(ignore_cleanup_errors=True) as tmp, \
            http.server.ThreadingHTTPServer(("127.0.0.1", 0), Local) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            main(Path(tmp), server)
        finally:
            server.shutdown()
