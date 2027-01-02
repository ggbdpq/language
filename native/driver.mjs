// CLI 只传宿主身份和自身启动参数。只在 bootstrap 时执行固定的编译器源码；
// 用户程序只作为原生前端的 stdin，绝不拼进 JS 或 shell。
import { spawnSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { existsSync, lstatSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, renameSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { delimiter, dirname, join, resolve, sep } from 'node:path'

const [host, mode, ...seed] = process.argv.slice(2)
const home = import.meta.dirname
const core = readFileSync(join(home, 'compiler.lang-go'))
const runtime = join(home, 'runtime.c')
const lower = join(home, 'lower.py')
const values = join(home, 'values.cpp')
const hash = data => createHash('sha256').update(data).digest('hex')
const fingerprint = hash(Buffer.concat([core, ...[runtime, lower, join(home, 'typed.py'), values, join(home, "direct.c"), join(home, 'arm64.go'), join(home, '../impls/go/armfront/lower.go'), import.meta.filename].map(f => readFileSync(f))]))
const flags = ['-O3', '-Wno-override-module']
const cppFlags = [...flags, '-std=c++17', '-fwrapv', '-ffp-contract=off', '-fdebug-compilation-dir=.']
const install = join(home, 'out', host)
const suffix = process.platform === 'win32' ? '.exe' : ''
const compiler = join(install, 'compiler' + suffix)

function run(exe, args, cwd, input, env = process.env) {
    const r = spawnSync(exe, args, { cwd, input, env, maxBuffer: 64 << 20, timeout: 120000 })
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
    if (process.platform === 'darwin' && process.arch === 'arm64') {
        run('clang', ['-O3', '-DLANG_ARM64', '-c', runtime, '-o', 'arm-runtime.o'], dir)
        run('go', ['build', '-C', join(home, '../impls/go'), '-trimpath', '-o', join(dir, 'arm64'), join(home, 'arm64.go')], dir)
        const library = 'values-' + fingerprint + '.dylib'
        run('clang++', [...cppFlags, '-dynamiclib', '-install_name', '@rpath/' + library, values, '-o', library], dir)
        renameSync(join(dir, library), join(home, 'out', library))
        for (const file of ['arm64', 'arm-runtime.o']) renameSync(join(dir, file), join(install, file))
        run('clang', ['-O2', join(home, 'direct.c'), '-o', 'direct'], dir)
        renameSync(join(dir, 'direct'), join(install, 'direct'))
    }
    run('clang', ['-O3', '-c', runtime, '-o', 'runtime.o'], dir)
    run('clang++', ['-std=c++17', '-O2', '-c', values, '-o', 'values.o'], dir)
    // 只预编译固定标准库头，不复用用户 IR 或对象。
    const prefix = Buffer.from('#include <cstdio>\n#include <cstdlib>\n#include <cstring>\n#include <charconv>\n#include <vector>\n#include <memory>\n')
    run('clang++', [...cppFlags, '-x', 'c++-header', '-', '-o', 'stdlib.pch'], dir, prefix)
    renameSync(join(dir, 'stdlib.pch'), join(install, 'stdlib.pch'))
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
            if (/^native line [0-9]+: (?:(?:requires|ensures) unproved|effect not allowed):/.test(err.message)) throw err
            diagnostic = err.message
        }
    }
    let source
    try {
        source = run(process.env.LANG_GO_PYTHON || 'python3', ['-I', '-S', '-X', 'utf8', lower], process.cwd(), undefined,
            { ...process.env, LANG_GO_PROOF_HOST: host })
    } catch (err) {
        if (diagnostic) throw Error(diagnostic + '\n' + err.message)
        throw err
    }
    if (source.toString('ascii', 0, 8) === '// typed') {
        if (mode === 'native') return { cpp: source, typed: true }
        return { ll: typedIR(dir, source), typed: true }
    }
    return { ll: run(compiler, ['--lowered'], dir, source), boxed: true }
}

// 保留原生构建的两阶段优化；跳过 IR 优化会拖慢结构体循环。
function typedIR(dir, source) {
    const header = join(install, 'stdlib.pch')
    const opts = existsSync(header) ? ['-include-pch', header] : []
    const emit = options => run('clang++', [...cppFlags, ...options, '-S', '-emit-llvm', '-x', 'c++', '-', '-o', '-'], dir, source)
    try {
        return emit(opts)
    } catch (err) {
        if (!opts.length || !/pch|precompiled header/i.test(err.message)) throw err
        return emit([])
    }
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
    if (/\b(?:requires|ensures|with)\b\s*(?:-|\w)/.test(code)) {
        ready()
        // 只遍历实际导入的目录。文件身份按模块根相对路径去重，不跟随符号链接。
        const active = new Set(), seen = new Set(), parts = []
        const current = seed[0].split(sep).join('/')
        let size = 0, offset
        function visit(name) {
            if (active.has(name)) throw Error('contract import cycle: ' + name)
            if (seen.has(name)) return
            const stat = lstatSync(name)
            if (stat.isSymbolicLink()) throw Error('contract import symlink: ' + name)
            active.add(name)
            if (stat.isDirectory()) {
                for (const file of readdirSync(name).sort()) {
                    if (file.endsWith('.lang-go') && !file.endsWith('_test.lang-go'))
                        visit(join(name, file).split(sep).join('/'))
                }
            } else {
                if (!stat.isFile()) throw Error('expected contract source file')
                const text = name === current ? input : readFileSync(name)
                const part = text.toString().replace(/^[ \t]*import[ \t]+"\.\/([\w/-]+)"[ \t]*(?=\r?$)/gm,
                    (line, target) => {
                        let path = dirname(name)
                        for (const segment of target.split('/')) {
                            if (!segment) throw Error('empty import component')
                            path = join(path, segment)
                            if (existsSync(path) && lstatSync(path).isSymbolicLink())
                                throw Error('contract import symlink')
                        }
                        if (!existsSync(path) || !lstatSync(path).isDirectory()) path += '.lang-go'
                        visit(path.split(sep).join('/'))
                        return ' '.repeat(line.length)
                    })
                if (name === current) offset = size
                parts.push(part)
                size += text.length + 1
            }
            active.delete(name)
            seen.add(name)
        }
        visit('.')
        if (offset === undefined) throw Error('contract outside root module')
        const ir = run(compiler, [], process.cwd(), Buffer.from(parts.join('\n'))).toString()
        for (const [, start, end] of ir.matchAll(/^; contract-range (\d+) (\d+)$/gm)) {
            for (let i = Math.max(0, Number(start) - offset); i < Math.min(input.length, Number(end) - offset); i++)
                if (input[i] !== 10 && input[i] !== 13) input[i] = 32
        }
    }
    process.stdout.write(input)
}

