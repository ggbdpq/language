# Lessons

规则长自真实失败：每条教训 = 规则 + 为什么 + 证据（文件/commit/复现方式）+ Seen N×。
同一条教训在 3 个不同日期重现，升格为 AGENTS.md 必查项。
从第一条真实教训开始记，不预写占位条目。

## 活跃教训

- 不要按跨库调用次数给扫描热点排序。固定 20 万单，将每单 4 行增至 128 行，调用次数近似不变，耗时却从 29.65 ms 增至 109.81 ms。应把空调用对照与每行增量分开测。见 [TestRegisterFold](armfront/lower_test.go)。Seen 1×（2027-01-02）。

- 循环临时值回收要同时测单循环和嵌套循环。共享“下次回收”阈值让内层先触发时，外层订单的临时值会长期留在旧槽里。4,000 单的 Wasm 线性内存曾达到 24.63 MiB，允许外层提前检查后为 1.19 MiB。见 [P0 测量](../../benchmarks/p0/README.md)。Seen 1×（2026-12-31）。

- 编译 Wasm 时，块内 `let` 要创建新绑定，赋值要修改原有绑定。旧版本在内层 `let a = 9` 后把外层 `a = 7` 也打印成 9，重绑定结构体后 `&p` 又读到旧值。见 [五套 CLI 回归样例](../../runtime/wasm/test_cli.py) 中的作用域、引用和数组共享检查。Seen 1×（2026-12-30）。

- 引导成功还要验证输入变化。只比较多阶段 IR 不能排除回放旧产物。native/verify.py 在编译器自身源码后追加函数，再核对新定义、正反例和五套宿主产物。Seen 1×（2026-12-30）。

- 规则：→Go 产物里凡是 lang-go 允许不使用的绑定（局部 `let`、`for-in` 循环变量），都要紧跟一行 `_ = name`。为什么：Go 把未使用的局部当编译错误，解释器两路照常运行，四路验收只在编译这一路失败。证据：`internal/conformance/runner_test.go:TestForInUnusedLoopVariable`；旧代码 go build 报 `declared and not used: y`、`c`、`k`（数组、字符串、映射三种迭代各一）。在 `emitForIn` 的各迭代分支汇合后、生成循环体前，统一补一行 `_ = name`。Seen 1×（2026-10-10）。

- 新增 Wasm 复合类型要同时验证函数签名和宿主调用。旧生成器在 `[Line]` 参数处直接失败。只检查生成成功又会漏掉错误地址与负数成功值混淆。见 `TestCompile/结构体切片与结果`、`benchmarks/cart/wasm/probe.mjs`。Seen 1×（2026-12-29）。

- 数组元素的字段赋值要先保存容器、索引和元素副本，求右值后按原索引回写。旧 Go 产物重复调用索引函数，`items[i].qty += 1` 无法编译。右值追加元素或修改其他字段时，IR 和 JS 又会改变原副本。左右两侧都要保留字段类型，才能把 `None` 写入 `Option[int]`。见 `TestValueProperties`。Seen 1×（2026-12-29）。

- 条件表达式作为管道输入时也要保留括号。`(if true { 3 } else { 5 }) |> println` 去掉括号后会被读成 if 语句，在 `|>` 处解析失败。见 `FuzzPipeline`。Wasm 仅在两臂为常量或局部变量时使用 `select`，避免提前计算未选择分支的除法。见 `TestCLIWebAssembly`。Seen 1×（2026-12-29）。

- 管道的匿名函数输入必须保留括号。`(fn(x: int): int => x * 2) |> apply(9)` 去括号后会被解析成声明或把管道并入函数体。见 `FuzzPipeline` 的格式化往返检查。Seen 1×（2026-12-29）。
- 区间端点在进入循环前各求值一次。旧版 `for i in mark(1)..mark(3)` 的两个转译后端都调用了三次 `mark(3)`，两个解释器只调用一次。证据见 `conformance/syntax/expression-pipeline`。迭代器按需递增，避免提前退出前分配整个区间。Seen 1×（2026-12-29）。
- 数组和映射的索引复合赋值共用读写与算术路径。旧 JS 产物在 `m["k"] *= 2` 报“映射仅支持 +=”。证据见 `TestValueProperties`，覆盖 33 个正负整数和零。Seen 1×（2026-12-29）。

