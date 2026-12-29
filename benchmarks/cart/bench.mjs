import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { cpus } from 'node:os'
import { join } from 'node:path'
import { hrtime } from 'node:process'
import { cases, expected, orderCount, sizes } from './cases.mjs'
import { driver } from './driver.mjs'

const { LANG_GO_BASE, LANG_GO, GRACE, ICHOR, ZIG, GRACE_SRC, ICHOR_SRC } = process.env
assert(GRACE_SRC && ICHOR_SRC, '需要 GRACE_SRC 和 ICHOR_SRC 指向对应版本的源码目录')
const check = process.argv.includes('--check')
const windows = process.platform === 'win32'
const root = import.meta.dirname

function build(name, file, compiler) {
    const cwd = join(root, 'out', check ? 'check' : 'bench', name)
    mkdirSync(cwd, { recursive: true })
    const exe = join(cwd, windows ? 'cart.exe' : 'cart')
    const src = readFileSync(join(root, file), 'utf8')
    console.log(name, src.split(/\r?\n/).filter(s => s.trim()).length, '非空行',
        src.replace(/\s/g, '').length, '非空白字符')
    writeFileSync(join(cwd, file), src + driver(file, check))
    const run = (cmd, ...args) => execFileSync(cmd, args, { cwd, windowsHide: true })
    const cc = (...args) => run(ZIG || 'zig', 'cc', '-O3', '-g0', '-Wno-override-module', ...args, '-o', exe)
    if (file.endsWith('.lang-go')) {
        run(compiler, 'build')
        run('go', 'build', '-o', exe, 'out/main.go')
    } else if (file.endsWith('.grace')) {
        run(compiler, 'build', file, '--emit-ir', '--portable-ir', '-o', 'cart.ll')
        const parts = ['core.c', 'swisstable.c', 'sort_crypto_enc.c', 'text_json_sys.c',
            'web_http.c', 'sys_cli.c', 'toml_yaml.c']
        writeFileSync(join(cwd, 'runtime.c'), parts.map(f =>
            readFileSync(join(GRACE_SRC, 'runtime', f), 'utf8')).join('\n'))
        cc('cart.ll', 'runtime.c', ...(windows ? ['-lws2_32'] : []))
    } else {
        run(compiler, 'emit-llvm', file, 'cart.ll', '--rt', join(ICHOR_SRC, 'runtime', 'runtime.ichor'),
            '--arch', 'portable')
        cc('cart.ll')
    }
    return { name, exe, times: [] }
}

const entries = []
if (LANG_GO_BASE) entries.push(build('baseline', 'main.lang-go', LANG_GO_BASE))
entries.push(build('lang-go', 'main.lang-go', LANG_GO || 'lang-go'),
    build('Grace', 'cart.grace', GRACE || 'grace'),
    build('Ichor', 'cart.ichor', ICHOR || 'ichor'))

const answers = check ? cases.map(c => c[3]) : []
for (const n of sizes) {
    let sum = 0
    for (const due of expected(n, orderCount(n, check))) {
        if (check) answers.push(due)
        sum += due
    }
    answers.push(sum)
    console.log(n, '行购物车，校验和', sum)
}

function measure({ name, exe }) {
    const start = hrtime.bigint()
    const output = execFileSync(exe, { windowsHide: true, maxBuffer: 4 << 20 })
    const ms = Number(hrtime.bigint() - start) / 1e6
    const lines = output.toString().trim().split(/\r?\n/)
    assert.equal(lines.length, answers.length, name + ' 输出行数')
    for (const [i, answer] of answers.entries()) {
        const label = check && i < cases.length ? cases[i][0] : '第 ' + (i + 1) + ' 行'
        assert.equal(lines[i], String(answer), name + ' ' + label)
    }
    return ms
}

for (const entry of entries) {
    measure(entry)
    console.log(entry.name, answers.length, '项输出一致')
}
if (!check) {
    const total = sizes.reduce((sum, n) => sum + orderCount(n, false), 0)
    console.log(cpus()[0].model, process.platform, process.arch, total, '单/轮')
    for (let round = 0; round < 12; round++) {
        for (let j = 0; j < entries.length; j++) {
            const entry = entries[(round + j) % entries.length]
            entry.times.push(measure(entry))
        }
    }
    for (const { name, times } of entries) {
        times.sort((a, b) => a - b)
        console.log(name, '中位数', ((times[5] + times[6]) / 2).toFixed(2), 'ms，样本',
            times.map(ms => ms.toFixed(2)).join(' '))
    }
}