// 仅缓存最后一次成功链接。每次仍完整执行前端、导入和证明；键来自本次
// 生成的 IR/C++ 和真实链接输入，而非用户目录中的时间戳或可执行文件。
// arm64 对象直接交给系统链接器；退出 2 专门表示不支持的 IR。
function directLink(dir, data, runtimeObject, dest) {
    if (process.platform !== 'darwin' || process.arch !== 'arm64') return false
    const r = spawnSync(join(install, 'direct'), [], { cwd: dir, input: data, timeout: 30000 })
    if (r.error) throw r.error
    if (r.status === 2) return false
    if (r.status !== 0) throw Error(r.stderr.toString() || 'arm64 emission failed')
    const obj = join(dir, 'main.o')
    writeFileSync(obj, r.stdout)
    const sdk = run('/usr/bin/xcrun', ['--show-sdk-path'], dir).toString().trim()
    const version = process.env.MACOSX_DEPLOYMENT_TARGET || run('/usr/bin/sw_vers', ['-productVersion'], dir).toString().trim()
    run('/usr/bin/ld', ['-arch', 'arm64', '-syslibroot', sdk, '-platform_version', 'macos',
        version, version, obj, runtimeObject, '-lSystem', '-o', dest], dir)
    return true
}

function cachedLink(dir, tool, data, objects, cpp) {
    const dest = join(dir, 'main' + suffix)
    const cache = join(install, 'last-link')
    let key
    if (process.env.LANG_GO_NO_CACHE !== '1') {
        const path = (process.env.PATH || '').split(delimiter)
            .map(p => resolve(p, tool + suffix)).find(p => existsSync(p))
        if (path) {
            const stat = statSync(path)
            const env = ['PATH', 'SDKROOT', 'DEVELOPER_DIR', 'MACOSX_DEPLOYMENT_TARGET',
                'CPLUS_INCLUDE_PATH', 'CPATH', 'LIBRARY_PATH'].map(k => process.env[k])
            key = hash(JSON.stringify([fingerprint, process.platform, process.arch, path, stat.size,
                stat.mtimeMs, env, Boolean(cpp), hash(data), objects.map(f => hash(readFileSync(f)))]))
            if (existsSync(cache)) {
                const packet = readFileSync(cache)
                const body = packet.subarray(128)
                if (packet.subarray(0, 64).toString() === key &&
                    packet.subarray(64, 128).toString() === hash(body)) {
                    writeFileSync(dest, body, { mode: 0o755 })
                    return dest
                }
            }
        }
    }
    if (tool !== 'clang' || !directLink(dir, data, objects[0], dest)) {
        const file = join(dir, 'main.ll')
        writeFileSync(file, cpp ? typedIR(dir, data) : data)
        run(tool, [...flags, file, ...objects, '-o', dest], dir)
    }
    if (key) {
        const temp = mkdtempSync(join(install, '.link-'))
        try {
            const body = readFileSync(dest)
            const file = join(temp, 'entry')
            writeFileSync(file, Buffer.concat([Buffer.from(key + hash(body)), body]))
            renameSync(file, cache)
        } finally {
            rmSync(temp, { recursive: true, force: true })
        }
    }
    return dest
}

function build(dir, out) {
    ready()
    const { ll, cpp, boxed, typed } = compile(dir)
    if (mode === 'contracts') {
        console.log('contracts: ok')
        return
    }
    const file = join(dir, 'main.ll')
    if (mode === 'native') {
        if (!cpp && !/^define (?:dso_local )?(?:noundef )?i64 @lg_main\(\)/m.test(ll.toString())) throw Error('native 需要 fn main()')
        const objects = [join(install, 'runtime.o')]
        if (boxed) objects.push(join(install, 'values.o'))
        const exe = cachedLink(dir, boxed || typed ? 'clang++' : 'clang', cpp || ll, objects, cpp)
        renameSync(exe, join(out, 'main' + suffix))
        console.log('out/main' + suffix)
    } else {
        writeFileSync(file, ll)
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
