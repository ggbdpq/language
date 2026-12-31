// 输出正确还不足以证明编译器启用了归约。只观察真实运行时的返回值。
const { deepStrictEqual } = require("node:assert/strict")
const { readFileSync } = require("node:fs")
const { resolve } = require("node:path")

const load = file => new WebAssembly.Module(readFileSync(file))
const runtime = load(resolve(__dirname, "../../runtime/wasm/lang_rt.wasm"))
const base = new WebAssembly.Instance(runtime).exports
const hits = []
const lang = {
    ...base,
    sum(array, key) {
        const taken = base.sum(array, key)
        hits.push(taken)
        return taken
    },
}
new WebAssembly.Instance(load(process.argv[2]), { lang }).exports.main()
// 空数组、带尾部的小整数、第五项以后才出现的大整数、浮点数组。带 break 的循环不能折叠。
deepStrictEqual(hits, [1, 1, 0, 1])
