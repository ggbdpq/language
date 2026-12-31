# lang-go Runner Contract

五套实现（Go / TypeScript / Python / Rust / C#，入口见各自 `impls/`）
各提供一个可执行文件，遵守本文的统一接口。**输入一律为程序目录**（目录即包，
入口 `main.lang-go`），不接收零散文件；路径面与安全边界同 v0.1 约定。

跨实现验收标准：`conformance/` 套件（本地清单为 16 类 152 case（121 run、31 check），数量以 `case.yaml` 清单为准）
全绿 + 本文五动词行为一致。

## 五动词

| 动词 | 接口 | 契约 |
|------|------|------|
| `compile <dir> --target go\|js` | 产物 + 退出码 | 产物可直接由宿主工具链执行；前端检查失败退出码 1 并输出诊断 |
| `check <dir> --json` | 契约 JSON | specs/agent-protocol.md 的 CheckJSON；诊断码/severity/primarySpan 不漂移 |
| `run <dir>` | stdout / stderr / exitCode | 与 conformance manifest 的 expect 逐字节可比；`fn main` 为入口 |
| `inspect <dir> --json` | 契约 JSON | symbols/refs/type/dependencies/effects/graph 查询面 |
| `verify [dir] [--json] [--wasm]` | 契约 JSON | parse → resolve → typecheck → hir → ir → effect → compile → execute → differential；失败输出失败阶段 + 已完成阶段 |

## LLVM 构建扩展

五套宿主的独立引导、原生构建、静态契约、全量 run/check 门禁与兼容边界见[原生核心](native.md)。不改变既有 verify 的四路判据。

## Wasm 构建扩展

五套 CLI 都可在程序目录中执行 `build wasm`，成功时写入 `out/main.wasm`。编译失败时应返回非零退出码并报告原因，调用方不得复用上次产物。支持范围和内存布局见 [Wasm 核心模块](wasm.md)。

默认 `verify` 仍比对 AST、IR、Go 和 JS。五套 CLI 均接受 `verify [目录] --wasm --json`，省略目录时使用当前目录。第五路复用本次检查得到的中间表示，在 Node.js 中执行实际 Wasm 产物。JSON 在启用时增加 `"wasm": true`，保留原有阶段、状态和错误字段。

| 阶段 | 第五路的通过条件 |
|---|---|
| `compile` | 程序有 `main`，能生成 Go、JS 和 Wasm 产物 |
| `execute` | 五路均执行成功，退出码为零且 stderr 为空。缺少工具或运行时返回失败 |
| `differential` | 五路 stdout 逐字节相同，包括尾部换行 |

显式启用第五路后，缺失任一路均不能判定成功。CI 另用[三宿主验证](../runtime/wasm/README.md)逐项核对清单，按[购物车验收](../benchmarks/cart/wasm/README.md)逐单核对函数导出。

## 通用约束

1. **JSON 信封**：所有 `--json` 输出带 `schemaVersion` / `toolVersion` / `kind`
   （specs/agent-protocol.md）；字段只加不改不删，破坏性变更升版本。
2. **诊断稳定性**：码空间 E1xxx（词法）/ E2xxx（resolver）/ E3xxx（类型）/
   E4xxx（模式）跨实现共享；message 允许语言化差异。
3. **差分一致性**：同一合法程序在 AST/IR 解释器与 Go/JS 产物中的 stdout 逐字节一致、exitCode 一致、
   stderr 为空。例外仅限 spec 文档化的平台差异（当前唯一族：`go`/chan 的同步
   子集 vs 真 goroutine，spec §6.4）。
4. **确定性**：映射字面量保插入序；`jsonStringify` 键按字母序；诊断按
   （行，列，码）排序。任何实现不得引入未指定顺序。
5. **工具链边界**：compile/execute 依赖宿主工具链（go/node/…）时，缺失必须以
   结构化方式显式呈现（skipped），**不得静默跳过或谎报通过**。

## 版本状态

- v0.8：本文初次成文；此条为历史版本说明。当前五版入口与验证范围见各实现 README，不以旧版本记录代替当前验收。
