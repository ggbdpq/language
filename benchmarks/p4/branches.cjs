// 四次只读扫描走连续投影，最后的字段写入保留普通迭代。
const { strictEqual } = require("node:assert/strict")
const { readFileSync } = require("node:fs")
const { resolve } = require("node:path")
const load = path => new WebAssembly.Module(readFileSync(path))
const rt = new WebAssembly.Instance(load(resolve(__dirname, "../../runtime/wasm/lang_rt.wasm"))).exports
let scans = 0
let reads = 0
let intReads = 0
const lang = {
    ...rt,
    project(...args) { scans++; return rt.project(...args) },
    int_slot(...args) { intReads++; return rt.int_slot(...args) },
    slot(...args) { reads++; return rt.slot(...args) },
}
new WebAssembly.Instance(load(process.argv[2]), { lang }).exports.main()
strictEqual(scans, 4)
// 最后两行各读两次，加上 other[0].qty。前四次扫描的整数运算均从局部变量读。
strictEqual(reads, 5)
strictEqual(intReads, 0)
