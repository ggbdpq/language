# Lessons

规则长自真实失败：每条教训 = 规则 + 为什么 + 证据（文件/commit/复现方式）+ Seen N×。
同一条教训在 3 个不同日期重现，升格为 AGENTS.md 必查项。
从第一条真实教训开始记，不预写占位条目。

## 活跃教训

- 规则：→Go 产物里凡是 lang-go 允许不使用的绑定（局部 `let`、`for-in` 循环变量），都要紧跟一行 `_ = name`。为什么：Go 把未使用的局部当编译错误，解释器两路照常运行，四路验收只在编译这一路失败。证据：`internal/conformance/runner_test.go:TestForInUnusedLoopVariable`；旧代码 go build 报 `declared and not used: y`、`c`、`k`（数组、字符串、映射三种迭代各一）。修复放在所有循环体共用的 `emitBlockTyped`，字符串分支自声明变量另补一行。Seen 1×（2026-10-10）。

- 规则：循环只消费本层 `break`，向外传播 `return`；IR 输出必须参与期望值比较。为什么：泄漏 `break` 会提前退出外层循环，吞掉 `return` 会继续执行函数；只运行 IR 或检查稳定性会漏掉稳定的错误结果。证据：仅用 Go overlay 将 `internal/irinterp/irinterp.go` 还原到修复前，运行 `go test ./internal/conformance -run 'TestConformanceSuite|TestWhileBreak' -count=1 -v`：`TestWhileBreakKeepsOuterLoopRunning` 期望 `1\n2\nafter\n`，实际 `after\n`；`generics/generic-option-chain` 期望 `Some(2)\nNone\n`，实际 `None\nNone\n`。Seen 1×（2026-10-10）。

- 规则：输出设备错误必须从 `Run` 返回。为什么：忽略 `fmt.Fprint/Fprintln` 的错误会把输出失败报告成运行成功。证据：`internal/irinterp/irinterp_test.go:TestRunPropagatesOutputError`；旧代码 `print` / `println` 均报 `Run() error = <nil>, want output unavailable`。Seen 1×（2026-10-10）。
- 规则：控制流块的转译错误必须逐层返回。为什么：遗漏 `emitBlock` 的错误使非法嵌套语句产生残缺 JS，且顶层/嵌套语义不一致。证据：`internal/genjs/genjs_test.go:TestTranspileJSPropagatesBlockError`；旧代码 `if_then` / `if_else` / `while_body` 均返回 `<nil>`，顶层正确报错。Seen 1×（2026-10-10）。

- 规则：诊断提取与宿主错误包装必须保留 error 链。为什么：裸类型断言丢掉包装后的 `ErrorList`，`%v` 把 JSON 的宿主错误变成不可识别的文本。证据：`TestDiagnosticsPreservesWrappedErrors/wrapped` 旧代码 `count = 0, want 1`；`TestJSONParsePreservesSyntaxError` 与 `TestJSONStringifyPreservesValueError` 旧包装无法匹配对应 JSON 错误类型。Seen 1×（2026-10-10）。

- 规则：单类别自动修复后先编译，补齐新 API 必需的 import。为什么：为隔离格式器使用 `--no-config --enable-only errorlint --fix` 时，替换成 `errors.As` 不会自动添加 `errors`。证据：`internal/irinterp/irinterp.go` 编译报 `undefined: errors`，补充标准库 import 后恢复。Seen 1×（2026-10-10）。

## 格式修改也需检查新增问题门禁（2026-10-10，Seen 1×）

- 规则：格式类别交付后运行增量 lint；若触达行使既有告警成为新增，按相应类别单独处理。
- 为什么：增量门禁按修改行判断，注释句号和 type 分组布局也会把旧 exported 告警暴露为新增。
- 证据：`internal/graph/graph.go`、`internal/hir/hir.go`、`internal/interp/value.go` 等；`golangci-lint run --new-from-rev=630905f ./...` 曾报告本次修改行的 13 项 revive，独立补齐声明注释后归零。
