# LLVM 原生核心与静态契约

这是一个可选目标。五套 CLI 各用自己的 JS 后端引导同一个 [lang-go 编译器核心](../native/compiler.lang-go)。五个种子独立引导，扩展语法共用仓库内 Python 前端，并非五套独立 LLVM 后端。解释器、Go/JS/Wasm、Agent 接口和原四路 verify 不改默认行为。

## 从源码构建

在可信仓库根目录运行。需要 64 位宿主、Node 24、Python 3.13+（默认 python3，可设置 LANG_GO_PYTHON）、C++17 标准库和支持不透明指针的 Clang/Clang++（本机为 Apple Clang 17）。不要把工具目录指向待编译的陌生项目。

```sh
export LANG_GO_NATIVE_HOME="$PWD/native"
mkdir -p native/out
export LANG_GO="$PWD/native/out/lang-go"
go build -C impls/go -o "$LANG_GO" ./cmd/lang-go
"$LANG_GO" bootstrap
cd native/example
"$LANG_GO" check --contracts
"$LANG_GO" build llvm
"$LANG_GO" build native
./out/main
```

最后一行输出 `42 1 0`。生成的 `out/main.ll` 是 LLVM IR，`out/main` 是本机可执行文件。另四套 CLI 使用相同动词。在程序目录执行，目录即包；按现有装载规则展开 import，排除 *_test.lang-go。标量与装箱路径由自举核心发射 LLVM，静态布局路径由 Clang 发射 LLVM，不通过 Go 或 JS 转译用户程序。完整路径由 Node 调度进程和发布产物。构建失败应看退出码，不能把旧文件当成本次结果。

## 如何确认能编译自己

1. 用当前宿主的 build js 编译核心和仅负责输入的 main。该 main 把编译器源码按字符传给 translate，产生 stage0.ll。
2. Clang 将 stage0.ll 与 [运行时](../native/runtime.c) 链接。新的原生编译器从 stdin 读同一源码，产生 stage1.ll。再链接 stage1.ll 并重复，产生 stage2.ll。
3. 三份 IR 必须非空、逐字节相同才发布到 native/out/宿主名。比较的是 IR，不是链接后的二进制。修改编译器、适配器、运行时或驱动后必须重做 bootstrap。每个种子同时预编译 runtime.o 和 values.o，避免每个用例重编运行时。
4. [验收脚本](../native/verify.py) 还把新函数追加到源码输入，检查产物随之变化。五套均需通过自己的自举、正例执行、反例拒绝、出错不覆盖旧文件、运行期除零测试，再逐套核对编译器和用户程序 IR。

C 运行时提供标量输入输出、边界检查、字符串、数组和按进程回收的内存区。不要用它做长驻服务的内存管理。自举范围不包括宿主 CLI、Python 前端和降级适配器、C/C++ 运行时、旧后端及 Agent 工具。

## 原生目标的语言范围

