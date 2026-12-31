# 动态值性能与回归

五套编译器各自生成 Wasm 程序，链接同一份 [Rust 值运行时](../../runtime/wasm/src/lib.rs)。LLVM 原生编译器各自自举，共用[扩展值降级](../../native/lower.py)和 [C++ 值运行时](../../native/values.cpp)。已有的原生标量路径和零导入 Wasm 函数库不经过这两套动态值运行时。

- **整数和布尔值**。原生用负句柄存 63 位有符号整数，Wasm 用高位标记存 31 位有符号整数。超出范围仍按完整 i64 存储。布尔值共用两个槽。浮点值仍用独立槽。
- **映射**。有序数组保留插入顺序，覆盖已有键不移动位置。小表扫描，原生在已有 16 项后首次查找时建索引，Wasm 在插入第 17 个键时建索引。索引保存键内容和位置，回收移动值槽不会改变索引。
- **临时值**。生成器在创建迭代器后记下值区长度，在循环头检查回收条件，`continue` 也经过此处。循环前的槽位保持不动，从它们出发追踪新增对象，用转发表保留别名和环。增量达到 512 个槽位后按存活量调节回收间隔。外层循环可提前触发检查，避免内层反复重置阈值。循环外的对象、输出和仍可达的集合仍会占用内存，已申请的 Wasm 页供实例复用。

## 复测

按[原生构建说明](../../specs/native.md)完成五套自举，按 [Wasm 说明](../../runtime/wasm/README.md)准备五套 CLI 和宿主。更新编译器后配套更新 `lang_rt.wasm`。在仓库根目录运行以下命令。

```bash
python native/verify.py
python runtime/wasm/test_cli.py
python benchmarks/p0/check_cart.py
python benchmarks/cart/wasm/verify.py
```

前两个脚本用 [main.lang-go](main.lang-go) 和 [stdout.txt](stdout.txt) 覆盖插入顺序、别名、闭包、整数边界、浮点累加、嵌套循环、结构体引用和通道快照。后两个脚本分别校验带 `main` 的原生与 Node.js Wasm 程序、三宿主的零导入 Wasm 函数库。每组 78,255 项包括 24 个边界用例、78,228 笔周期订单和 3 个总计。期望值来自[独立增量算法](../cart/cases.mjs)，不交给编译器。

## 性能测量

Windows x64，Intel Core i7-7700，Clang 23.1.8，Node.js 24.24.0。以本轮开始前保存的本地工作树产物为基线，使用 Go 版 CLI 及对应运行时。每项先预热一轮，再按旧、新、新、旧顺序跑五轮，校验每次输出后取每版十次的中位数。

原生用 `QueryPerformanceCounter` 包围 `lg_main()`，通过 `GetProcessMemoryInfo` 取进程峰值工作集。Wasm 每次创建新实例，只计 `app.main()`，返回时读取 `lang.memory.buffer.byteLength`。两种内存口径只在各自后端内比较。耗时不含编译、启动或实例化。

| 负载 | 后端 | 优化前 → 后 (ms) | 加速 | 内存前 → 后 (MiB) |
|---|---|---:|---:|---:|
| 20 万次整数累加 | LLVM | 102.15 → 15.64 | 6.53× | 115.15 → 13.22 |
| 20 万次整数累加 | Wasm | 143.97 → 59.46 | 2.42× | 65.56 → 1.19 |
| 4,000 键写入和查找 | LLVM | 192.67 → 2.91 | 66.28× | 15.71 → 13.40 |
| 4,000 键写入和查找 | Wasm | 112.28 → 4.34 | 25.88× | 3.25 → 1.69 |
| 4,000 单双商品双券 | LLVM | 75.63 → 34.77 | 2.18× | 71.67 → 13.23 |
| 4,000 单双商品双券 | Wasm | 103.34 → 39.55 | 2.61× | 65.56 → 1.19 |

共享 Wasm 运行时从 150,092 增至 163,443 字节。上述时间衡量动态值程序。购物车函数库原本就使用两页线性内存，单独验收，不套用动态值程序的提速倍数。

### 测量输入

三个 `main` 分别编译。第三个追加到 [购物车源文件](../cart/main.lang-go) 后。期望输出依次为 `20000100000`、`4000 8002000`、`37400000`。

```text
fn main() {
 let xs = [1]
 var s = 0
 for i in 0..200000 { s += i + xs[0] }
 println(s)
}
```

```text
fn main() {
 let m = {0: 0}
 for i in 0..4000 { m[i] = i + 1 }
 var total = 0
 for i in 0..4000 { total += m[i] }
 println(len(m), total)
}
```

```text
fn main() {
 let items = [Item{price:4000,qty:2,stock:2}, Item{price:2000,qty:1,stock:5}]
 let coupons = [Coupon{kind:1,minimum:0,value:1250},Coupon{kind:2,minimum:9000,value:800}]
 var sum = 0
 for i in 0..4000 {
  let result = checkout(items,coupons)
  sum += match result { Ok(n) => n
 Err(e) => 0 }
 }
 println(sum)
}
```
