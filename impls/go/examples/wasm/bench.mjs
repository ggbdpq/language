// node bench.mjs [grace.wasm island.wasm]。只读取本地模块，计时不含编译与实例化。
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { cpus } from 'node:os'
import { hrtime } from 'node:process'

function load(path) {
    const module = new WebAssembly.Module(readFileSync(path))
    assert.deepEqual(WebAssembly.Module.imports(module), [])
    return new WebAssembly.Instance(module).exports
}

const modules = {
    'lang-go': load('out/main.wasm'),
    'lang-go --no-opt': load('out/plain.wasm'),
}
const paths = process.argv.slice(2)
if (paths.length) {
    assert.equal(paths.length, 2, '请同时提供 Grace 和 Ichor 的 Wasm 路径')
    modules.Grace = load(paths[0])
    modules.Ichor = load(paths[1])
}
console.log(process.version, process.platform, process.arch, cpus()[0].model)

// 各模块使用相同的八组参数。按时间校准批次，避免给较快的实现只计几百纳秒。
function measure(label, inputs, expected, select) {
    const entries = []
    for (const [name, exports] of Object.entries(modules)) {
        const fn = select(exports, name)
        if (!fn) continue

        for (const [i, arg] of inputs.entries()) {
            assert.equal(fn(arg), expected[i], name + ' ' + label + ' 输入 ' + arg)
        }
        const expectedSum = expected.reduce((a, b) => a + b)

        function batch(count) {
            let checksum = 0n
            const start = hrtime.bigint()
            for (let i = 0; i < count; i++) checksum += fn(inputs[i % inputs.length])
            const elapsed = Number(hrtime.bigint() - start)
            assert.equal(checksum, expectedSum * BigInt(count / inputs.length))
            return elapsed
        }
        let count = inputs.length
        while (batch(count) < 12e6) count *= 2
        entries.push({ name, count, batch, times: [] })
    }

    for (let round = 0; round < 11; round++) {
        const order = round % 2 ? [...entries].reverse() : entries
        for (const e of order) e.times.push(e.batch(e.count) / e.count)
    }
    console.log(label, '每次调用耗时与 lang-go 的比值')
    for (const e of entries) {
        const ns = e.times.sort((a, b) => a - b)[5]
        console.log(e.name.padEnd(18), ns.toFixed(1), 'ns/call', '×' + (ns / entries[0].times[5]).toFixed(2))
    }
}

const eight = (n) => Array.from({ length: 8 }, (_, i) => BigInt(n + i))
for (const n of [10, 1000, 1_000_000]) {
    let a = 0n, b = 1n
    const expected = []
    for (let i = 0; i < n + 8; i++) {
        if (i >= n) expected.push(a)
        const next = BigInt.asIntN(64, a + b)
        a = b
        b = next
    }
    measure('fib ' + n + '..' + (n + 7), eight(n), expected, (m, name) => {
        const fn = name === 'Ichor' ? m.fib_iter : m.fib
        assert.equal(typeof fn, 'function')
        return fn
    })
}

// 两个不适用递推优化的对照。各上游样例只提供其中一个函数。
measure('gcd(x, 18)', eight(48), [6n, 1n, 2n, 3n, 2n, 1n, 18n, 1n],
    (m, name) => name === 'Ichor' ? null : x => m.gcd(x, 18n))
measure('collatz_steps', eight(27), [111n, 18n, 18n, 18n, 106n, 5n, 26n, 13n],
    (m, name) => name === 'Grace' ? null : x => m.collatz_steps(x))
