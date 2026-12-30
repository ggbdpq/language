# 同一笔订单，三种语言

业务代码分别见 [lang-go](main.lang-go)、[Grace](checkout.grace) 和 [Ichor](checkout.ichor)。另保留 [lang-go 原写法](baseline/main.lang-go) 作为对照。这是模拟订单，未使用客户数据。

## 哪一步决定运费

输入依次为商品金额 `goods`、优惠券面额 `coupon` 和会员标记 `tier`。金额用非负整数分表示，标记只取 0 和 1。三份代码的 Wasm 入口统一为三个 i64 输入、一个 i64 输出。输入校验由调用方完成。

1. 空订单收 0 分。会员减免商品金额的 10%，向下取整，最多减 3,000 分。
2. 会员折后商品金额 `net` 满 9,900 分免运费，否则运费 600 分。
3. 优惠券只抵商品，最多抵到 0 分，抵券不影响包邮资格。

例如会员有 1,000 分券，商品金额为 10,999 分。先减免 1,099 分，剩 9,900 分，刚好包邮，最终支付 8,900 分。如果商品金额少一分，折后只剩 9,899 分，要另付 600 分运费，最终支付 9,499 分。这个边界能检查是否错把抵券后的金额用于判断包邮。

## 简洁度与可读性

| 业务源码 | 非空行 | 非空白字符 | 可变绑定 |
|---|---:|---:|---:|
| lang-go 原写法 | 13 | 255 | 2 |
| lang-go 条件表达式 | 8 | 243 | 0 |
| Grace | 10 | 242 | 0 |
| Ichor | 10 | 242 | 0 |

统计所附源码，包含 `min`，不含测试循环。三个版本都将空订单的提前返回写在一行。行数受排版影响，例如 Go 版格式化器会展开这条提前返回。三种新写法的字符数几乎一样。

原来要先读 `var shipping = 600`，再检查后续哪些路径改写了它。现在一行就能核对门槛和两个金额。

```lang-go
let shipping = if net >= 9900 { 0 } else { 600 }
```

lang-go 用 `=>` 缩短单表达式函数，结算函数用显式 `return` 标明结果。Grace 和 Ichor 在本例中能直接共用同一份业务写法，函数末表达式就是结果。三者都保留了 `net` 这个中间值，便于核对包邮和抵券的先后顺序。可读性是代码审阅判断，未进行读者实验。

## 同机实测

Windows x64，Intel Core i7-7700，Node v26.12.1。每个进程轮换顺序测 25 轮，取中位数。下表给出三个独立进程中位数的中位数，方括号内为三个进程的最小值和最大值。单位为纳秒/单，越小越好。

| 实现 | JS 逐单调用 Wasm | Wasm 内批量结算 |
|---|---:|---:|
| lang-go 原写法 | 46.97 [40.30, 64.39] | 8.57 [8.54, 10.93] |
| lang-go 新写法 | 40.40 [36.31, 61.10] | 5.99 [5.80, 6.85] |
| lang-go 新写法关闭优化 | 45.42 [40.72, 61.27] | 8.62 [8.55, 9.87] |
| Grace | 44.88 [43.24, 62.75] | 11.44 [11.11, 13.19] |
| Ichor | 46.22 [39.38, 66.30] | 11.69 [10.88, 12.26] |

批量场景每单耗时比原写法少约 30%。Grace、Ichor 的批量耗时分别为新版 lang-go 的 1.91 倍、1.95 倍。逐单调用的范围重叠较多，无法据此认定有稳定的单笔优势。

关闭优化时，条件表达式的批量耗时接近原写法。启用优化后，编译器对 `min` 和运费这种只在局部变量或常量中二选一的表达式使用 Wasm `select`。折扣分支含调用和除法，仍然只执行选中的一支。详见[语义和边界](../../docs/adr/0008-conditional-expressions.md)。

### 测量范围

- [脚本](bench.mjs) 从源码编译五个模块并验证无宿主导入。每份先核对 168 组边界组合和 16,384 组固定种子生成的订单，再核对批量合计 457,221,841 分。独立 JS 参考使用减券后取非负值的算法。每批计时后还会复核合计。
- 逐单模式使用预先生成的输入，计时含 JS 遍历、跨 Wasm 调用和 BigInt 累加。批量模式一次传入种子与笔数，在各模块内部用同一循环生成输入、结算和累加。两列计时范围不同，不宜直接相减。
- 编译、实例化、预热和断言都在计时之外。测量不覆盖网络、数据库、支付通道或整站吞吐量。原写法的 Wasm 与本次改动前保存的编译器生成的产物逐字节一致。

## 复测

使用 Go 1.26、Node 22 或以上、[Grace 0.2.12](https://github.com/egoist/grace/releases/tag/v0.2.12) 和 [Ichor 0.1.0](https://github.com/yetone/ichor/releases/tag/v0.1.0)。本机使用 Grace 的 Windows 发行版。Ichor 使用该版本的 `ichor_stage0.ll.gz` 解压后经 `zig cc -O0 -g0 ichor.ll -o ichor.exe` 构建，Zig 版本为 0.15.2。该编译器编译[上游示例](https://github.com/yetone/ichor/blob/v0.1.0/examples/wasm_island.ichor)所得 Wasm 与发布的 `island.wasm` 一致。业务计时使用本目录三份源程序重新生成的 Wasm。

在仓库根目录运行以下 PowerShell。若 `grace`、`ichor` 不在 PATH，先把 `GRACE` 和 `ICHOR` 环境变量设为各自可执行文件的绝对路径。

```powershell
$out = New-Item -ItemType Directory -Path benchmarks/checkout/out -Force
$env:LANG_GO = Join-Path $out.FullName 'lang-go.exe'
Push-Location -LiteralPath impls/go
go build -o $env:LANG_GO ./cmd/lang-go
Pop-Location
if ($LASTEXITCODE) { throw 'lang-go 构建失败' }
node benchmarks/checkout/bench.mjs --check
if ($LASTEXITCODE) { throw '订单校验失败' }
foreach ($round in 1..3) { node benchmarks/checkout/bench.mjs }
```

脚本会在本目录的 `out/` 中生成加上批量循环的源码和 Wasm 产物。每次调用都重新构建，编译失败时立即停止。