- 规则：循环只消费本层 `break`，向外传播 `return`；IR 输出必须参与期望值比较。为什么：泄漏 `break` 会提前退出外层循环，吞掉 `return` 会继续执行函数；只运行 IR 或检查稳定性会漏掉稳定的错误结果。证据：仅用 Go overlay 将 `internal/irinterp/irinterp.go` 还原到修复前，运行 `go test ./internal/conformance -run 'TestConformanceSuite|TestWhileBreak' -count=1 -v`：`TestWhileBreakKeepsOuterLoopRunning` 期望 `1\n2\nafter\n`，实际 `after\n`；`generics/generic-option-chain` 期望 `Some(2)\nNone\n`，实际 `None\nNone\n`。Seen 1×（2026-10-10）。

- 规则：输出设备错误必须从 `Run` 返回。为什么：忽略 `fmt.Fprint/Fprintln` 的错误会把输出失败报告成运行成功。证据：`internal/irinterp/irinterp_test.go:TestRunPropagatesOutputError`；旧代码 `print` / `println` 均报 `Run() error = <nil>, want output unavailable`。Seen 1×（2026-10-10）。
- 规则：控制流块的转译错误必须逐层返回。为什么：遗漏 `emitBlock` 的错误使非法嵌套语句产生残缺 JS，且顶层/嵌套语义不一致。证据：`internal/genjs/genjs_test.go:TestTranspileJSPropagatesBlockError`；旧代码 `if_then` / `if_else` / `while_body` 均返回 `<nil>`，顶层正确报错。Seen 1×（2026-10-10）。

- 规则：诊断提取与宿主错误包装必须保留 error 链。为什么：裸类型断言丢掉包装后的 `ErrorList`，`%v` 把 JSON 的宿主错误变成不可识别的文本。证据：`TestDiagnosticsPreservesWrappedErrors/wrapped` 旧代码 `count = 0, want 1`；`TestJSONParsePreservesSyntaxError` 与 `TestJSONStringifyPreservesValueError` 旧包装无法匹配对应 JSON 错误类型。Seen 1×（2026-10-10）。

- 规则：单类别自动修复后先编译，补齐新 API 必需的 import。为什么：为隔离格式器使用 `--no-config --enable-only errorlint --fix` 时，替换成 `errors.As` 不会自动添加 `errors`。证据：`internal/irinterp/irinterp.go` 编译报 `undefined: errors`，补充标准库 import 后恢复。Seen 1×（2026-10-10）。

## 格式修改也需检查新增问题门禁（2026-10-10，Seen 1×）

- 规则：格式类别交付后运行增量 lint；若触达行使既有告警成为新增，按相应类别单独处理。
- 为什么：增量门禁按修改行判断，注释句号和 type 分组布局也会把旧 exported 告警暴露为新增。
- 证据：`internal/graph/graph.go`、`internal/hir/hir.go`、`internal/interp/value.go` 等；`golangci-lint run --new-from-rev=630905f ./...` 曾报告本次修改行的 13 项 revive，独立补齐声明注释后归零。

## 实参求值时固定结构体的值（2026-12-31，Seen 1×）

- 规则：先求值并复制接收者，再依次求值和复制实参。数组仍保持共享。
- 原因：等到函数体入口才复制时，后续实参可能已经修改原值。生成 Go 时普通变量读取也可能晚于函数调用。
- 证据：`benchmarks/p2/main.lang-go` 中 `pair(item, bump())` 的旧 IR 和 Go 路径返回 12，旧 AST 的 `item.amount(bump())` 同样返回 12，两处都应为 11。用 `python runtime/wasm/test_cli.py` 检查五路输出。
