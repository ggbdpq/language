package conformance

// 套件执行入口：遍历仓库顶层 conformance/（跨实现共同真值），全部 case 必须通过。
// 环境性跳过（缺 go/node 工具链）会以 Skipped 显式呈现，测试失败并列出——不静默吞掉。

import (
	"fmt"
	"lang-go/internal/pipeline"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 一个进程内覆盖多个输入，四路结果均与宿主计算的期望值核对。
func TestValueProperties(t *testing.T) {
	t.Parallel()

	src := `struct Box {
    value: Option[int]
    stock: int
}
fn trace(x: int): int {
    println(x)
    return x
}
fn grow(boxes: [Box], x: int): int {
    push(boxes, Box{value: None, stock: 2})
    boxes[0].value = None
    return trace(x)
}
fn main() {
    let show = fn(n: int) { println(-(-n)) }
    let b = Box{value: None, stock: 1}
    println(isNone(b.value))
    let r = -16..17
    for i in r {
        let boxes = [b]
        b.stock = 9
        let copy = boxes[0]
        copy.value = Some(i)
        println(isNone(boxes[0].value), isNone(copy.value))
        boxes[trace(0)].value = Some(trace(i))
        println(isNone(boxes[0].value), isNone(b.value))
        boxes[trace(0)].stock += grow(boxes, i)
        println(len(boxes), boxes[0].stock, isNone(boxes[0].value), b.stock)
        b.stock = 1
        let xs = [i, i + 1]
        let m = {"k": i}
        xs[1] = xs[0]
        xs[trace(1)] += trace(3)
        let alias = m
        alias["k"] += 5
        m["k"] *= 4
        m["k"] -= 20
        m["k"] /= 2
        show(xs[1] - m["k"])
    }
}
`

	var want strings.Builder
	want.WriteString("true\n")

	for i := -16; i <= 16; i++ {
		fmt.Fprintf(&want, "true false\n0\n%d\nfalse true\n0\n%d\n2 %d false 9\n1\n3\n", i, i, i+1)
		fmt.Fprintln(&want, 3-i)
	}

	prog, err := pipeline.Parse(src)
	if err != nil {
		t.Fatal(err)
	}

	c := &Case{Name: "value-properties"}

	c.Expect.Stdout = want.String()
	if r := runDifferential(c, prog, CaseResult{}); !r.OK {
		t.Fatal(r.Note)
	}
}

func TestCorpusLocationIndependentOfCWD(t *testing.T) { //nolint:paralleltest // t.Chdir 改变整个进程的工作目录。
	root := conformanceRoot(t)
	t.Chdir(t.TempDir())

	for range 5 {
		if err := os.Mkdir("nested", 0o700); err != nil {
			t.Fatal(err)
		}

		t.Chdir("nested")

		if got := conformanceRoot(t); got != root {
			t.Fatalf("语料路径随工作目录变化: %s != %s", got, root)
		}
	}
}

func TestConformanceSuite(t *testing.T) {
	t.Parallel()

	results, fails, err := RunSuite(conformanceRoot(t))
	if err != nil {
		t.Fatal(err)
	}

	if len(results) == 0 {
		t.Fatal("套件为空——case 未入库")
	}

	var bad []string

	for _, r := range results {
		if !r.OK {
			status := "FAIL"
			if r.Skipped {
				status = "SKIP"
			}

			bad = append(bad, "  "+status+" "+r.Category+"/"+r.Name+": "+r.Note)
		}
	}
	// skip 与 fail 都要暴露：工具链缺失是环境事实，必须在输出中明示
	if fails > 0 {
		t.Fatalf("套件 %d/%d 未通过:\n%s", fails, len(results), strings.Join(bad, "\n"))
	}

	for _, r := range results {
		if r.Skipped {
			t.Logf("SKIP %s/%s: %s", r.Category, r.Name, r.Note)
		}
	}

	t.Logf("conformance 套件 %d case 全部通过", len(results))
}

func TestParseManifest受限子集拒绝(t *testing.T) {
	for _, bad := range []string{
		"name: x\ncategory: y\nmode: wat\nexpect:\n  exitCode: 0\n  stdout: |\n    a\n  stderr: \"\"\n",
		"name: x\ncategory: y\nunknown: 1\n",
		"name: x\ncategory: y\nexpect:\n  nested:\n    deep: 1\n",
		"name: x\ncategory: y\nmode: run\nexpect:\n  exitCode: 1\n  stdout: |\n    a\n  stderr: \"\"\n",
		"name: x\ncategory: y\nmode: run\nexpect:\n  exitCode: 0\n  stderr: \"\"\n",
	} {
		if _, err := ParseManifest(bad); err == nil {
			t.Errorf("应拒绝: %q", bad)
		}
	}

	ok := "name: x\ncategory: y\nmode: run\nexpect:\n  exitCode: 0\n  stdout: |\n    hello\n  stderr: \"\"\n"
	if _, err := ParseManifest(ok); err != nil {
		t.Errorf("合法 manifest 应通过: %v", err)
	}
}

// lang-go 不要求循环变量被使用；→Go 产物也必须能编译（数组、字符串、映射三种迭代）。
func TestForInUnusedLoopVariable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	src := `fn main() {
    var n = 0
    for y in [1, 2] {
        n = n + 1
    }
    for c in "ab" {
        n = n + 1
    }
    let m = {"a": 1, "b": 2}
    for k in m {
        n = n + 1
    }
    println(n)
}
`

	manifest := `name: for-in-unused-loop-variable
category: statements
expect:
  exitCode: 0
  stdout: |
    6
  stderr: ""
`
	for name, text := range map[string]string{"main.lang-go": src, "case.yaml": manifest} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if r := RunCase(dir); !r.OK {
		t.Fatalf("未使用的循环变量不应让任何执行路径失败: %s", r.Note)
	}
}

// CTRL-WHILE-002：break 只退出最近的循环，后续语句与外层迭代仍须执行。
func TestWhileBreakKeepsOuterLoopRunning(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	src := `fn main() {
    for x in [1, 2] {
        while true {
            break
        }
        println(x)
    }
    println("after")
}
`

	manifest := `name: while-break-nearest-loop
category: expressions
ruleIds:
  - CTRL-WHILE-002
expect:
  exitCode: 0
  stdout: |
    1
    2
    after
  stderr: ""
`
	for name, text := range map[string]string{"main.lang-go": src, "case.yaml": manifest} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	r := RunCase(dir)
	if !r.OK {
		t.Fatalf("while break 应只退出内层循环: %s", r.Note)
	}
}