- 标量快路径：单文件 main.lang-go 先由自举核心直接分析。保留递归、管道、条件、短路、分支和循环，64 位 int、bool、ASCII 字符串及显式类型一维数组，链接 runtime.o。
- 扩展路径：多文件或标量前端给出语言诊断时，由仓库的 load_analyze 装载、解析、解析名字、检查类型并产生 Core IR。[静态布局](../native/typed.py)对支持的模块生成 C++17 中间表示，再由 clang++ 生成 LLVM。结构体与枚举采用具体字段，泛型函数通过模板单态化；局部数组用 RAII 管理，非逃逸参数借用，遍历时缓存长度。仅含局部数值数组的程序也能尝试[静态布局与向量化](../benchmarks/p1/README.md)。无法保证布局或生命周期时整模块走装箱路径：[适配器](../native/lower.py)将分支、循环、匹配、? 提前返回和提升后的闭包降为标量函数；同一个原生核心将其翻译为 LLVM。声明运行时原语的内部模式仅用于适配器输出，不支持用户 FFI。自举、进程或链接失败不会触发其他后端。最终二进制不需要 Python、Node 或语言解释器。
- [扩展运行时](../native/values.cpp)：浮点、Unicode 码点、数组、插入序 map、结构体及方法、枚举、Option/Result、擦除泛型、引用捕获、JSON、同步 Task 与 1024 槽 FIFO channel。区间 [−2⁶², 2⁶²) 内的整数直接编码，布尔值复用固定槽位。较大的映射用哈希表索引有序键值。循环头和函数返回时按分配量回收临时对象，保留逃逸对象。见[动态值回归与测量](../benchmarks/p0/README.md)。普通标量路径不链接该运行时。具备静态布局的结构体方法可以直接调用。动态调用按参数数量传值，闭包保留参数数量检查，详见[动态调用与验收](../benchmarks/p2/README.md)。仅用作调用目标的不可变顶层函数别名可直接解析到原函数。动态闭包仍遵循值运行时语义。见[静态专门化](../benchmarks/p3/README.md)。
- 整数通道参数可进入静态布局。实参入队前求值，空读推进 FIFO；main 返回不再提交未消费的任务。任意位置有唯一的 `chan[int]`、其余参数为整数、静态结构体或只读整数数组，且函数仅做无外部副作用的局部整数计算、区间或只读数组遍历，最后向该通道发送一个值时，原生后端可并行计算结果。最多使用硬件并发数与 16 的较小值，发送与错误在调度线程按队列顺序提交。一般任务、可能失败的除法和嵌套接收不提前执行。
- `build native` 的静态布局仍经 C++ → LLVM IR → 原生程序两阶段优化，`build llvm` 仍单独输出 IR。每套种子在自身工具目录只保留最后一次链接产物，按实际生成的 IR/C++、工具路径和版本元数据、编译参数、相关环境和运行时对象内容判断复用，读取时校验摘要。**不跳过前端、依赖装载或契约检查**。自举时预编译固定 C++ 标准库头；更换 SDK 应重新自举。仅需强制重新编译链接时设 `LANG_GO_NO_CACHE=1`。
- 五套 CLI 仍需配置绝对路径 `LANG_GO_NATIVE_HOME` 并执行各自的 `bootstrap`。标量契约支持同目录文件及独立行 `import "./math"` 对应的同级文件；支持独立行相对目录导入及其嵌套依赖，拒绝循环、符号链接和越根路径。证明副本按文件名排序，报错行号基于拼接后的源码。普通 check、run、verify、Go/JS/Wasm 在原生证明通过后才隐藏本文件的契约区间，保留换行。格式化、重构不处理契约。
- `python native/test_frontend.py` 检查 13 项通道与契约用例，`python native/test_parallel.py` 另测并发提交、错误和未消费任务、同级文件变更、算术溢出、数组边界和失败路径。

## 契约的证明边界

```lang-go
fn divide(x: int, d: int): int requires d > 0 {
    return x / d
}
fn positive(x: int): int requires x >= 1 ensures result > 0 {
    return x
}
```

完整例子见 [main.lang-go](../native/example/main.lang-go)。把 positive(2) 改成 positive(0) 时，三条命令都会拒绝；把 positive 的返回值改成 -5，后置条件也会被拒绝。

- 前置条件在每个直接调用点证明。被调用函数入口采用其前置条件。后置条件在每条返回路径证明，调用成功后才能作为已知关系使用。对外链接 IR 时，外部调用者须满足前置条件。
- 子句由整数形参、整数常量、后置条件的 result 与六种比较组成，逗号表示合取。比较图记录严格和非严格顺序、相等与直接不等。按值身份传播关系，而非按变量名；重新赋值、分支合流与循环对可变绑定保守处理。证明不出时拒绝契约。不把有溢出风险的算术当作单调运算。
- 普通整数除法、取余不能证明除数非零时保留运行时检查。证明非零时可去掉该检查。对正整数字面量加减，先证明不会发生 i64 溢出，才传播新旧值的严格顺序。数组前置条件可写作 `requires i >= 0, i < len(xs)`。长度快照在追加后仅作为下界，不能反向推导等式；只有可证明下标非负且严格小于当前长度时才省略读取检查，其他访问保留运行时检查。不是完整 Octagon DBM，不证明任意线性算术、不声称完整形式化健全性。

## 复测

沿用 [购物车构建工具](../benchmarks/cart/wasm/README.md) 中五套 CLI 的构建步骤。在仓库根目录设置 LANG_GO 和 LANG_RS 为构建好的可执行文件绝对路径，依次执行 `python3 native/verify.py` 和 `python3 native/conformance.py`。后者仅复制源码到独立临时目录，不把 manifest 带入编译器。按清单跑全套，每个宿主当前 152 项，工具缺失、跳过、不一致都不能算通过。

