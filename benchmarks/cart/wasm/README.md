# 多商品结算的 Wasm 验收

五套编译器各自把同一份 [main.lang-go](../main.lang-go) 编译为零导入的核心模块。源文件无改动，金额单位为分。三类宿主执行每套产物，每个组合核对 78,255 项，共 1,173,825 项，实测全部相符。交换两张券的顺序，结果分别为 9,350 分和 8,650 分。缺货优先于坏券报错。

## 复现

只生成一个核心模块时，用任意一套已构建的 CLI 在 `benchmarks/cart` 目录执行 `build wasm`，产物为 `out/main.wasm`。[接口说明](../../../specs/wasm.md)包含 Node.js 调用示例。下面的额外工具用于完整验收。

在仓库根目录运行，需 Go、Node.js 24、pnpm 10.30.3、Python 3.14、Rust stable、.NET 10 和 Chromium Headless Shell。以下为 bash 示例，CI 配置见 [wasm-cart](../../../.github/workflows/ci.yml)。

```bash
export LANG_GO="$PWD/benchmarks/cart/out/lang-go"
mkdir -p benchmarks/cart/out
go build -C impls/go -o "$LANG_GO" ./cmd/lang-go
pnpm --dir impls/typescript install --frozen-lockfile
pnpm --dir impls/typescript build
cargo build --manifest-path impls/rust/Cargo.toml -p lang-cli --locked
export LANG_RS="$PWD/impls/rust/target/debug/lang-cli"
dotnet build impls/csharp/src/Lang.Cli -c Release
python -m venv benchmarks/cart/out/venv
source benchmarks/cart/out/venv/bin/activate
python -m pip install wasmtime==51.0.0
export PLAYWRIGHT_BROWSERS_PATH="$PWD/benchmarks/cart/out/browsers"
npx --yes playwright@1.60.0 install --only-shell chromium
export CHROMIUM="$(find "$PLAYWRIGHT_BROWSERS_PATH" -type f -name chrome-headless-shell -print -quit)"
python benchmarks/cart/wasm/verify.py
```

Windows 下各工具也可以使用现有安装。在五套 CLI 已构建、当前 Python 环境已安装上述版本的 wasmtime 后，在仓库根目录设置路径。可通过 `NODE`、`DOTNET` 覆盖 PATH 中的工具。

```powershell
$env:LANG_GO = (Resolve-Path -LiteralPath 'benchmarks/cart/out/lang-go.exe').Path
$env:LANG_RS = (Resolve-Path -LiteralPath 'impls/rust/target/debug/lang-cli.exe').Path
$env:CHROMIUM = (Get-ChildItem -LiteralPath "$env:LOCALAPPDATA/ms-playwright" -Filter chrome-headless-shell.exe -Recurse | Select-Object -First 1).FullName
python -X utf8 benchmarks/cart/wasm/verify.py
```

[verify.py](verify.py) 在独立临时目录编译，输出到 `benchmarks/cart/out/wasm/`。保留每套的核心模块、服务端组件、`fixtures.json`、`report.json` 和可单独运行的 `node.cjs`、`browser.html`。缺工具、编译失败、宿主异常、漏跑或结果不符均使脚本失败。只使用本次成功运行的报告。

## 如何核对

- 用[原有参考计算](../cases.mjs)按单行差额求预期值，与 Wasm 逐行求和相互独立。24 个固定用例覆盖优惠顺序、折扣取整与封顶、包邮、空车、1,000 与 1,001 行边界和五种错误。
- 4、32、128 行各遍历一个完整周期。每单修改第 `i % n` 行，数量为 `1 + i % 9`，每 53 单改为 13 触发缺货，调用后恢复。动态订单 78,228 笔，再核对 3 个分组总和。失败时用固定用例名或 `fixtures.json` 中的组长、单号、行号、数量和预期值重现。
- [Node.js 与 Chromium](host.js)逐单读多返回值。[Wasmtime](wasmtime_host.py)经组件接口逐笔检查固定用例，动态单每批最多 512 笔，返回逐单结果列表并核对每一项。错误按消息区分，成功返回负金额会失败。
- 同一实例连续成功、失败、再成功，检查宿主副本和临时内存复用。[独立探针](probe.lang-go)另在 Node.js 覆盖两字段记录、负数成功值、中文错误、布尔参数、数组返回副本、两种循环跳转和 64 位边界。另测 Go 关闭优化、保留名冲突报错及失败后旧产物不变。

