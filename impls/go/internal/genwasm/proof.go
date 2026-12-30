package genwasm

import (
	"lang-go/internal/ir"
	"maps"
)

// 只记录在所有可达路径上都不为零的槽。标量函数无别名与外部写入。
type nonzero map[*ir.Local]bool

func (nz nonzero) proves(x ir.Expr) bool {
	switch v := x.(type) {
	case *ir.Const:
		return (v.Kind == ir.KInt && v.I64 != 0) || (v.Kind == ir.KFloat && v.F64 != 0)
	case *ir.LocalGet:
		return nz[v.Local]
	case *ir.Unary:
		return v.Op == ir.OpNeg && nz.proves(v.X)
	}
	// 乘加可能回绕成零，不能从非零操作数推导结果。
	return false
}

func (nz nonzero) assume(cond ir.Expr, truth bool) {
	if u, ok := cond.(*ir.Unary); ok && u.Op == ir.OpNot {
		nz.assume(u.X, !truth)
		return
	}

	b, ok := cond.(*ir.Binary)
	if !ok {
		return
	}

	if (b.Op == ir.OpAndAnd && truth) || (b.Op == ir.OpOrOr && !truth) {
		nz.assume(b.L, truth)
		nz.assume(b.R, truth)

		return
	}

	if v, ok := excludesZero(b, truth); ok {
		nz[v] = true
	}
}

// 把待证变量代为零。若比较结果与所取分支矛盾，便可排除零。
// 仅与零比较，整数转换为 float64 不会改变与零的大小关系。
func excludesZero(b *ir.Binary, truth bool) (*ir.Local, bool) {
	v, left := b.L.(*ir.LocalGet)
	c, literal := b.R.(*ir.Const)

	reversed := !left || !literal
	if reversed {
		v, left = b.R.(*ir.LocalGet)

		c, literal = b.L.(*ir.Const)
		if !left || !literal {
			return nil, false
		}
	}

	x, y := 0.0, float64(c.I64)
	if c.Kind == ir.KFloat {
		y = c.F64
	}

	if reversed {
		x, y = y, x
	}

	return v.Local, comparison(b.Op, x, y, !truth)
}

func comparison(op ir.Op, x, y float64, want bool) bool {
	switch op { //nolint:exhaustive // 这里只查询比较运算，其余表达式不推断。
	case ir.OpEq:
		return (x == y) == want
	case ir.OpNeq:
		return (x != y) == want
	case ir.OpLt:
		return (x < y) == want
	case ir.OpLe:
		return (x <= y) == want
	case ir.OpGt:
		return (x > y) == want
	case ir.OpGe:
		return (x >= y) == want
	default:
		return false
	}
}

// 进入循环前忘掉可能被上一次迭代改写的事实，离开循环也不能依赖最后一次迭代。
func (nz nonzero) invariant() nonzero {
	keep := maps.Clone(nz)
	for v := range keep {
		if v.Mutable {
			delete(keep, v)
		}
	}

	return keep
}
