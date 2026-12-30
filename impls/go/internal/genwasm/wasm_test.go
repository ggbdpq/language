package genwasm_test

import (
	"bytes"
	"lang-go/internal/genwasm"
	"lang-go/internal/pipeline"
	"strings"
	"testing"
)

func TestShortRange(t *testing.T) {
	t.Parallel()

	p, err := pipeline.Compile("fn tiny(): int { var s = 0\n for i in 1..12 { s += i }\n return s }")
	if err != nil {
		t.Fatal(err)
	}

	plain, err := genwasm.Compile(p, false)
	if err != nil {
		t.Fatal(err)
	}

	fast, err := genwasm.Compile(p, true)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(plain, fast) {
		t.Fatalf("短循环产物膨胀: %d → %d", len(plain), len(fast))
	}
}

func TestCompile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, src, reject string }{
		{"结构体切片与结果", `struct Line { cents: int }
fn sum(rows: [Line]): Result[int, error] {
    var total = 0
    for row in rows {
        if row.cents < 0 { return Err(err("负数")) }
        total += row.cents
    }
    return Ok(total)
}
fn charge(rows: [Line]): Result[int, error] {
    let price = sum(rows)?
    return Ok(price + len(rows))
}`, ""},
		{"条件值", "fn f(a: int): int => if a != 0 { 9 / a } else { 0 }", ""},
		{"条件不外泄", "fn f(a: int): int { let n = if a != 0 { 9 / a } else { 0 }\n return n / a }", "非零"},
		{"反向空值", "fn f(a: int): int => if a == 0 { 9 / a } else { 0 }", "非零"},
		{"未保护的除法", "fn f(a: int): int { return 12 / a }", "非零"},
		{"短路右侧", "fn f(a: int): bool { return a == 0 || 12 / a > 0 }", ""},
		{"早返回", "fn f(a: int): int { if a <= 0 { return 0 }\n return 7 % a }", ""},
		{"赋值失效", "fn f(a: int): int { var d = 1\n d = a\n return 9 / d }", "非零"},
		{"复合赋值", "fn f(a: int): int { var d = 1\n d /= a\n return d }", "非零"},
		{"分支合流", "fn f(a: int): int { var d = 1\n if a > 0 { d = 0 }\n return 9 / d }", "非零"},
		{"循环回边", "fn f(a: int): int { var d = 1\n while a > 0 { let q = 7 / (d)\n d = 0 }\n return 0 }", "非零"},
		{"浮点除数", "fn f(a: float): float { return 1.0 / a }", "非零"},
		{"回绕", "fn f(a: int): int { if a == 0 { return 0 }\n return 9 / (a * 2) }", "非零"},
		{"反向比较", "fn f(a: int): int { if 1 <= a { return 9 / a }\n return 0 }", ""},
		{"非线性回退仍须检查", "fn f(a: int): int { var n = 1\n for i in 0..9 { n += n / a }\n return n }", "非零"},
		{"未覆盖的返回", "fn f(a: int): int { if a > 0 { return 1 } }", "返回"},
		{"间接输出", "fn report() { println(42) }\nfn main() { report() }", "println"},
		{"拒绝全局", "var x = 1\nfn f(): int { return x }", "全局"},
		{"拒绝堆", "fn f(): int { let a = [1, 2]\n return a[0] }", "支持"},
		{"拒绝动态移位", "fn f(a: int): int { return 2 << a }", "移位"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p, err := pipeline.Compile(tc.src)
			if err != nil {
				t.Fatal(err)
			}

			for _, opt := range []bool{false, true} {
				data, err := genwasm.Compile(p, opt)
				if tc.reject == "" {
					if err != nil || len(data) == 0 {
						t.Fatalf("生成失败: %v", err)
					}
				} else if err == nil || !strings.Contains(err.Error(), tc.reject) || len(data) != 0 {
					t.Fatalf("应拒绝 %q，得到 %d 字节, %v", tc.reject, len(data), err)
				}
			}
		})
	}
}
