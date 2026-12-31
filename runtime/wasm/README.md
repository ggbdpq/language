# 在三类宿主运行 lang-go 程序

在程序目录用五套 CLI 中的任一套执行 `build wasm`。下面以仓库根目录和已加入 PATH 的 Go 版 `lang-go` 为例。

```bash
lang-go verify conformance/syntax/hello-world --wasm --json
(cd conformance/syntax/hello-world && lang-go build wasm)
node runtime/wasm/run.cjs conformance/syntax/hello-world/out/main.wasm
```

默认 `verify` 保留原有四路。`--wasm` 需要 Go、Node.js 和本目录的宿主文件。把编译器移出源码树时，可设置 `LANG_WASM_RUNNER` 为受信任的 `run.cjs` 绝对路径，同目录保留 `host.cjs` 与 `lang_rt.wasm`。运行器可从文件或标准输入读取模块。纯计算函数库可直接实例化，调用示例见[核心接口](../../specs/wasm.md)。

## 程序怎样运行

- Go、TypeScript 和 Python 从各自的 Core IR 编码，Rust 与 C# 从各自的 HIR 编码。`build wasm` 不调用另一套编译器。动态调用通过 Wasm 函数表和 `call_indirect` 执行。至多两个参数直接传递，方法接收者占一个位置。闭包复用捕获的变量槽，详见[调用规则与实测](../../benchmarks/p2/README.md)。
- 静态整数表达式通过 `unbox_int` 和 `box_int` 与通用值互通。结构体由 `row` 和 `member` 构造，`slot` 读取值句柄，`int_slot` 直接读取 i64。新模块需与新版运行时配套使用，详见[专门化与回归](../../benchmarks/p3/README.md)。
- 只读结构体数组循环可用 `project` 紧排所需的整数字段。循环内直接读取 Wasm 局部变量，字段写入和可能修改别名的调用保留普通迭代。详见[布局、约束与实测](../../benchmarks/p4/README.md)。
- 每个程序配对一个独立的 [lang_rt.wasm](lang_rt.wasm)。用户模块导入 `lang.memory`、`lang.pool` 及值操作函数。常量区上限为 64 KiB，每条常量以小端 u32 字节数开头，随后为 UTF-8 字节。内部 i32 值句柄仅在本次执行有效。当前程序运行时要求 SIMD128，生成器会导入 `array` 和 `sum`，详见[数值循环验收](../../benchmarks/p1/README.md)。
- Node.js 与 Chromium 使用 [host.cjs](host.cjs) 组装实例。`main` 返回后复制 UTF-8 输出，出错时读取可用的错误信息并报告失败。每次运行使用新实例。循环头会回收不可达的临时值，已扩展的线性内存供该实例复用。详见[动态值回归与测量](../../benchmarks/p0/README.md)。
- Wasmtime 使用 [command.wat](command.wat) 将运行时、用户模块和适配器封装成组件，启用 WASI Preview 2 链接器。测试宿主调用组件导出的 `run: func() -> string`，复制输出后执行 `post_return`。该组件不授予文件和网络访问权。

## 宿主授权

重新构建程序并配对同版 `lang_rt.wasm`。未注册函数可以编译，只有实际调用才报告 `missing capability: 宿主.函数名`；默认运行器没有文件、网络或外部调用权限。纯函数库不受影响。

```lang-go
extern "go" {
    fn readFile(key: string): string
    fn writeFile(key: string, text: string)
    fn httpGet(url: string): string
    fn plus(n: int, d: int): int
}
fn main() { println(readFile("input"), plus(40, 2)) }
```

Node.js 和浏览器调用 `await execute(binary, runtime, grants)`，要求支持 WebAssembly JSPI。原有不传 grants 的调用仍同步。授权按实例生效，只对精确键生效，文件名是逻辑名，不解析为系统路径。

```js
const grants = {
    readFiles: new Map([["input", () => fs.readFile(fixedPath, "utf8")]]),
    writeFiles: new Map([["output", text => fs.writeFile(fixedOutput, text)]]),
    urls: new Set(["https://example.org/data"]),
    extern: new Map([["go.plus", (a, b) => a + b]])
}
```

