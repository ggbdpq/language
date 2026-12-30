# 历史缺陷与回归性质

按修复提交追溯到 `432febf`。表中列出可执行的性质和覆盖范围。固定样例仍由 `conformance/` 验证。历史提交可能同时包含多处修改，表中一行只覆盖所列行为。

| 历史提交 | 验证的性质 | 测试入口 |
|---|---|---|
| 购物车结算用例 | 对 −16 到 16 的每个整数，数组元素字段的 `=` 和 `+=` 都只计算一次索引。右值扩容且改写另一字段时，以求右值前复制的元素更新并回写，原结构体独立。六种整数比较在相等、负数及大于 2⁵³ 的相邻值上与解释器一致 | Go `TestValueProperties`、`TestIntComparisons`、[三语言逐单核对](../benchmarks/cart/README.md) |
| `87c0410` | 改变 Unicode 前缀长度与调用次数后，按符号筛选的引用数、行列与码点偏移仍准确 | Go `FuzzReferencePositions` |
| `23e5b28`、`4f6ca35`、`4dd235c` | 对 −16 到 16 的每个整数，数组索引先于右值且仅求值一次，映射别名共享，结构体副本隔离，四个执行后端的复合赋值、闭包、嵌套负号和 None 字段结果符合手算值 | Go `TestValueProperties` |
| `1c77e9c`、`7c8300c` | 改变工作目录深度后仍定位同一套语料，连续折返 1 到 16 次不改变模块顺序或相对路径 | Go `TestCorpusLocationIndependentOfCWD`、Rust `dotdot_root_path_does_not_escape` |
| `db382f0`、`0e98aef`、`5f62631` | 在 0 到 4 层遮蔽中，独立表达式和五种赋值的顶层 `?` 均要求外层函数返回 Result，离开块后外层类型不变 | Go `TestTryScopeProperties`、TypeScript `checker-contract.test.ts`、Python `test_checker_contract.py` |
| `af25aa7` | 从 64 位模式构造浮点数，整数转换与 `big.Float.Int64` 的截断和饱和结果一致，NaN 单独判零 | Go `FuzzFloatToInt` |
| `4408a7f`、`76bdfe2` | 错误包装保留可匹配的类型与诊断顺序，嵌套块向外传播输出错误和转译错误 | Go `FuzzJSONErrorChain`、`TestDiagnosticsPreservesWrappedErrors`、`TestRunPropagatesOutputError`、`TestTranspileJSPropagatesBlockError` |
| `432febf` | 改变区间端点、停止值和管道长度，内层 break 只结束内层，return 退出函数，格式化前后两个解释器都与独立计算的期望值一致 | Go `FuzzPipeline` |

在 `impls/go` 执行 `go test ./internal/...` 会运行所有种子。继续探索时一次指定一个目标，例如 `go test ./internal/irinterp -run '^$' -fuzz '^FuzzPipeline$' -fuzztime 30s`。

[管道按链长归纳](adr/0007-expression-bodies-and-pipes.md)和[有符号区间模型](../specs/control-flow.md)给出推导与假设。区间长度能溢出有符号 64 位整数，循环计数器在合法的下一步却不会溢出。其他行属于有限输入或随机采样。并发调度、外部调用、任意程序终止性及历史中未标注的缺陷没有全称证明。
