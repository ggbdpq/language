package genwasm

import (
	"lang-go/internal/ir"
	"lang-go/internal/types"
	"slices"
)

// 把一次迭代的顺序赋值符号执行为 x' = A*x + b。int 的回绕运算在
// 模 2^64 的环上满足结合律与分配律，因此可以对整步变换做二进制幂。
// ponytail: 最多三个输入槽加常数列，限制生成代码体积。更大的循环原样发射。
const maxVars = 3

type form [maxVars + 1]int64

type recurrence struct {
	vars []*ir.Local
	env  map[*ir.Local]form
}

func (r *recurrence) read(v *ir.Local) (form, bool) {
	if row, ok := r.env[v]; ok {
		return row, true
	}

	if len(r.vars) == maxVars || v.Typ.Kind != types.KInt {
		return form{}, false
	}

	var row form

	row[len(r.vars)] = 1
	r.vars = append(r.vars, v)
	r.env[v] = row

	return row, true
}

// 每个临时绑定都保存当时的系数副本，后续写入不会改变它。
func (r *recurrence) eval(e ir.Expr) (form, bool) {
	switch v := e.(type) {
	case *ir.Const:
		return form{maxVars: v.I64}, v.Kind == ir.KInt
	case *ir.LocalGet:
		return r.read(v.Local)
	case *ir.Unary:
		x, ok := r.eval(v.X)
		for i := range x {
			x[i] = -x[i]
		}

		return x, ok && v.Op == ir.OpNeg
	case *ir.Binary:
		x, ok := r.eval(v.L)
		if !ok {
			return form{}, false
		}

		y, ok := r.eval(v.R)
		if !ok {
			return form{}, false
		}

		return combine(x, v.Op, y)
	}

	return form{}, false
}

func combine(x form, op ir.Op, y form) (form, bool) {
	switch op { //nolint:exhaustive // 只识别仿射运算，其他运算保留原循环。
	case ir.OpAssign:
		return y, true
	case ir.OpPlus, ir.OpPlusA:
		for i := range x {
			x[i] += y[i]
		}
	case ir.OpMinus, ir.OpMinusA:
		for i := range x {
			x[i] -= y[i]
		}
	case ir.OpStar, ir.OpStarA:
		if x == (form{maxVars: x[maxVars]}) {
			x, y = y, x
		}

		if y != (form{maxVars: y[maxVars]}) {
			return form{}, false
		}

		for i := range x {
			x[i] *= y[maxVars]
		}
	default:
		return form{}, false
	}

	return x, true
}

func (r *recurrence) analyze(st *ir.ForIn) bool {
	for _, s := range st.Body {
		switch v := s.(type) {
		case *ir.Let:
			x, ok := r.eval(v.Init)
			if !ok || v.Local.Typ.Kind != types.KInt {
				return false
			}

			r.env[v.Local] = x
		case *ir.Assign:
			target, ok := v.Target.(*ir.LocalGet)
			if !ok || !target.Local.Mutable {
				return false
			}

			x, ok := r.read(target.Local)
			if !ok {
				return false
			}

			y, ok := r.eval(v.Val)
			if !ok {
				return false
			}

			row, ok := combine(x, v.Op, y)
			if !ok {
				return false
			}

			r.env[target.Local] = row
		default:
			return false // 分支、跳转、调用等必须保留原始执行顺序。
		}
	}

	if index, ok := r.env[st.Var]; ok {
		index[maxVars]++
		r.env[st.Var] = index
	}

	return len(r.vars) > 0
}

// matrix 中保存 Wasm 局部槽编号。乘积先全部压栈，再按逆序写回，
// 兼顾 M*v 和 M*M 两种原地更新，不申请线性内存。
type matrix [][]int

func (f *function) multiply(a, b matrix) {
	for i := range a {
		for j := range b[0] {
			for k := range a[i] {
				f.get(a[i][k])
				f.get(b[k][j])
				f.emit(mul)

				if k > 0 {
					f.emit(add)
				}
			}
		}
	}

	for _, row := range slices.Backward(b) {
		for _, slot := range slices.Backward(row) {
			f.set(slot)
		}
	}
}

func (f *function) constant(n int64) int {
	slot := f.temp(i64)
	f.integer(n)
	f.set(slot)

	return slot
}

func (f *function) accelerate(r recurrence, lo, hi int) {
	f.get(hi)
	f.get(lo)
	f.emit(sub)
	f.set(hi)

	var (
		coeffs []form
		vector matrix
	)

	bias := false

	for _, v := range r.vars {
		row := r.env[v]
		bias = bias || row[maxVars] != 0
		coeffs = append(coeffs, row)
		vector = append(vector, []int{f.slot(v)})
	}

	if bias {
		coeffs = append(coeffs, form{maxVars: 1})
		vector = append(vector, []int{f.constant(1)})
	}

	power := make(matrix, len(coeffs))
	for i, row := range coeffs {
		for j := range r.vars {
			power[i] = append(power[i], f.constant(row[j]))
		}

		if bias {
			power[i] = append(power[i], f.constant(row[maxVars]))
		}
	}

	f.emit(block, void, loop, void)
	f.get(hi)
	f.emit(0xa7, 0x41, 1, 0x71, ifOp, void) // i32.wrap_i64 & 1
	f.multiply(power, vector)
	f.emit(end)
	f.get(hi)
	f.integer(1)
	f.emit(0x88) // i64.shr_u
	f.set(hi)
	f.get(hi)
	f.emit(eqz, brIf, 1)
	f.multiply(power, power)
	f.emit(br, 0, end, end)
}