示例中的 fs 为 Node 的 fs/promises，路径由应用固定。浏览器可改用应用选定的文件句柄。HTTP 仅允许列出的完整 URL，GET 不携带凭据、不跟随重定向，非 2xx 失败。这里是显式声明的 httpGet，不等同于解释器的 http.get。外部函数签名由应用核实，int 对应 JS BigInt，float 对应有限 Number，另支持字符串、布尔值和无返回值。

Wasmtime 组件使用 [grants.py](grants.py) 的 `execute(binary, reads=..., writes=..., urls=..., extern=...)`。四个字典分别是逻辑名到无参读函数、逻辑名到写函数、完整 URL 到无参请求函数、限定名到外部函数。只把参数副本交给应用；应用负责限定实际路径、请求及重定向。不开放 WASI 目录或套接字。

## 复现验收

按[购物车环境说明](../../benchmarks/cart/wasm/README.md)构建五套 CLI，并设置 `LANG_GO`、`LANG_RS`、`CHROMIUM`。Node.js 24 和 Go 应在 PATH 中。使用 Python 3.14 及 `wasmtime==51.0.0`。从仓库根目录执行以下命令。

```bash
python runtime/wasm/check.py
python runtime/wasm/test_p1.py
python runtime/wasm/test_cli.py --all
python benchmarks/cart/wasm/verify.py
```

| 命令 | 校验范围 |
|---|---|
| `check.py` | 只复制源码。每套 CLI 编译 121 个运行样例，在 Node.js、Chromium、Wasmtime 逐项核对 stdout、stderr 和退出码。另对 31 个错误样例运行 `check --json` 与 `build wasm`，核对诊断并检查未生成产物。可在命令后指定实现名，如 `go rust` |
| `test_cli.py --all` | 每套 CLI 对全部运行样例执行 `verify --wasm --json`。省略 `--all` 时选取 hello-world。两种模式都检查默认四路、输出差异、执行器缺失、变量遮蔽、数组共享、引用重绑定、提前退出大区间、空通道和整数除零 |
| `benchmarks/cart/wasm/verify.py` | 逐单检查零导入函数库、复合值传递和内存复用，采样性能 |

## 本机验证记录

2026-12-30 在 Windows x64、Node.js 24.24.0、Chromium Headless Shell 148.0.7778.96 和 Wasmtime 51.0.0 验证。五套编译器在每个宿主都通过 121 项，诊断每套 31 项。五路验证按编译器和样例去重后共 605 项。另复跑购物车的 15 组验收，每组 78,255 项。

作用域微基准使用 Go 版生成的同一程序。声明 16 个整数局部变量 `x0` 至 `x15`，值为各自下标。遍历 `0..20000`，偶数累加 `x1`，奇数累加 `x3`，最终打印 40000。用 Node.js 交替实例化新旧运行时，各 12 次，只计 `main` 执行时间，去掉前 3 次后取中位数。进入块时复制全部绑定需 96.8 ms，改用空作用域、只在构建闭包时收集绑定后需 37.3 ms。两者执行结束时线性内存均为 279 页。这项测试只衡量该循环的作用域开销。

## 更新共享运行时

常规构建使用随附的 Wasm 文件。只有修改 [Rust 运行时源码](src/lib.rs) 时需要安装 Rust 目标并重新生成。以下为 Bash 命令，路径映射避免把本机用户目录写入产物。

```bash
rustup target add wasm32-unknown-unknown
RUSTFLAGS="--remap-path-prefix=$HOME=/home/compiler --remap-path-prefix=$PWD=/src" cargo build --manifest-path runtime/wasm/Cargo.toml --target wasm32-unknown-unknown --release --locked
cp runtime/wasm/target/wasm32-unknown-unknown/release/lang_rt.wasm runtime/wasm/lang_rt.wasm
```

CI 用 `LANG_WASM_RUNTIME` 指定从源码重建的文件供 `check.py` 校验。五路验证使用随附文件，两者必须能链接相同的编译器产物。当前能力边界见[接口规范](../../specs/wasm.md)。
