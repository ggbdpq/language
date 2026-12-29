# 从 lang-go 直接生成 WebAssembly

在仓库根目录打开 PowerShell，用 Go 1.26 构建当前工作树的编译器，用 Node 调用 [main.lang-go](main.lang-go) 中的函数。整个示例不需要安装第三方依赖。

```powershell
Set-Location -LiteralPath impls/go
go build -o ./examples/wasm/out/lang-go.exe ./cmd/lang-go
Set-Location -LiteralPath examples/wasm
./out/lang-go.exe build wasm
node -e "const m = new WebAssembly.Module(require('node:fs').readFileSync('out/main.wasm')); console.log(new WebAssembly.Instance(m).exports.fib(50n))"
```

预期输出 `12586269025n`。这个标量示例生成的模块没有导入、线性内存和启动函数。所有顶层函数都按原名导出，宿主选择调用哪一个。即使定义了 `main`，实例化时也不会自动执行。

| lang-go | Wasm | JavaScript |
|---|---|---|
| `int` | `i64` | `BigInt`，整数按 64 位补码回绕 |
| `float` | `f64` | `Number` |
| `bool` | `i32` | 输入零为假，输出 0 或 1 |
| 无返回值 | 无结果 | `undefined` |

## 编译器检查什么

Go 参考实现的实验性目标支持局部绑定、赋值、算术、比较、短路、分支、`while`、`for i in lo..hi`、循环跳转和顶层函数间的直接调用。移位量限 0 到 63 的整数字面量。另外支持整数记录、只读记录数组、错误字符串常量和 `Result[int, error]`，见[复合值接口](../../../../specs/wasm.md)与[五套编译器的购物车实测](../../../../benchmarks/cart/wasm/README.md)。全局绑定、通用字符串、映射、方法、闭包、泛型、外部调用、打印和并发仍超出本阶段范围。

整数和浮点除法、整数取模、`/=` 都要求编译器能证明除数非零。比如 `gcd` 的 `while y != 0` 让循环体里的 `x % y` 成立。也可以用提前返回处理零值。

```lang-go
fn divide(x: int, d: int): int {
    if d == 0 { return 0 }
    return x / d
}
```

删除第一行判断后，`build wasm` 会拒绝编译。建议只在构建成功后加载产物，编译失败会保留旧文件。检查器依据分支、短路、赋值和循环分析单个变量，可能拒绝需要更复杂推理的安全代码。它不证明程序会终止，也不保证递归栈不会耗尽。常规 `check` 与四路 `verify` 保持原有范围。

## 复测递推优化

在本目录继续执行。两份模块使用相同源码和检查规则。

```powershell
./out/lang-go.exe build wasm --no-opt
Copy-Item -LiteralPath out/main.wasm -Destination out/plain.wasm
./out/lang-go.exe build wasm
node bench.mjs
```

编译器对整数区间循环的一轮赋值做符号计算。若所有更新都能写成 `x' = A x + b`，就可以用矩阵快速幂把 n 轮合成为 O(log n) 步。64 位整数的回绕满足这些代数等式。最多处理三个输入变量，包含使用到的下标。少于 64 轮、浮点递推、变量相乘、函数调用或带分支的循环保留逐轮执行。动态区间会多一个选择分支，短任务可能变慢，示例模块也会变大。

## 与两份上游 Wasm 样例对照

- 用 [Grace 0.2.12](https://github.com/egoist/grace/releases/tag/v0.2.12) 编译同版本的 [wasm_math.grace](https://github.com/egoist/grace/blob/v0.2.12/examples/wasm_math.grace)，命令为 `grace build wasm_math.grace --target wasm32 -o grace.wasm`。
- 取 [Ichor 0.1.0 发布页](https://github.com/yetone/ichor/releases/tag/v0.1.0) 的 `island.wasm`，对应 [wasm_island.ichor](https://github.com/yetone/ichor/blob/v0.1.0/examples/wasm_island.ichor)。
- 运行 `node bench.mjs <grace.wasm 路径> <island.wasm 路径>`。脚本只读取本地文件。

[bench.mjs](bench.mjs) 在同一个 Node 进程内轮换调用顺序。每组八个输入，先逐项比对结果，再预热到每批至少 12 毫秒，取 11 轮每次调用耗时的中位数。每批复核校验和。计时含 JS 调用与累加，排除编译、实例化和预热。斐波那契只比较低 64 位，期望值由 JS BigInt 逐项计算。

### 一次同机实测

2026-12-29，Windows x64，Intel Core i7-7700，Node v26.12.1。单位为纳秒/次，越小越好。横线表示上游样例未导出对应函数。

| 输入（两端都包含） | lang-go | lang-go 关闭优化 | Grace 0.2.12 | Ichor 0.1.0 |
|---|---:|---:|---:|---:|
| fib(10…17) | 31.9 | 28.6 | 31.2 | 27.5 |
| fib(1,000…1,007) | 78.6 | 458.6 | 662.9 | 402.2 |
| fib(1,000,000…1,000,007) | 89.3 | 322,753.1 | 523,850.0 | 319,618.8 |
| gcd(48…55, 18) | 83.2 | 78.0 | 80.9 | — |
| collatz_steps(27…34) | 72.4 | 102.3 | — | 90.5 |

百万项这组，lang-go 相对 Grace 和 Ichor 的样例分别快约 5,864 倍和 3,578 倍。三份源码都写逐项递推，只有本次生成的优化版把循环换成了矩阵快速幂。关闭优化后，lang-go 与 Ichor 在这组上的耗时接近。短循环和 gcd 没有同样的提升。这个结果只适用于上述输入、版本和 Wasm 产物，不能推断语言整体性能。示例模块开启优化为 428 字节，关闭后为 270 字节。

从仓库根目录复跑相关测试可执行以下命令。

```powershell
Set-Location -LiteralPath impls/go
go test -tags=integration -count=1 ./internal/genwasm ./internal/contract -run 'TestCompile|TestShortRange|TestCLIWebAssembly'
```