## 2026-12-29 本机结果

Windows x64，Node.js 24.24.0，Chromium Headless Shell 148.0.7778.96，Wasmtime 51.0.0 原生引擎经 Python 3.14.7 绑定调用，启用 WASI Preview 2。每格依次为**实例化 µs / 单笔 µs / 批量 ms**。15 组线性内存均保持 2 页，共 128 KiB，不含宿主进程或 JIT 内存。

| 编译器 | 构建 ms | 核心字节 | Node.js | Chromium | Wasmtime |
|---|---:|---:|---:|---:|---:|
| Go | 283.0 | 631 | 49.4 / 0.512 / 24.51 | 20 / 0.540 / 19.00 | 503.3 / 201.55 / 32.82 |
| TypeScript | 202.2 | 630 | 129.4 / 0.543 / 24.45 | 20 / 0.525 / 19.70 | 511.1 / 177.59 / 29.23 |
| Python | 332.1 | 630 | 200.5 / 0.568 / 25.45 | 20 / 0.490 / 19.10 | 387.4 / 339.50 / 35.64 |
| Rust | 25.7 | 630 | 218.1 / 0.651 / 28.62 | 20 / 0.560 / 20.50 | 647.2 / 182.25 / 31.70 |
| C# | 201.6 | 630 | 535.0 / 0.741 / 30.90 | 20 / 0.595 / 20.40 | 401.4 / 244.87 / 33.71 |

构建是一次独立 CLI 进程的耗时，含启动与写盘，Rust 为 debug，C# 为 Release。实例化不含核心模块或组件编译，Wasmtime 包含 Store 和链接器设置。单笔以两行商品和两张券计，包含传参、复制、结果转换与校验。JS 每轮 20,000 次，Wasmtime 每轮 40 次，包含 Python 调用和组件转换开销。Chromium 的计时精度限制了极短操作的分辨率。

批量每轮分别对三种车长各做 512 × 128 单，总计 196,608 单。三类宿主均使用同一个 [Wasm 驱动](adapter.wat)，每个车长跨边界一次，由驱动修改输入并调用导出的结算函数，校验成功金额之和。逐单验证独立完成。实例化、单笔、批量预热 1 轮后取 7 轮中位数。四套非 Go 编译器的购物车模块逐字节相同，其计时差异不能作为编译器快慢的证据。

## 优化前后

基准为本阶段已通过全部订单的第一版。入口先处理空数组，再按剩余行数循环，减少每轮跳转。只调整循环会拖慢 Wasmtime。再合并同一整数记录字段相邻的上下界检查，保留短路和不同字段的独立判断。[等价条件与证明](../../../specs/wasm.md#本阶段边界)列出可合并的条件。核心模块均缩小 22 字节。

下表使用同一驱动和输入，两次预热后交替正序、逆序运行 30 轮，列出每 196,608 单的耗时中位数，单位 ms。与上表是分开的运行，降幅只在同组内计算。另四套优化前后分别逐字节相同，使用 TypeScript 产物作代表。

| 宿主 | Go 前 → 后 | 耗时降幅 | 另四套前 → 后 | 耗时降幅 |
|---|---:|---:|---:|---:|
| Node.js | 41.535 → 26.821 | 35.4% | 39.533 → 29.213 | 26.1% |
| Chromium | 27.850 → 21.200 | 23.9% | 26.400 → 21.100 | 20.1% |
| Wasmtime | 32.705 → 29.194 | 10.7% | 32.982 → 29.356 | 11.0% |

这组数字只适用于这台机器和这份购物车。常规验收重建当前产物。历史对照使用本地保留的早期模块，Go 的 `--no-opt` 只关闭可选优化，不能还原早期循环形态。线上需要吞吐时可以一次送入多笔数据，保留逐单列表。单笔响应时间要用实际应用的绑定和输入重新测量。