- 121 个 run：执行 build llvm、build native 和产物，核对退出码、stdout、stderr，逐输入比对五套 LLVM IR 的 SHA-256。
- 31 个 check：各宿主独立执行 check --json，以多重集核对 code、ruleId、severity、primarySpan.start.line。省略的期望 ruleId 从规则目录补齐；显式 null 表示无锚（行 0），缺字段不等价。另要求 build llvm、build native 均退出 1，完整报告诊断码和行号，不发布产物、不执行错误程序。诊断只计一次，不把负例算作成功运行。

在 152 项之外，执行 `python3 native/boundaries.py` 检查五套 CLI 的满通道、先取再写、JSON 非字符串键（含嵌套）、非法输入、HTML 转义与标量及数组负零。正例另跑五路差分；负例逐个执行解释器和 Go、JS、Wasm、原生产物，检查退出码、标准输出和错误类别，避免前一路报错遮蔽后一路。负例不计入 152 项，也不把提前终止的 verify 当作 IR 负例验收。

新测试不依赖 Wasmtime 或浏览器。独立性能对照用 [native.mjs](../benchmarks/checkout/native.mjs)，另需 ICHOR 和 ICHOR_SRC 分别指向 Ichor 编译器和对应源码目录。执行 `node benchmarks/checkout/native.mjs`，三者都使用同一生成循环，校验和不一致时立即退出。

## 多商品回归

五套 CLI 构建并自举后，在仓库根运行 `python3 native/stress.py` 比较 1000 和 100000 次闭包调用及 map 更新，峰值 RSS 增幅超过 8 MiB 时报错。需 macOS time 或 GNU time。
设置 ICHOR 为编译器绝对路径、ICHOR_SRC 为对应源码树后运行 `python3 native/cart.py`。如用 macOS 沙箱，可设置 LOCALSB 为双方共用的策略文件，TMPDIR 指向允许访问的临时目录。先独立校验边界和周期，再对每单 4、32、128 件各跑 20 万单。计时含进程启动，不含构建；另采集 5 次峰值 RSS。两种语言使用各自的购物车实现，不是同一数据布局的微基准。

## 标量核心与效果验证

- 在返回类型之后、requires 之前可写 `with pure`、`with IO`、`with STATE` 或 `with IO, STATE`。IO 对应打印，STATE 包括可变全局读写和数组写入。按调用图迭代推断实际效果，包括未经标注的中间调用和递归。这里的 pure 仅限制这两类效果，不保证终止、不抛错或隔离系统资源。支持通过相等关系传递不等约束，结合非严格顺序推导严格顺序。
- 已自举的五个核心均可直接从标准输入读取单文件标量源码、输出 LLVM IR。在 POSIX 系统执行 `sh native/rebuild.sh "$PWD/native/out/go/compiler" "$PWD/new-core"` 可从可信种子重建并逐字节比较三份 IR。输出目录须不存在，仍需 shell、Clang、链接器及系统库。首次从源码自举仍需宿主与 Node。
- POSIX Go CLI 对单文件标量程序的 `check --contracts`、`build llvm` 和强制重编译或无 Node 时的 `build native` 直接使用已校验版本的核心；扩展语法走原有完整路径。另四套 CLI 的调度依赖不变。自举五套后运行 `python3 native/test_next.py`。

## 直接对象、批量构建与有符号约束

- Darwin arm64 的 Node 驱动在链接缓存未命中时，先尝试用 [direct.c](../native/direct.c) 生成可重定位 Mach-O 对象。支持空初始化、无分支 main 中的整数常量、加减乘和按位与或异或、整数打印及字符分隔符。按 i64 回绕折叠，最多 4095 个按序编号的运算和 4096 次打印调用。仅专用退出码 2 回退到 LLVM，工具异常不回退。仍使用系统 SDK、ld、runtime.o。首次自举需要 Clang；Go CLI 强制重编译的独立标量路径仍用 Clang。不是通用的自研链接器。
- 对静态布局程序可从仓库根运行 `python3 -I -S native/batch.py go DIR1 DIR2`，第二个位置参数选择已自举的宿主（go、typescript、python、rust、csharp）。每批只启动一次 Python，逐目录重新检查并编译，不缓存用户语义。普通输入不启动 Node；含契约的模块保留原证明流程。每个目录单独原子发布，失败即停止，已完成目录不撤销。动态装箱和纯标量请用标准 CLI。该入口不使用链接缓存。
- `requires x - y <= 3, y + z <= 7` 可推出 `x + z <= 10`。有符号变量对支持加减、上界或下界与整数常量，采用带镜像边的稀疏差分约束，按需松弛，不把溢出的路径权重当作证据。约束表示数学整数上的关系，不改变表达式的机器整数语义。未实现完整八边形强闭包。
- STATE 细分为 READ（可变全局读取）、WRITE（全局赋值）、APPEND（追加）、UPDATE（数组元素写入），可组合，复合全局赋值需要 READ 和 WRITE。仍通过调用图检查传递效果。执行 `python3 native/test_p3.py` 覆盖证明边界、越权拒绝、线程多轮复用、批处理隔离和宿主相关对象测试。

