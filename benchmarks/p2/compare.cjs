// 各提供一组 CLI（或已编译的 .wasm）和同版运行时。
const { strictEqual } = require("node:assert/strict")
const { execFileSync } = require("node:child_process")
const { mkdtempSync, readFileSync, rmSync, writeFileSync } = require("node:fs")
const { tmpdir } = require("node:os")
const { join, resolve } = require("node:path")

const paths = process.argv.slice(2, 6).map(p => resolve(p))
const fixture = process.argv[6]
strictEqual(paths.length, 4, "需要两组 CLI 和 lang_rt.wasm 路径")
const load = p => new WebAssembly.Module(readFileSync(p))
const expected = fixture ? readFileSync(join(fixture, "stdout.txt"), "utf8").trimEnd() + "\n" : "94272650 151\n"
const source = fixture ? readFileSync(join(fixture, "main.lang-go"), "utf8") : ["../cart/main.lang-go", "checkout.lang-go"]
    .map(file => readFileSync(join(__dirname, file), "utf8")).join("\n")

function build(cli, runtime) {
    if (cli.endsWith(".wasm")) return { app: load(cli), rt: load(runtime), samples: [] }
    const cwd = mkdtempSync(join(tmpdir(), "lang-go-cart-"))
    try {
        writeFileSync(join(cwd, "main.lang-go"), source)
        execFileSync(cli, ["build", "wasm"], { cwd })
        return { app: load(join(cwd, "out/main.wasm")), rt: load(runtime), samples: [] }
    } finally {
        rmSync(cwd, { recursive: true, force: true })
    }
}

function run({ app, rt, samples }, measure) {
    const lang = new WebAssembly.Instance(rt).exports
    const { main } = new WebAssembly.Instance(app, { lang }).exports
    const start = performance.now()
    main()
    const ms = performance.now() - start
    const memory = lang.memory.buffer
    const out = Buffer.from(memory, lang.stdout_ptr(), lang.stdout_len())
    strictEqual(out.toString(), expected)
    if (measure) samples.push([ms, memory.byteLength / 1048576])
}

const before = build(paths[0], paths[1])
const after = build(paths[2], paths[3])
for (let round = 0; round <= 5; round++) {
    for (const v of [before, after, after, before]) run(v, round > 0)
}
for (const [name, v] of Object.entries({ before, after })) {
    const median = column => {
        const xs = v.samples.map(row => row[column]).sort((a, b) => a - b)
        return (xs[4] + xs[5]) / 2
    }
    console.log(name, { ms: median(0), MiB: median(1) })
}
