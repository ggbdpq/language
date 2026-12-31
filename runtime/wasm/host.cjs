// 只按精确名称授权；路径由应用捕获，程序不能拼接宿主路径或扩大权限。
async function dispatch(grants, name, args) {
    const [key, value] = args
    switch (name) {
        case 'go.readFile':
            if (args.length === 1 && typeof key === 'string' && grants.readFiles?.has(key))
                return grants.readFiles.get(key)()
            break
        case 'go.writeFile':
            if (args.length === 2 && typeof key === 'string' && typeof value === 'string' && grants.writeFiles?.has(key)) {
                await grants.writeFiles.get(key)(value)
                return
            }
            break
        case 'go.httpGet':
            if (args.length === 1 && typeof key === 'string' && grants.urls?.has(key)) {
                const url = new URL(key)
                if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) break
                const res = await fetch(url, { redirect: 'error', credentials: 'omit',
                    referrerPolicy: 'no-referrer', signal: AbortSignal.timeout(10000) })
                if (!res.ok) throw Error('HTTP ' + res.status)
                return res.text()
            }
            break
        default:
            if (grants.extern?.has(name)) return grants.extern.get(name)(...args)
    }
    throw Error('missing capability: ' + name)
}

function execute(binary, runtime, grants) {
    const mod = new WebAssembly.Module(binary)
    const linked = WebAssembly.Module.imports(mod).length !== 0
    const lang = linked ? new WebAssembly.Instance(runtime).exports : undefined
    const decode = (ptr, size) => new TextDecoder('utf-8', { fatal: true }).decode(
        new Uint8Array(lang.memory.buffer, ptr, size))
    const read = key => decode(lang[key + '_ptr'](), lang[key + '_len']())
    const imports = { lang }
    if (linked && grants) {
        if (!WebAssembly.Suspending) throw Error('extern requires WebAssembly JSPI')
        const host = new WebAssembly.Suspending(async (p, n) => {
            const request = decode(lang.host_request(p, n), lang.host_size())
            // 用单元素十进制字符串数组传 i64，避免经过 JS Number 丢失精度。
            const [name, ...args] = JSON.parse(request)
            let result = await dispatch(grants, name, args.map(x => Array.isArray(x) ? BigInt(x[0]) : x))
            if (typeof result === 'bigint') result = [String(result)]
            else if (result === undefined) result = null
            else if (typeof result !== 'string' && typeof result !== 'boolean' && !Number.isFinite(result))
                throw Error('unsupported extern result: ' + name)
            const bytes = new TextEncoder().encode(JSON.stringify(result))
            const ptr = lang.host_buffer(bytes.length)
            new Uint8Array(lang.memory.buffer, ptr, bytes.length).set(bytes)
            return lang.host_result()
        })
        imports.lang = { ...lang, host }
    }
    const app = new WebAssembly.Instance(mod, imports).exports
    if (typeof app.main !== 'function') throw Error('Wasm 入口 main 缺失')
    function failed(err) {
        if (lang && lang.error_len()) throw Error(read('error'))
        throw err
    }
    if (linked && grants)
        return WebAssembly.promising(app.main)().then(() => read('stdout'), failed)
    try {
        app.main()
    } catch (err) {
        failed(err)
    }
    return lang ? read('stdout') : ''
}

if (typeof module !== 'undefined') module.exports = execute
