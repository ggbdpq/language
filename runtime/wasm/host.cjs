// 核心程序与标准库分别实例化。两者都不接受宿主提供的业务逻辑。
function execute(binary, runtime) {
    const mod = new WebAssembly.Module(binary)
    const linked = WebAssembly.Module.imports(mod).length !== 0
    const lang = linked ? new WebAssembly.Instance(runtime).exports : undefined
    const app = new WebAssembly.Instance(mod, { lang }).exports
    if (typeof app.main !== 'function') throw Error('Wasm 入口 main 缺失')
    const read = key => new TextDecoder('utf-8', { fatal: true }).decode(
        new Uint8Array(lang.memory.buffer, lang[key + '_ptr'](), lang[key + '_len']()))
    try {
        app.main()
    } catch (err) {
        if (lang && lang.error_len()) throw Error(read('error'))
        throw err
    }
    return lang ? read('stdout') : ''
}

if (typeof module !== 'undefined') module.exports = execute
