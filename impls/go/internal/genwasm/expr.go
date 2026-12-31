package genwasm

import (
	"encoding/binary"
	"lang-go/internal/ir"
	"lang-go/internal/types"
	"maps"
	"math"
)

func (f *function) expr(e ir.Expr) {
	switch v := e.(type) {
	case *ir.Const:
		f.literal(v)
	case *ir.LocalGet:
		f.get(f.slot(v.Local))
	case *ir.Unary:
		f.unary(v)
	case *ir.Binary:
		f.binary(v.Op, v.L, v.R)
	case *ir.Field:
		f.field(v)
	case *ir.Try:
		f.tryResult(v)
	case *ir.Ctor:
		f.result(v)
	case *ir.Match:
		f.choice(v)
	case *ir.Call:
		f.call(v)

		if v.Fn != nil && v.Fn.TypeEx == nil {
			f.fail("无返回值的 %s 不能用于表达式", v.Fn.Name)
		}
	default:
		f.fail("不支持表达式 %T", e)
	}
}

func (f *function) unary(v *ir.Unary) {
	switch {
	case v.Op == ir.OpNot:
		f.expr(v.X)
		f.emit(0x45)
	case v.Op == ir.OpNeg && v.X.Typ().Kind == types.KFloat:
		f.expr(v.X)
		f.emit(0x9a)
	case v.Op == ir.OpNeg:
		f.integer(0)
		f.expr(v.X)
		f.emit(sub)
	default:
		f.fail("不支持一元 %s", v.Op)
	}
}

// 条件表达式和等价的布尔 match 共用有结果的 Wasm 分支。
func (f *function) choice(v *ir.Match) {
	if v.Kind != ir.MatchLiteral || v.Scrut.Typ().Kind != types.KBool || len(v.Arms) != 2 {
		f.fail("仅支持布尔字面量和通配两臂的 match")
		return
	}

	first, ok := v.Arms[0].Pat.(*ir.LitPat)

	_, fallback := v.Arms[1].Pat.(*ir.WildPat)
	if !ok || !fallback {
		f.fail("布尔 match 需要字面量和通配两臂")
		return
	}

	flag, ok := first.Val.(*ir.Const)
	if !ok || flag.Kind != ir.KBool {
		f.fail("布尔 match 的首臂必须为布尔常量")
		return
	}

	yes, no := v.Arms[0].Body, v.Arms[1].Body
	if !flag.B {
		yes, no = no, yes
	}

	// select 会先读取两个候选值，只有无副作用且不会陷阱退出的读取才能提前。
	if f.optimize && simpleValue(yes) && simpleValue(no) {
		f.expr(yes)
		f.expr(no)
		f.expr(v.Scrut)
		f.emit(0x1b) // select

		return
	}

	f.expr(v.Scrut)
	f.emit(ifOp, f.valueType(v.Typ()))
	saved := f.known
	f.known = maps.Clone(saved)
	f.known.assume(v.Scrut, true)
	f.expr(yes)
	f.emit(elseOp)
	f.known = maps.Clone(saved)
	f.known.assume(v.Scrut, false)
	f.expr(no)
	f.known = saved
	f.emit(end)
}

func simpleValue(e ir.Expr) bool {
	switch e.(type) {
	case *ir.Const, *ir.LocalGet:
		return true
	default:
		return false
	}
}

func (f *function) literal(v *ir.Const) {
	switch v.Kind {
	case ir.KInt:
		f.integer(v.I64)
	case ir.KFloat:
		f.emit(0x44)
		f.code = binary.LittleEndian.AppendUint64(f.code, math.Float64bits(v.F64))
	case ir.KBool:
		if v.B {
			f.emit(0x41, 1)
		} else {
			f.emit(0x41, 0)
		}
	case ir.KStr:
		f.fail("不支持字符串常量")
	}
}

func (f *function) call(v *ir.Call) {
	if v.Builtin == "len" && len(v.Args) == 1 && v.Args[0].Typ().Kind == types.KSlice {
		f.expr(v.Args[0])
		f.emit(0x28, 2, 0, 0xad)

		return
	}

	id, ok := f.ids[v.Fn]
	if !ok {
		f.fail("仅允许直接调用模块内函数，不支持内建或间接调用 %s", v.Builtin)
		return
	}

	for _, arg := range v.Args {
		f.expr(arg)
	}

	f.emit(0x10)
	f.index(id)
}

