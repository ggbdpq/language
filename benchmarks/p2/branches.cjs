// 观察实际调用，避免只增加导入却没有用到快速路径。
const { ok } = require("node:assert/strict")
const { readFileSync } = require("node:fs")
const { resolve } = require("node:path")

const load = file => new WebAssembly.Module(readFileSync(file))
const runtime = load(resolve(__dirname, "../../runtime/wasm/lang_rt.wasm"))
const base = new WebAssembly.Instance(runtime).exports
const lang = { ...base }
const pending = new Set([
    "param", "snapshot", "enter0", "enter1", "enter2", "enter",
    "method1", "method2", "method", "builtin2", "builtin",
    "variant0", "variant1", "variant2", "variant",
])
for (const name of pending) {
    lang[name] = (...args) => {
        pending.delete(name)
        return base[name](...args)
    }
}
new WebAssembly.Instance(load(process.argv[2]), { lang }).exports.main()
ok(!pending.size, "未覆盖调用路径 " + [...pending].join(", "))