## Darwin ARM64 独立构建与整数紧闭包

Apple Silicon 上先按原流程自举五套工具。自举还需要 Go（构建 [arm64.go](../native/arm64.go)）和 Clang（构建本机运行时目标文件）。在程序目录执行：

```sh
LANG_GO_ARM64=1 lang-go build native
LANG_GO_ARM64=1 LANG_GO_ARM64_STRICT=1 lang-go build native
```

- 五套入口均识别这两个变量。第一条优先直接生成，核心语法不支持或需要静态数据重定位时回到原后端。第二条禁止回退。证明失败、未解析符号、重定位、签名和链接错误都不能回退。失败不发布新文件，旧产物不能作为成功证据。其他平台和追求运行速度时用默认 LLVM 路径。
- 严格模式直接执行各自的自举核心，以规范化 IR 文本作为内部接口，不启动 Node、Python、Go 工具链、LLVM、Clang、as 或 ld。TypeScript 和 Python 的宿主 CLI 自身仍需对应解释器。可直接运行已安装的 `native/out/宿主/arm64`。程序仍使用 macOS 的 dyld 和 libSystem；独立链接器直接为新产物写入 ad hoc SHA-256 签名，系统 codesign 只用于测试验签。自举、签名、宿主和生成程序的依赖须分开统计。
- 自研链接器处理配套运行时对象、字符串常量与全局数据。除 BRANCH26、PAGE21、PAGEOFF12、GOT 和 ADDEND 外，使用 ADR 寻址静态数据。函数最多使用 8 个参数寄存器（装箱函数的环境占用一个）、4096 个栈槽，文本段小于 1 MiB。仅在基本块内复用 x0 的结果；不是通用目标文件链接器。
- 非契约程序用同一 Go 语义管线检查，扩展类型由 [armfront](../impls/go/armfront/lower.go) 把 Core IR 降到自举核心，非解释执行。闭包捕获 cell，Channel 使用现有装箱运行时的 FIFO 协作调度，不等于默认类型化后端的并行线程池。装箱程序额外依赖自举期用 Clang++ 编译、按指纹安装在 native/out 的 values 动态库（绝对路径，不能只搬走可执行文件）。严格构建不缓存链接结果。
- 自举核心处理非空同类型标量数组字面量和数组 for-in，循环进入时取一次长度，迭代时读取当前元素。证明按依赖顺序合并目录与文件，拒绝循环和符号链接。证明失败不会转入装箱路径。
- 双变量契约按需从当前有效事实建立带相反顶点的差分矩阵，执行最短路径松弛，并对查询项用向下取整的整数紧闭包加强。超过 64 个身份（含常量和零）、不可表示的权重或矛盾时保守拒绝。分支回滚只保留有效边，重绑定使用新值身份。可变内容的全局数组即使绑定为 let，访问也要求 READ；调用链和递归按效果不动点传播。
- 自举后，在仓库根目录执行以下门禁。conformance 单独在空 PATH 下先构建并验签原生程序；build llvm 是独立的 IR 一致性检查，不用于生成严格模式可执行文件。扩展测试仍要使用各目标自己的工具链。

```sh
export LANG_GO_ARM64=1 LANG_GO_ARM64_STRICT=1
for test in conformance test_frontend test_parallel test_next test_p3 test_p4; do
  python3 "native/$test.py" || exit 1
done
```

- 运行 `python3 native/test_p4.py`。在 macOS ARM64 另测清空 PATH 的严格路径、可执行文件签名、运行时失败和失败不覆盖；自动模式的通过数不能当作严格路径覆盖数。