var intOps = map[ir.Op]byte{
	ir.OpPlus: add, ir.OpMinus: sub, ir.OpStar: mul,
	ir.OpPlusA: add, ir.OpMinusA: sub, ir.OpStarA: mul,
	ir.OpSlash: 0x7f, ir.OpSlashA: 0x7f, ir.OpPercent: 0x81,
	ir.OpAnd: 0x83, ir.OpBitOr: 0x84, ir.OpXor: 0x85, ir.OpShl: 0x86, ir.OpShr: 0x87,
	ir.OpEq: 0x51, ir.OpNeq: 0x52, ir.OpLt: 0x53, ir.OpGt: 0x55, ir.OpLe: 0x57, ir.OpGe: 0x59,
}

var floatOps = map[ir.Op]byte{
	ir.OpPlus: 0xa0, ir.OpMinus: 0xa1, ir.OpStar: 0xa2, ir.OpSlash: 0xa3,
	ir.OpPlusA: 0xa0, ir.OpMinusA: 0xa1, ir.OpStarA: 0xa2, ir.OpSlashA: 0xa3,
	ir.OpEq: 0x61, ir.OpNeq: 0x62, ir.OpLt: 0x63, ir.OpGt: 0x64, ir.OpLe: 0x65, ir.OpGe: 0x66,
}

var ops = map[types.Kind]map[ir.Op]byte{
	types.KInt: intOps, types.KFloat: floatOps, types.KBool: {ir.OpEq: 0x46, ir.OpNeq: 0x47},
}

func (f *function) binary(op ir.Op, l, r ir.Expr) {
	if f.optimize && op == ir.OpOrOr && f.outside(l, r) {
		return
	}

	f.expr(l)

	if op == ir.OpAndAnd || op == ir.OpOrOr {
		f.shortCircuit(l, r, op == ir.OpAndAnd)
		return
	}

	f.checkOperand(op, r)
	f.expr(r)

	opcode, ok := ops[r.Typ().Kind][op]
	if !ok {
		f.fail("不支持 %s 运算符 %s", r.Typ(), op)
		return
	}

	if opcode == 0x7f {
		if c, constant := r.(*ir.Const); !constant || c.I64 == -1 {
			f.signedDivision()
			return
		}
	}

	f.emit(opcode)
}

func (f *function) checkOperand(op ir.Op, r ir.Expr) {
	switch op { //nolint:exhaustive // 只有除法、取模和移位需要额外检查。
	case ir.OpSlash, ir.OpSlashA, ir.OpPercent:
		if !f.known.proves(r) {
			name := "d"
			if v, ok := r.(*ir.LocalGet); ok {
				name = v.Local.Name
			}

			f.fail("%s 无法证明除数非零，请先判断 %s == 0 并返回", op, name)
		}
	case ir.OpShl, ir.OpShr:
		n, ok := r.(*ir.Const)
		if !ok || n.I64 < 0 || n.I64 > 63 {
			f.fail("移位量须为 0 到 63 的整数字面量")
		}
	}
}

// 右操作数只在一条路径求值，条件提供的事实不能泄漏到外侧。
func (f *function) shortCircuit(l, r ir.Expr, and bool) {
	f.emit(ifOp, i32)

	if !and {
		f.emit(0x41, 1, elseOp)
	}

	saved := f.known
	f.known = maps.Clone(saved)
	f.known.assume(l, and)
	f.expr(r)

	f.known = saved
	if and {
		f.emit(elseOp, 0x41, 0)
	}

	f.emit(end)
}

// Wasm 的 MinInt64 / -1 会陷阱退出，lang-go 则回绕。两侧只求值一次。
func (f *function) signedDivision() {
	rhs, lhs := f.temp(i64), f.temp(i64)
	f.set(rhs)
	f.set(lhs)
	f.get(rhs)
	f.integer(-1)
	f.emit(0x51, ifOp, i64)
	f.integer(0)
	f.get(lhs)
	f.emit(sub, elseOp)
	f.get(lhs)
	f.get(rhs)
	f.emit(0x7f, end)
}
