// 三个编译器都从业务源码构建。附加相同数据生成逻辑，单笔和批量两种口径分开计时。
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { cpus } from 'node:os'
import { join } from 'node:path'
import { hrtime } from 'node:process'

const dir = import.meta.dirname
const loop = `
    var state = seed
    var total = 0
    var i = 0
    while i < count {
        state = (state * 1664525 + 1013904223) & 2147483647
        total += checkout(state & 65535, (state >> 16) & 8191, (state >> 29) & 1)
        i += 1
    }
`
const batch = `\nfn batch(seed: int, count: int): int {${loop}    return total\n}\n`
const foreignBatch = `\npub fn batch(seed: i64, count: i64) -> i64 {${loop}    total\n}\n`

function build(name, file, exe, args, harness) {
    const cwd = join(dir, 'out', name)
    mkdirSync(cwd, { recursive: true })
    const src = readFileSync(join(dir, file), 'utf8')
    const local = file.endsWith('.lang-go')
    const input = local ? 'main.lang-go' : file
    writeFileSync(join(cwd, input), src + harness)
    execFileSync(exe, args, { cwd, windowsHide: true })
    const bytes = readFileSync(join(cwd, local ? 'out/main.wasm' : 'main.wasm'))
    const mod = new WebAssembly.Module(bytes)
    assert.deepEqual(WebAssembly.Module.imports(mod), [])
    const { checkout, batch } = new WebAssembly.Instance(mod).exports
    const lines = src.split(/\r?\n/).filter(s => s.trim()).length
    console.log(name, lines, '非空行', src.replace(/\s/g, '').length, '非空白字符')
    return { name, checkout, batch }
}

const lang = process.env.LANG_GO || 'lang-go'
const entries = [
    build('baseline', 'baseline/main.lang-go', lang, ['build', 'wasm'], batch),
    build('lang-go', 'main.lang-go', lang, ['build', 'wasm'], batch),
    build('no-opt', 'main.lang-go', lang, ['build', 'wasm', '--no-opt'], batch),
    build('Grace', 'checkout.grace', process.env.GRACE || 'grace',
        ['build', 'checkout.grace', '--target', 'wasm32', '-o', 'main.wasm'], foreignBatch),
    build('Ichor', 'checkout.ichor', process.env.ICHOR || 'ichor',
        ['build', '--target', 'wasm32', 'checkout.ichor', '-o', 'main.wasm'], foreignBatch),
]

// 独立参考值使用真实金额范围内的精确整数。运费门槛在会员折后、抵券前判断。
function expected(goods, coupon, tier) {
    if (!goods) return 0n
    const net = goods - (tier ? Math.min(Math.floor(goods / 10), 3000) : 0)
    return BigInt(Math.max(0, net - coupon) + (net < 9900 ? 600 : 0))
}

const orders = []
for (const goods of [0, 1, 9, 10, 9899, 9900, 9901, 10998, 10999, 11000, 29999, 30000, 30010, 65535]) {
    for (const coupon of [0, 1, 9899, 9900, goods, goods + 1]) {
        for (const tier of [0, 1]) orders.push([goods, coupon, tier])
    }
}
const seed = 42
const count = 16384
let state = seed
let sum = 0n
const inputs = []
for (let i = 0; i < count; i++) {
    state = (state * 1664525 + 1013904223) & 2147483647
    const row = [state & 65535, (state >> 16) & 8191, (state >> 29) & 1]
    orders.push(row)
    sum += expected(...row)
    inputs.push(row.map(BigInt))
}

for (const e of entries) {
    for (const row of orders) {
        assert.equal(e.checkout(...row.map(BigInt)), expected(...row), e.name + ' ' + row)
    }
    assert.equal(e.batch(BigInt(seed), BigInt(count)), sum, e.name + ' batch')
}
console.log(process.version, process.platform, process.arch, cpus()[0].model)
console.log(orders.length, '逐单核对通过，批量校验和', sum)
if (process.argv.includes('--check')) process.exit(0)

// 计时不包括编译、实例化、输入转换、预热和断言。每轮轮换首位，报告中位数及四分位数。
function measure(label, run) {
    const stats = entries.map(entry => {
        const timed = repeats => {
            let result = 0n
            const start = hrtime.bigint()
            for (let i = 0; i < repeats; i++) result += run(entry)
            const ns = Number(hrtime.bigint() - start)
            assert.equal(result, sum * BigInt(repeats))
            return ns
        }
        let repeats = 1
        while (timed(repeats) < 15e6) repeats *= 2
        return { name: entry.name, repeats, timed, samples: [] }
    })
    for (let round = 0; round < 25; round++) {
        for (let j = 0; j < stats.length; j++) {
            const s = stats[(round + j) % stats.length]
            s.samples.push(s.timed(s.repeats) / (s.repeats * count))
        }
    }
    console.log(label, 'ns/单，中位数 [P25, P75]')
    for (const s of stats) {
        const ns = s.samples.sort((a, b) => a - b)
        console.log(s.name, ns[12].toFixed(2), '[' + ns[6].toFixed(2) + ', ' + ns[18].toFixed(2) + ']')
    }
}

measure('JS 逐单调用', ({ checkout }) => {
    let total = 0n
    for (const [goods, coupon, tier] of inputs) total += checkout(goods, coupon, tier)
    return total
})
const seed64 = BigInt(seed)
const count64 = BigInt(count)
measure('Wasm 批量（含生成输入）', ({ batch }) => batch(seed64, count64))
