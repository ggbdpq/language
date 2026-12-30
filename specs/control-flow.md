# 控制流与模式匹配规范（CTRL / MATCH）

## CTRL-IF-001 条件

条件表达式必须为 bool（非 bool 条件 → E3011）；条件位置禁止裸 struct 字面量（PARSE-006）。else if 链按序求值条件，首个 true 分支执行。

需要返回一个值时，可使用[带 else 的条件表达式](grammar.md#parse-009-条件表达式)。条件为真时不求值 else 分支，反之亦然。例如 `if n == 0 { 0 } else { 100 / n }` 在 n 为零时不做除法。

## CTRL-WHILE-002 while

每次迭代前求值条件；条件 false 退出。体可 break/continue。

## CTRL-FORIN-003 for-in 迭代协议

`for x in iter`：迭代对象按类型归类——数组（元素，索引序）、映射（键，插入序）、字符串（单字符字符串，码点序）、区间 `lo..hi`（半开，int，lo≥hi 时空）。其余类型 → **E3010**。区间的两个端点在进入循环前从左到右各求值一次。循环变量每轮重新绑定；break 跳出、continue 进入下一轮。

### 区间边界的证明与反例

在整数模型中，第 k 次进入循环体时 `i = lo + k < hi`。初始 k 为 0。继续执行时 i 最多为 `MaxInt64 - 1`，加一不会回绕，剩余距离严格递减。由归纳可知，若每轮都结束且无提前退出，依次访问 `[lo, hi)` 中的每一项，恰好一次。空区间不进入循环。提前退出时仅产生已访问的前缀。

在仓库根目录运行 `z3 specs/range.smt2`。前三个 `unsat` 分别排除初值、递增和终止条件的反例。最后的 `sat` 反驳“区间长度总能装入有符号 int64”。例如 `lo = -1`、`hi = 9223372036854775807` 时，两端合法，差值却是 2⁶³。证明限于[位向量模型](range.smt2)，不覆盖任意循环体的终止性或编译器实现本身。

## CTRL-RETURN-004 返回

`return` 立即退出当前函数；无值返回 `()`。`return` 在函数外 → **E2008**。Result 函数的 return 须为 `Ok(...)`/`Err(...)` → **E3006**（见 option-result.md）。

## MATCH-KIND-001 match 分类

match 按被匹配值静态类型分四类：字面量 match（int/string/bool）、enum match、Result match、Option match。混用形态（enum 值配字面量臂 → **E4002**；Result/Option/不同 enum 模式混用 → **E4003**）静态拒绝。

## MATCH-EXHAUSTIVE-002 穷尽性

enum match 在**编译期**检查穷尽：存在未被任何臂覆盖的 case 且无通配/绑定臂兜底 → **E4001**（诊断列出缺失 case）。字面量 match 的穷尽性不做静态检查：无臂匹配时运行时错误（RUNTIME-MATCH-001）。

## MATCH-BIND-003 臂绑定与载荷

构造模式按位置解构载荷，子绑定名为新绑定（作用域限本臂）；单一子模式可写裸绑定名捕获载荷。绑定不可遮蔽同名已有绑定之外再声明（臂内新作用域）。

## MATCH-EXPR-004 match 是表达式

臂体表达式的类型须一致（或可统一到 match 的期望类型）；match 可出现在任何表达式位置（含实参、赋值右值、return）。
