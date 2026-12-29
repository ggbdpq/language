// 独立小程序覆盖另一种记录宽度、负数成功值、UTF-8 错误与两种循环跳转。
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const mod = new WebAssembly.Module(readFileSync(process.argv[2]))
assert.equal(WebAssembly.Module.imports(mod).length, 0)
const { memory, invoice, echo, equal, invalid, different } = new WebAssembly.Instance(mod).exports
const ptr = 65536
const rows = new BigInt64Array(memory.buffer, ptr)
for (const size of [0, 1, 4, 65, 1000, 1]) {
    rows[0] = BigInt(size)
    for (let i = 0; i < size; i++) {
        rows[1 + i * 2] = BigInt(i - 10)
        rows[2 + i * 2] = BigInt(i % 3)
    }
    const count = Math.min(size, 10)
    let total = -1n
    for (let i = 0; i < count; i++) total += BigInt((i - 10) * (i % 3))
    assert.deepEqual(invoice(ptr), [total, 0])
    const copy = new BigInt64Array(memory.buffer, echo(ptr), size * 2 + 1).slice()
    if (size) {
        rows[2] = -1n
        const [value, err] = invoice(ptr)
        assert.equal(value, 0n)
        const length = new DataView(memory.buffer).getUint32(err, true)
        assert.equal(new TextDecoder().decode(new Uint8Array(memory.buffer, err + 4, length)), '数量无效')
        assert.equal(copy[2], 0n)
    }
}
assert.equal(equal(0, 1), 0)
assert.equal(equal(1, 1), 1)
assert.equal(equal(1, 7), 1)
const edges = [-(1n << 63n), -1n, 0n, 1n, 2n, 7n, 8n, 42n, 43n, (1n << 63n) - 1n]
for (const a of edges) for (const b of edges) {
    rows.set([a, b, b, a])
    assert.equal(invalid(ptr), Number(a < 2n || a > 7n || b < 0n || b > 42n))
    assert.equal(different(ptr, ptr + 16), Number(a < 2n || b > 7n))
}
