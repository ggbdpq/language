// CLI 只传宿主身份和自身启动参数。只在 bootstrap 时执行固定的编译器源码；
// 用户程序只作为原生前端的 stdin，绝不拼进 JS 或 shell。
import { spawnSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { existsSync, lstatSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, renameSync, rmSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'

const [host, mode, ...seed] = process.argv.slice(2)
const home = import.meta.dirname
const core = readFileSync(join(home, 'compiler.lang-go'))
const runtime = join(home, 'runtime.c')
const lower = join(home, 'lower.py')
const values = join(home, 'values.cpp')
const hash = data => createHash('sha256').update(data).digest('hex')
const fingerprint = hash(Buffer.concat([core, ...[runtime, lower, join(home, 'typed.py'), values, import.meta.filename].map(f => readFileSync(f))]))
const flags = ['-O3', '-Wno-override-module']
const install = join(home, 'out', host)
const suffix = process.platform === 'win32' ? '.exe' : ''
const compiler = join(install, 'compiler' + suffix)

function run(exe, args, cwd, input) {
    const r = spawnSync(exe, args, { cwd, input, maxBuffer: 64 << 20, timeout: 120000 })
    if (r.error) throw r.error
    if (r.status !== 0) throw Error(r.stderr.toString().trim() || r.stdout.toString().trim() ||
        exe + ' failed: ' + (r.signal ?? r.status))
    return r.stdout
}

function stage(dir, name, ll) {
    const file = join(dir, name + '.ll')
    const exe = join(dir, name + suffix)
    writeFileSync(file, ll)
    run('clang', [...flags, '-DLANG_COMPILER', file, runtime, '-o', exe], dir)
    return run(exe, [], dir, core)
}

function bootstrap(dir) {
    // 外层仅把同一份源码按字符喂给 translate；没有预制的 IR 或编译器二进制。
    const source = core.toString('utf8')
    const entry = '\nfn main() {\n    let chars: [string] = []\n    for c in ' + JSON.stringify(source) +
        ' {\n        push(chars, c)\n    }\n    translate(chars, false)\n}\n'
    writeFileSync(join(dir, 'main.lang-go'), source + entry)
    run(seed[0], [...seed.slice(1), 'build', 'js'], dir)
    const zero = run(process.execPath, [join(dir, 'out/main.mjs')], dir)
    const one = stage(dir, 'stage0', zero)
    const two = stage(dir, 'stage1', one)
    if (!zero.length || !zero.equals(one) || !one.equals(two)) throw Error('bootstrap IR mismatch')
    run('clang', ['-O3', '-c', runtime, '-o', 'runtime.o'], dir)
    run('clang++', ['-std=c++17', '-O2', '-c', values, '-o', 'values.o'], dir)
    writeFileSync(join(dir, 'stage2.ll'), two)
    writeFileSync(join(dir, 'stamp'), fingerprint)
    for (const file of ['stage0.ll', 'stage1.ll', 'stage2.ll', 'runtime.o', 'values.o']) renameSync(join(dir, file), join(install, file))
    renameSync(join(dir, 'stage1' + suffix), compiler)
    renameSync(join(dir, 'stamp'), join(install, 'stamp'))
    console.log(host, 'stage0 == stage1 == stage2', hash(two), two.length)
}

// 标量语法由核心自己识别。仅解析/类型诊断允许进入标准前端；
// 绝不吞掉自举、进程或链接失败。静态布局交给 Clang，动态值仍由自举核心生成。
function compile(dir) {
    const files = readdirSync('.').filter(f => f.endsWith('.lang-go') && !f.endsWith('_test.lang-go'))
    let diagnostic
    if (files.length === 1 && files[0] === 'main.lang-go') {
        const input = readFileSync(files[0])
        try {
            return { ll: run(compiler, [], dir, input), boxed: false }
        } catch (err) {
            if (!/^native line [0-9]+:/.test(err.message)) throw err
            // 静态证明失败是最终裁决，不能让不理解契约的前端重新解释。
            if (/^native line [0-9]+: (?:requires|ensures) unproved:/.test(err.message)) throw err
            diagnostic = err.message
        }
    }
    let source
    try {
        source = run(process.env.LANG_GO_PYTHON || 'python3', ['-I', '-X', 'utf8', lower], process.cwd())
    } catch (err) {
        if (diagnostic) throw Error(diagnostic + '\n' + err.message)
        throw err
    }
    if (source.toString('ascii', 0, 8) === '// typed') {
        // Clang 可能在优化后的 IR 保留 DIFile。不要把本次构建的随机临时目录写入产物。
        const ll = run('clang++', [...flags, '-std=c++17', '-fwrapv', '-ffp-contract=off', '-fdebug-compilation-dir=.',
            '-S', '-emit-llvm', '-x', 'c++', '-', '-o', '-'], dir, source)
        return { ll, typed: true }
    }
    return { ll: run(compiler, ['--lowered'], dir, source), boxed: true }
}

function ready() {
    if (!existsSync(compiler) || readFileSync(join(install, 'stamp'), 'utf8') !== fingerprint) {
        throw Error('请先使用本套 CLI 执行 bootstrap')
    }
}

function frontend() {
    const input = readFileSync(0)
    // 仅原生语法分析器给出的字节区间可以被隐藏；证明失败时没有输出。
    const code = input.toString().replace(/"(?:\\.|[^"\\])*"|\/\/[^\n]*/g, ' ')
    if (/\b(?:requires|ensures)\b\s*(?:-|\w)/.test(code)) {
        ready()
        const files = readdirSync('.').filter(f => f.endsWith('.lang-go'))
        if (files.length !== 1 || files[0] !== 'main.lang-go' || seed[0] !== 'main.lang-go')
            throw Error('contracts require a standalone main.lang-go')
        const ir = run(compiler, [], process.cwd(), input).toString()
        for (const [, start, end] of ir.matchAll(/^; contract-range (\d+) (\d+)$/gm)) {
            for (let i = Number(start); i < Number(end); i++)
                if (input[i] !== 10 && input[i] !== 13) input[i] = 32
        }
    }
    process.stdout.write(input)
}

function build(dir, out) {
    ready()
    const { ll, boxed, typed } = compile(dir)
    if (mode === 'contracts') {
        console.log('contracts: ok')
        return
    }
    const file = join(dir, 'main.ll')
    writeFileSync(file, ll)
    if (mode === 'native') {
        if (!/^define (?:dso_local )?(?:noundef )?i64 @lg_main\(\)/m.test(ll.toString())) throw Error('native 需要 fn main()')
        const objects = [join(install, 'runtime.o')]
        if (boxed) objects.push(join(install, 'values.o'))
        run(boxed || typed ? 'clang++' : 'clang', [...flags, file, ...objects, '-o', join(dir, 'main' + suffix)], dir)
        renameSync(join(dir, 'main' + suffix), join(out, 'main' + suffix))
        console.log('out/main' + suffix)
    } else {
        renameSync(file, join(out, 'main.ll'))
        console.log('out/main.ll')
    }
}

try {
    if (!['go', 'typescript', 'python', 'rust', 'csharp'].includes(host) ||
        !['bootstrap', 'contracts', 'frontend', 'llvm', 'native'].includes(mode)) throw Error('invalid native invocation')
    const out = mode === 'bootstrap' ? install : ['contracts', 'frontend'].includes(mode) ? undefined : resolve('out')
    if (out) {
        mkdirSync(out, { recursive: true })
        if (!lstatSync(out).isDirectory()) throw Error('expected output directory')
    }
    if (mode === 'frontend') frontend()
    else if (mode === 'contracts') build(process.cwd())
    else {
        const dir = mkdtempSync(join(out, '.native-'))
        try {
            if (mode === 'bootstrap') bootstrap(dir)
            else build(dir, out)
        } finally {
            rmSync(dir, { recursive: true, force: true })
        }
    }
} catch (err) {
    console.error(err.message)
    process.exitCode = 1
}
