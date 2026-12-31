// 检查实际执行的字段读取、整数边界和值传递，防止仅导入新入口却没有使用。
const { deepStrictEqual, strictEqual } = require("node:assert/strict")
const { readFileSync } = require("node:fs")
const { resolve } = require("node:path")

const load = file => new WebAssembly.Module(readFileSync(file))
const base = new WebAssembly.Instance(load(resolve(__dirname, "../../runtime/wasm/lang_rt.wasm"))).exports
const lang = { ...base }
const pending = new Set(["int_slot", "slot", "member", "box_int", "unbox_int"])
for (const name of pending) {
    lang[name] = (...args) => {
        const result = base[name](...args)
        if (pending.delete(name) && (name === "slot" || name === "int_slot")) {
            // 故意给出相邻字段的位置，必须按真实字段名纠正。
            const [obj, key, pos] = args
            strictEqual(base[name](obj, key, pos ^ 1), result)
        }
        return result
    }
}
new WebAssembly.Instance(load(process.argv[2]), { lang }).exports.main()
deepStrictEqual([...pending], [])
