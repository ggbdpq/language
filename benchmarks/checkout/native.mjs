// 同一标量订单结构、同一批输入。编译和校验不计时；每轮包含进程启动及打印。
import { execFileSync } from 'node:child_process'
import { readFileSync, writeFileSync, mkdtempSync, rmSync } from 'node:fs'
import { tmpdir, cpus } from 'node:os'
import { join } from 'node:path'
import { strictEqual } from 'node:assert'

const { LANG_GO, ICHOR, ICHOR_SRC, LOCALSB } = process.env
const count = 8388608
const body = [
    'var state = 42', 'var total = 0', 'var i = 0', 'while i < ' + count + ' {',
    'state = (state * 1664525 + 1013904223) & 2147483647',
    'total += checkout(state & 65535, (state >> 16) & 8191, (state >> 29) & 1)',
    'i += 1', '}', 'println(total)',
].join('\n')
let state = 42, expected = 0
for (let i = 0; i < count; i++) {
    state = (state * 1664525 + 1013904223) & 2147483647
    const amount = state & 65535
    if (!amount) continue
    const discount = state & (1 << 29) ? Math.min(3000, Math.trunc(amount / 10)) : 0
    const net = amount - discount
    expected += Math.max(0, net - ((state >> 16) & 8191)) + (net < 9900 ? 600 : 0)
}
const cwd = mkdtempSync(join(tmpdir(), 'native-orders-'))
const read = file => readFileSync(join(import.meta.dirname, file), 'utf8')
const run = (exe, ...args) => execFileSync(exe, args, { cwd, encoding: 'utf8', timeout: 120000 })
try {
    writeFileSync(join(cwd, 'main.lang-go'), read('main.lang-go') + '\nfn main() {\n' + body + '\n}\n')
    writeFileSync(join(cwd, 'order.ichor'), read('checkout.ichor') + '\npub fn main() -> i64 {\n' + body + '\n0\n}\n')
    run(LANG_GO, 'build', 'native')
    run(LANG_GO, 'build', 'go')
    run('go', 'build', '-o', 'go-orders', 'out/main.go')
    run(ICHOR, 'emit-llvm', 'order.ichor', 'order.ll', '--rt', join(ICHOR_SRC, 'runtime/runtime.ichor'), '--arch', 'portable')
    run('clang', '-O3', '-Wno-override-module', 'order.ll', '-o', 'ichor-orders', '-lm')
    console.log(cpus()[0].model, process.platform, process.arch, count, 'orders, checksum', expected)
    const list = ['out/main', 'go-orders', 'ichor-orders'].map(file => {
        const exe = join(cwd, file)
        const args = LOCALSB ? ['/usr/bin/sandbox-exec', '-f', LOCALSB, exe] : [exe]
        const measure = () => {
            const start = process.hrtime.bigint()
            const out = run(...args)
            const elapsed = Number(process.hrtime.bigint() - start) / 1e6
            strictEqual(out.trim(), String(expected))
            return elapsed
        }
        measure()
        return { file, measure, ms: [] }
    })
    for (let i = 0; i < 21; i++) {
        for (let j = 0; j < list.length; j++) {
            const target = list[(j + i) % list.length]
            target.ms.push(target.measure())
        }
    }
    for (const { file, ms } of list) {
        const sorted = [...ms].sort((a, b) => a - b)
        console.log(file, 'ms P25/50/75', [5, 10, 15].map(i => sorted[i].toFixed(3)), JSON.stringify(ms))
    }
} finally {
    rmSync(cwd, { recursive: true, force: true })
}
