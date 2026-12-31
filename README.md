# lang-go v1.0

一门确定性、类型化、Agent 可操作的编程语言：源码可转译到 Go 与 JS 执行，
拥有规范化的静态与动态语义、五套独立实现和 152 个跨实现 Conformance Case。

```
Human 写起来自然 → Compiler 裁决严格 → Agent 精确操作 → 实现由 Conformance 裁决
```

## 安装

### 从源码构建

```bash
git clone https://github.com/ggbdpq/E-ggbdpq-gh-language.git
cd language/impls/go
go build -o lang-go ./cmd/lang-go
```

### 运行前置

| 后端 | 需要 |
|------|------|
| 解释器 / →Go | Go ≥ 1.21 |
| →JS | Node ≥ 18 |
| conformance | 两者都要 |

## 10 分钟快速上手

```bash
mkdir hello && cd hello
cat > main.lang-go <<'EOF'
fn main() {
    println("hello, lang-go")
}
EOF
lang-go run          # hello, lang-go
lang-go check        # 静态检查通过
lang-go build        # 生成 out/main.go（Go）
lang-go build js     # 生成 out/main.mjs（JS）
lang-go fmt          # 格式化
lang-go verify       # 全管线 + 四路差分验证
lang-go build wasm   # 生成 out/main.wasm
lang-go verify --wasm --json  # 将 Wasm 加入差分验证
```

## 表达式函数与管道

从当前工作树构建后，可以把下面的程序保存为 `main.lang-go`，执行 `lang-go run` 得到 `42`。

```lang-go
fn add(x: int, y: int): int => x + y
fn main() {
    let twice = fn(x: int): int => x * 2
    20 |> add(1) |> twice |> println
}
```

显式返回类型后的 `=>` 省去单个 `return` 的花括号。管道把左边的结果作为下一次调用的第一个参数，上例等价于 `println(twice(add(20, 1)))`。管道低于逻辑或，行尾的 `|>` 可续行。详见[语法规则](specs/grammar.md)和[带求值顺序检查的示例](conformance/syntax/expression-pipeline/main.lang-go)。

五套实现都能运行这段代码。Go 格式化器会保留管道与表达式函数体，其他实现可以输出等价的嵌套调用和返回语句。验证范围见[回归性质](docs/regression-properties.md)、[区间边界证明](specs/control-flow.md)和[性能基准](specs/performance.md)。

条件也可以直接产生值，例如 `let shipping = if net >= 9900 { 0 } else { 600 }`。五套实现都会保留这个写法。见[同一笔订单的 lang-go、Grace 和 Ichor 实现与实测](benchmarks/checkout/README.md)。

[多商品购物车结算](benchmarks/cart/README.md)展示三种语言如何遍历商品、按顺序叠加优惠券和处理缺货，附原生执行耗时与逐单复测方法。

## LLVM 原生核心（实验性）

五套 CLI 各自支持 `bootstrap`、`check --contracts`、`build llvm` 和 `build native`。先读[构建步骤、契约和支持范围](specs/native.md)。自举的是原生编译器核心，不是整个工具链。扩展语法复用 Python 前端的 Core IR，静态布局子集通过 Clang C++17 生成 LLVM，其余沿用装箱路径；[原生一致性门禁](native/conformance.py)逐套实测 121 个运行用例和 31 个诊断用例，同时比对 LLVM IR、结构化诊断和两条构建路径的拒绝行为。

## 仓库结构

| 目录 | 用途 |
|------|------|
| **语言实现** | 五个独立实现，收在 `impls/` 下 |
| `impls/go/` | Go 参考实现（resolver → checker → HIR → IR + interp/gen/genjs/irinterp + contract/refactor） |
| `impls/typescript/` | TypeScript 独立实现 |
| `impls/python/` | Python 独立实现 |
| `impls/rust/` | Rust 独立实现（L6 Full Independent Parity） |
| `impls/csharp/` | C# 独立实现（L6 Full Independent Parity，含 UTF-16 测试） |
| **语言契约** | 跨实现共同真值 |
| `specs/` | **唯一语义真值源**（11 主题规范 + Rule Catalog + versioning + performance） |
| `conformance/` | **跨实现契约**（121 个运行样例，31 个诊断样例） |
| `schemas/` | Agent Protocol JSON Schema |
| **资料与基建** | |
| `docs/` | 开发文档（计划 / ADR / 发布报告） |
| `dogfood/` | 真实项目验证（langalgo 算法库 1953 行） |
| `examples/` | 示例程序 |

## CLI 命令

| 命令 | 用途 |
|------|------|
| `lang-go run` | 运行当前目录 main.lang-go |
| `lang-go test` | 运行 test* 函数 |
| `lang-go check --json` | 静态检查（稳定码 + ruleId） |
| `lang-go fmt` | 格式化（幂等 + 注释 100% 保留） |
| `lang-go build [js]` | 转译到 Go / JS |
| `build wasm` | 五套编译器均生成 `out/main.wasm`。函数库可独立调用，带输出的程序使用[共享运行时](runtime/wasm/README.md)。另见 [购物车验证与性能](benchmarks/cart/wasm/README.md)、[调用接口](specs/wasm.md)和 [Go 标量示例](impls/go/examples/wasm/README.md) |
| `lang-go fix --safe` | 机械安全修复（事务闭环） |
| `lang-go verify [目录] [--json] [--wasm]` | 默认 AST、IR、Go、JS 四路。`--wasm` 加入第五路，见[运行器契约](specs/runner-contract.md) |
| `lang-go inspect ... --json` | 语义图查询（symbols/callers/impact/effects…） |
| `lang-go refactor ... --json` | 语义重构（rename / organize imports / safe remove） |
| `lang-go dump ... --json` | AST / HIR / IR 输出 |

## 版本

v1.0.0（稳定版）。兼容策略见 specs/versioning.md。
Rule ID 与诊断码为跨实现契约：一经发布不可改名、不可复用、不可改义。
