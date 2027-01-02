package armfront

import (
	"os"
	"strings"
	"testing"
)

func TestFieldNameOutsideLoop(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `struct Row { price: int }
fn main() {
    let rows = [Row{price: 1}]
    for row in rows { println(row.price + row.price) }
}`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	code := string(emit())

	const price = `v_text("7072696365")`

	_, init, ok := strings.Cut(code, "fn main() {")
	if !ok || strings.Count(code, price) != 1 || !strings.Contains(init, price) {
		t.Fatalf("字段名未在入口唯一初始化：\n%s", code)
	}
}

func TestBorrowedRows(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `struct Row { price: int }
fn total(rows: [Row]): Result[int, error] {
    var sum = 0
    for row in rows { sum += row.price }
    return Ok(sum)
}
fn main() {
    var rows = [Row{price: 4}]
    for row in rows {
        rows[0].price = 9
        println(row.price)
    }
    println(total(rows))
}`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	loops := strings.Split(string(emit()), "while true {")
	if len(loops) != 3 || !strings.Contains(loops[0], "v_count(") ||
		strings.Contains(strings.Split(loops[1], "fn f1(")[0], "v_cell(") ||
		strings.Contains(loops[1], "v_accumulate(") || !strings.Contains(loops[1], "v_row_int(") || !strings.Contains(loops[1], "v_result(") ||
		!strings.Contains(loops[2], "v_cell(") {
		t.Fatalf("只读遍历应借用元素，别名写入必须保留快照：%s", loops)
	}
}

func TestPackedRows(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `struct Line { cost: int }
fn main() {
    var lines = [Line{cost: 1}]
    push(lines, Line{cost: 2})
    lines[0].cost = 3
    for line in lines { println(line.cost) }
}`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	code := string(emit())

	_, loop, ok := strings.Cut(code, "while true {")
	if !ok || strings.Count(code, "v_pack(") != 3 || !strings.Contains(code, "v_row_set(") ||
		!strings.Contains(loop, "v_row_field(") || strings.Contains(loop, "v_at(") {
		t.Fatalf("数组字面量、追加、读写应保持连续布局：%s", code)
	}
}

func TestScalarRowPrefix(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `struct Row { n: int }
fn sum(xs: [Row]): int {
    var s = 0
    for r in xs {
        if r.n < 0 || r.n > 100 { return s }
        s += r.n * r.n + 1
    }
    return s
}
fn main() { println(sum([Row{n: 2}])) }`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	code := string(emit())
	_, body, ok := strings.Cut(code, "while ")

	scan, _, end := strings.Cut(body, "while true {")
	if !ok || !end || strings.Count(scan, "v_scan_load(") != 1 ||
		!strings.Contains(scan, "v_scan_step(") || !strings.Contains(scan, "v_scan_done(") ||
		strings.Contains(code, "v_scan_int(") || strings.Contains(scan, "v_reclaim(") {
		t.Fatalf("只读前缀应每行只读一次 n，离开后写回：%s", code)
	}
}

func TestDirectBindings(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `fn size(xs: [int]): int {
    let n = len(xs)
    return n
}
fn main() { println(size([1, 2])) }`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	code := string(emit())
	if strings.Contains(code, "v_parameter(") || strings.Contains(code, "v_cell(") {
		t.Fatalf("未捕获、未取址的只读参数和整数绑定不应分配 cell：%s", code)
	}
}

func TestScalarLocals(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `struct Row { n: int }
fn score(xs: [Row]): int {
    var sum = 0
    for r in xs {
        let positive = r.n > 0
        if positive && r.n < 8 { sum += r.n }
        sum = sum | r.n
    }
    return sum
}
fn main() { println(score([Row{n: 3}])) }`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	code := string(emit())
	for _, call := range []string{"v_read(", "v_truth(", "v_cell(", "v_integer(0)", "v_row_field("} {
		if strings.Contains(code, call) {
			t.Fatalf("非逃逸整数仍调用 %s：%s", call, code)
		}
	}

	if strings.Count(code, "v_row_int(") != 2 {
		t.Fatalf("同一行 n 应共用一次读取（另含一次声明）：%s", code)
	}
}

func TestResultScalar(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `struct Coupon {
    minimum: int
    value: int
}
fn base(): Result[int, error] { return Ok(10) }
fn checkout(xs: [Coupon]): Result[int, error] {
    var net = base()?
    for c in xs {
        if c.minimum < 0 || c.value < 1 || c.value > 100 { return Err(err("bad")) }
        if net < c.minimum { continue }
        net -= c.value
    }
    return Ok(net)
}
fn main() { println(checkout([Coupon{minimum: 3, value: 2}])) }`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	code := string(emit())
	if strings.Contains(code, "v_cell(") || strings.Contains(code, "v_read(") || strings.Contains(code, "v_row_field(") || !strings.Contains(code, "v_snapshot(") || strings.Count(code, "v_pick(") != 3 || !strings.Contains(code, "v_tag(") {
		t.Fatalf("Result 整数应直接传播，保留错误分支，每列只读一次：%s", code)
	}
}

func TestResultTransit(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `fn source(n: int): Result[int, error] { return Ok(n) }
fn pass(n: int): Result[int, error] {
    var total = source(n)?
    total += 1
    return Ok(total)
}
fn main() {
    println(match pass(3) {
        Ok(n) => n
        Err(e) => 0
    })
    println(pass(4))
}`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	code := string(emit())
	if !strings.Contains(code, "f0(-1,") || !strings.Contains(code, "f1(-1,") || !strings.Contains(code, "f1(0,") || strings.Contains(code, "v_copy(") {
		t.Fatalf("直接消费与逃逸 Result 必须区分，整数无需复制：%s", code)
	}
}

func TestRangeScalar(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `struct Row { n: int }
fn work(xs: [Row]): int {
    if len(xs) == 0 || len(xs) > 100 { return 0 }
    var sum = 0
    for r in xs { sum += r.n }
    for i in 0..4 {
        let j = i % 2
        xs[j].n = if i % 3 == 0 { 1 } else { i % 5 }
    }
    return sum
}
fn main() { println(work([Row{n: 2}, Row{n: 4}])) }`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	code := string(emit())
	for _, op := range []string{"v_range(", "v_iter(", "v_next(", "v_rem(", "v_eq(", "v_row_index(", "v_length("} {
		if strings.Contains(code, op) {
			t.Fatalf("标量路径不应包含 %s：%s", op, code)
		}
	}

	if strings.Count(code, "v_count(") != 2 {
		t.Fatalf("长度检查和借用循环应共用一次读取：%s", code)
	}
}

func TestRegisterFold(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	t.Chdir(t.TempDir())

	const src = `struct Row {
    x: int
    y: int
}
fn sum(xs: [Row]): int {
    var n = 0
    for r in xs {
        if r.x < 1 || r.x > 40000 { break }
        if r.y > r.x { continue }
        n += r.x * r.y
    }
    return n
}
fn main() { println(sum([Row{x: 4, y: 3}])) }`
	if err := os.WriteFile("main.lang-go", []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	emit, err := Analyze()
	if err != nil {
		t.Fatal(err)
	}

	code := string(emit())
	_, rest, ok := strings.Cut(code, "if v_scan_begin(")

	loop, _, end := strings.Cut(rest, "v_scan_done(")
	if !ok || !end || strings.Count(loop, "v_fold_load(") != 2 || !strings.Contains(loop, "v_fold_madd(") || strings.Contains(loop, " || ") {
		t.Fatalf("只读乘加应驻留寄存器，守卫按序直接退出：%s", loop)
	}
}
