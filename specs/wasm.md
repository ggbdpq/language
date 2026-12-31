# Wasm 核心模块与宿主接口

第一阶段以[多商品结算](../benchmarks/cart/main.lang-go)为互操作样例。五套 CLI 在程序目录中执行 `build wasm`，从各自的带类型中间表示生成 `out/main.wasm`。Go、TypeScript、Python 使用 Core IR，Rust、C# 在降到栈式指令前使用 HIR。构建纯计算模块不需要 Wasmtime、WAT 工具、其他编译器或解释器服务。

## 函数库与可执行程序

`build wasm` 优先保留已有函数库接口。需要标准输出、全局绑定或动态值等运行时功能且声明了 `fn main()` 时，编译器生成[可执行模块](../runtime/wasm/README.md)。两种产物都不会在实例化时自动执行。可用 `WebAssembly.Module.imports` 区分。

| 产物 | 导入 | 调用方式 |
|---|---|---|
| 标量和购物车函数库 | 无 | 按源函数名调用，复合值使用下述布局 |
| 运行时程序 | `lang` 下的内存、常量区基址和值操作函数 | 显式调用 `main`，从同一实例配对的运行时读取输出 |

用户函数体、分支、循环、短路和调用由各编译器直接生成 Wasm 指令。运行时提供值、词法环境和标准库。执行时不读取源代码、AST、IR 或样例清单。构建失败不得切换到解释器执行。

## 函数库的数据布局

函数库使用 wasm32，无导入、无启动函数。顶层函数按原名导出。若有 `main`，实例化时也不自动调用。复合值模块额外导出 `memory`，同名函数会触发构建错误。标量示例保留[原有接口](../impls/go/examples/wasm/README.md)。

| 源类型 | 核心模块类型 | 约定 |
|---|---|---|
| `int` | `i64` | 有符号 64 位。JS 调用使用 BigInt。 |
| `bool` | `i32` | 非零输入为真，返回 0 或 1。 |
| 整数结构体 `T` | `i32` | 字节地址。按声明顺序紧密排列，每个字段 8 字节。 |
| `[T]` | `i32` | 头部地址。偏移 0 为 u32 长度，偏移 4 留空，偏移 8 为连续记录。空数组也传有效头部。 |
| `Result[int, error]` | `(i64, i32)` | 成功为 (数值, 0)，失败为 (0, 错误消息地址)。负数也能表示成功。 |

内存使用小端序，初始两页，每页 65,536 字节。第一页供常量使用，从偏移 8 开始，每条消息为 u32 字节数和 UTF-8 字节串。地址 0 保留。第二页开始写入 8 字节对齐的输入。原始调用方负责检查长度、地址、整数范围及区域互不重叠，不能直接把外部传来的整数当指针。

宿主在每次调用前复制输入，返回后先把复合值复制到自己的存储，再回收本次临时区。地址可能指向输入区，不能跨调用保留视图。当前记录只读。一个实例同一时刻只服务一次调用。JS 适配器重用固定偏移，组件通过 `post-return` 重置分配位置。回收不要求收缩线性内存。

## 结算调用

`checkout(items, coupons)` 接收两个数组头部地址。商品行依次为单价、数量、库存，券依次为种类、门槛、优惠值。每行 24 字节。下面在 Node.js 的程序目录中直接调用已编译的购物车。

```js
import { readFileSync } from 'node:fs'
const { instance } = await WebAssembly.instantiate(readFileSync('out/main.wasm'))
const { memory, checkout } = instance.exports
const input = new BigInt64Array(memory.buffer, 65536, 14)
input.set([2n, 4000n, 2n, 2n, 2000n, 1n, 5n])
input.set([2n, 1n, 0n, 1250n, 2n, 9000n, 800n], 7)
const [cents, err] = checkout(65536, 65536 + 7 * 8)
if (err) {
    const len = new DataView(memory.buffer).getUint32(err, true)
    throw Error(new TextDecoder().decode(new Uint8Array(memory.buffer, err + 4, len)))
}
console.log(cents) // 9350n
```

此例使用小端机器。可移植的显式小端读写见 [host.js](../benchmarks/cart/wasm/host.js)。浏览器和 Node.js 都直接调用同一核心模块。Wasmtime 使用[组件封装](../benchmarks/cart/wasm/component.wat)，两个参数都是 `list<tuple<s64,s64,s64>>`，返回 `result<s64,string>`。服务端启用 WASI Preview 2 链接器。纯计算无需文件、网络或其他外部导入。

[批量驱动](../benchmarks/cart/wasm/adapter.wat)只处理参数和结果、改变再还原一行数量并调用 `checkout`。每个输入列表最多 1,024 行，单批至多 512 单。偏移 65,536 留给返回描述，65,552 预留空列表，65,568 开始分配带头部的输入，122,880 起存放每单 16 字节的结果。组件限制与业务的 1,000 行限制独立，1,001 行仍由被测函数返回 `CART_SIZE`。

## 语义覆盖与限制

可执行程序已覆盖现有运行样例中的导入、全局绑定、方法、泛型擦除、枚举和匹配、闭包、引用、字符串、数组、映射、JSON、任务与通道。结构体按值复制，数组共享存储，引用指向可重新赋值的变量。区间遍历只保存当前位置和终点。程序模式在运行时检测整数除零。区间 [−2³⁰, 2³⁰) 内的整数直接编码，布尔值复用固定槽位。较大的映射用哈希表索引有序键值。循环使用运行时的 `mark` 和 `reclaim` 回收临时对象，详见[动态值回归与测量](../benchmarks/p0/README.md)。连续浮点数组使用 `array`，纯累加循环通过 `sum` 尝试数值归约。需配套支持 SIMD128 的[程序运行时](../benchmarks/p1/README.md)。Go 函数库保留严格的静态检查和 `--no-opt`。

程序模块的调用入口按实参数量区分。接收者先于参数求值，前序结构体值必须在求值下一项前复制。三个及以上实参沿用列表。新版程序需要配套运行时，零导入函数库不受影响。详见[动态调用与验收](../benchmarks/p2/README.md)。

现有任务和通道样例使用确定性的同步执行。通用调度和死锁检测、文件、网络、`extern` 授权调用、任意复合值的宿主传参和完整运行时错误映射仍需扩展。函数库可传入的复合值限于上表。通过现有样例不能证明所有规范条款已实现。

## 购物车优化依据

对相同局部记录的同一字段，若常量满足 `0 ≤ lo ≤ hi ≤ 2⁶³−1`，可将 `x < lo || x > hi` 合并成 `u64(x - lo) > hi - lo`。区间内差值位于 0 到区间宽度之间。高于上界时差值超过宽度。低于下界时，回绕后的最小值为 `2⁶³ - lo`，仍超过最大宽度 `2⁶³ - 1 - lo`。因此该变换覆盖最小有符号整数。保留前缀短路，不合并不同记录或函数调用。边界反例见 [probe.mjs](../benchmarks/cart/wasm/probe.mjs)。

完整口径见[需求澄清](../docs/2026-12-29-五套编译器全量Wasm支持-需求澄清.md)，运行数据和复现方式见[验证记录](../benchmarks/cart/wasm/README.md)。
