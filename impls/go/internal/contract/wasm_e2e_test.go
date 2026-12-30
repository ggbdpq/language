//go:build integration

package contract

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

const wasmCases = `

fn seq(lo: int, hi: int, seed: int): int {
    var x = seed
    var y = -7
    for i in lo..hi {
        let t = x * 5 + y - 3
        y -= (x)
        x = t
    }
    return x + y * 7
}

fn sum(lo: int, hi: int): int {
    var total = 0
    for i in lo..hi { total += i }
    return total
}

fn nonlinear(n: int): int {
    var x = 2
    for i in 0..n { x = x * x + i }
    return x
}

fn ratio(a: float, b: float): float {
    if b == 0.0 { return 0.0 }
    return -(a * 1.5) / b
}

fn skip(n: int): int {
    var s = 0
    for i in 0..n {
        if i == 2 { continue }
        if i > 5 { break }
        var j = 0
        while j < i {
            j += 1
            if j == 3 { break }
            s += j
        }
    }
    return s
}

fn divides(a: int, b: int): bool { return b != 0 && a % b == 0 }
fn div(a: int, b: int): int {
    if b == 0 { return 0 }
    return a / b
}
fn bools(a: bool, b: bool): bool { return a == b || (!a && b) }
fn choose(x: int, y: int): int => if x < y { x } else { y }
fn fee(n: int): int => if n >= 9900 { 0 } else { 600 }
fn guarded(a: int, b: int): int => if b == 0 { 0 } else { a / b }
fn reverse(a: bool): int => match a {
    false => 5
    _ => 7
}
fn call(n: int): int { return gcd(fib(n), fib(n + 1)) }
`

func TestCLIWebAssembly(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})

	example, err := os.ReadFile("../../examples/wasm/main.lang-go")
	if err != nil {
		t.Fatal(err)
	}

	if err := root.WriteFile("main.lang-go", append(example, wasmCases...), 0o600); err != nil {
		t.Fatal(err)
	}

	compile := func(args ...string) []byte {
		t.Helper()

		out, status := runCLI(t, dir, append([]string{"build", "wasm"}, args...)...)
		if status != 0 {
			t.Fatalf("build wasm 退出码 %d: %s", status, out)
		}

		data, err := root.ReadFile("out/main.wasm")
		if err != nil {
			t.Fatal(err)
		}

		return data
	}

	plain := compile("--no-opt")
	if err := root.WriteFile("plain.wasm", plain, 0o600); err != nil {
		t.Fatal(err)
	}

	fast := compile()
	if !bytes.Equal(fast, compile()) {
		t.Fatal("同一源码的 Wasm 产物不稳定")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "node", "-e", checkWasm)
	cmd.Dir = dir

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Node 执行 Wasm 失败: %v\n%s", err, out)
	}
}

const checkWasm = `
const assert = require('node:assert/strict')
function load(path) {
    const m = new WebAssembly.Module(require('node:fs').readFileSync(path))
    assert.deepEqual(WebAssembly.Module.imports(m), [])
    return new WebAssembly.Instance(m).exports
}
const plain = load('plain.wasm'), fast = load('out/main.wasm')
for (const f of [plain,fast]) {
    assert.equal(f.choose(4n, -1n), -1n)
    assert.equal(f.choose(-5n, 2n), -5n)
    assert.equal(f.fee(9899n), 600n)
    assert.equal(f.fee(9900n), 0n)
    assert.equal(f.guarded(8n, 0n), 0n)
    assert.equal(f.guarded(8n, 2n), 4n)
    assert.equal(f.reverse(0), 5n)
    assert.equal(f.reverse(1), 7n)
    assert.equal(f.bools(2,1),1)
    assert.equal(f.bools(0,1),1)
    assert.equal(f.bools(1,0),0)
    assert.equal(f.gcd(48n,18n),6n)
    assert.equal(f.skip(20n),10n)
    assert.equal(f.call(25n),1n)
    assert.equal(f.divides(9n,0n),0)
    assert.equal(f.divides(9n,3n),1)
    assert.equal(f.div(-7n,2n),-3n)
    assert.equal(f.div(-(1n<<63n),-1n),-(1n<<63n))
    assert.equal(f.div(1n,0n),0n)
    assert.equal(f.ratio(8,3),-4)
    assert.equal(f.ratio(7,-0),0)
    assert.equal(f.ratio(0,3),-0)
    assert.equal(f.nonlinear(3n),291n)
    assert.equal(f.collatz_steps(27n),111n)
    let a=0n,b=1n
    for(let n=0n;n<300n;n++){
        assert.equal(f.fib(n),BigInt.asIntN(64,a))
        const next = a + b
        a = BigInt.asIntN(64, b)
        b = next
    }
}
for(let i=-5n;i<1000n;i++){
    const lo = 3n-i%11n
    assert.equal(fast.seq(lo,i,17n-i),plain.seq(lo,i,17n-i))
    assert.equal(fast.sum(lo,i),plain.sum(lo,i))
}
// 2^64-1 次迭代。若只支持手写特例或退化为线性循环，进程将超时。
assert.equal(fast.sum(-(1n<<63n),(1n<<63n)-1n),1n)
assert.equal(fast.fib(1000000n),-4249520595888827205n)
`
