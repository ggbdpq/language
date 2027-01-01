# 并发规范（TASK / CHAN）

语言层定义宿主无关的 **Task/Channel 抽象模型**；`go` 语句与 `chan[T]` 语法保留。各后端保持协作式 FIFO 的可观察顺序。原生后端可在线程上提前计算无副作用的整数任务，但不能提前发送、打印或传播错误。

## TASK-MODEL-001 Task

`go f(args)` 启动一个 Task：执行 `f(args)` 直至返回，返回值丢弃（fire-and-forget）。Task 不可 join、不可取消、无 Task 标识（v0.9 冻结面）。main 返回即程序退出，不等待未完成 Task 的副作用。

## TASK-SPAWN-002 spawn 语义

- 实参在 go 语句处立即求值（EVAL-GO-007）
- spawn 后当前 Task 继续；后续语句不被阻塞
- 实参按值语义快照，任务追加到当前程序的 FIFO 队列。仅当接收空通道时才执行队首任务；任务可嵌套接收，执行错误向上传播。
- go 的目标须为**顶层函数**（静态拒绝闭包/方法/内建 → E2002）

## TASK-DETERMINISM-003 确定性边界

同一程序内先读通道缓冲，再按任务入队顺序推进。任务运行至返回或嵌套接收；不抢占，不在 main 返回时排空任务。不保证任意依赖环都能成功收发。

## CHAN-CREATE-001 channel

`makeChan()` 创建缓冲 1024 的 `chan[T]`；T 仅静态文档（运行时装箱 any）。容量为语言常量（v0.9 冻结）。

## CHAN-SEND-002 send

`send(ch, v)` 不阻塞；缓冲满为运行时错误（RUNTIME-CHAN-001）。send 恒返回 `()`。

## CHAN-RECV-003 recv

recv(ch) 先取队首并返回 Ok(v)。空通道每次运行一个待执行任务并重试，有值即停止；没有待执行任务时返回 Err(error{msg: "channel 空"})。

## CHAN-CLOSE-004 无 close（冻结）

v0.9 无 channel close/选择/超时。channel 生命周期 = 程序生命周期。

## CHAN-MAP-005 后端映射

解释器、IR、Go、JS、LLVM 和 Wasm 遵循同一调度规则。Go 用带缓冲的原生通道保存消息，不以 goroutine 的调度决定接收结果。容量耗尽统一报告“channel 缓冲已满（1024）”，宿主错误前缀可不同。

原生并行候选允许唯一的整数通道位于任意参数位置。任务按值持有静态结构体，对只读整数数组在入队时复制并持有独立缓冲，代价与数组长度成正比。若无法排除入队后写入（含别名写入），使用原有串行路径，不能靠提前复制改变可观察结果。并行计算不改变 FIFO 提交顺序。
