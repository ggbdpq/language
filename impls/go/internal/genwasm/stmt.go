package genwasm

import (
	"lang-go/internal/ir"
	"lang-go/internal/types"
	"maps"
)

// depth 是到当前循环体出口（continue）的标签距离，-1 表示循环外。
// 返回值表示控制流一定离开当前语句序列。
func (f *function) stmts(list []ir.Stmt, depth int) bool {
	stops := false

	for _, s := range list {
		if f.err != nil {
			return false
		}

		if f.stmt(s, depth) {
			stops = true
		}
	}

	return stops
}

func (f *function) stmt(s ir.Stmt, depth int) bool {
	switch st := s.(type) {
	case *ir.Let:
		if st.Local.Name == "_" {
			f.discard(st.Init)
			return false
		}

		f.expr(st.Init)
		slot := f.temp(f.valueType(st.Local.Typ))
		f.slots[st.Local] = slot
		f.set(slot)
		f.known[st.Local] = f.known.proves(st.Init)
	case *ir.Assign:
		f.assign(st)
	case *ir.Eval:
		f.discard(st.X)
	case *ir.Return:
		f.ret(st.Val)
		return true
	case *ir.If:
		return f.branch(st, depth)
	case *ir.While:
		f.known = f.known.invariant()
		f.emit(block, void, loop, void)
		f.expr(st.Cond)
		f.emit(0x45, brIf, 1, block, void)
		f.known.assume(st.Cond, true)
		f.stmts(st.Body, 0)
		f.emit(end, br, 0, end, end)
		f.known = f.known.invariant()
	case *ir.ForIn:
		if st.Iter.Typ().Kind == types.KSlice {
			f.forRows(st)
		} else {
			f.forRange(st)
		}
	case *ir.Break, *ir.Continue:
		if depth < 0 {
			f.fail("循环外的跳转")
			return false
		}
		// continue 落到循环体末尾，break 还要跳出 loop 和外层 block。
		if _, ok := s.(*ir.Break); ok {
			depth += 2
		}

		f.emit(br)
		f.index(depth)

		return true
	default:
		f.fail("不支持语句 %T", s)
	}

	return false
}

func (f *function) assign(st *ir.Assign) {
	target, ok := st.Target.(*ir.LocalGet)
	if !ok || !target.Local.Mutable {
		f.fail("仅支持对可变局部变量赋值")
		return
	}

	if st.Op == ir.OpAssign {
		f.expr(st.Val)
	} else {
		f.binary(st.Op, target, st.Val)
	}

	f.set(f.slot(target.Local))
	f.known[target.Local] = st.Op == ir.OpAssign && f.known.proves(st.Val)
}

func (f *function) discard(x ir.Expr) {
	if call, ok := x.(*ir.Call); ok && call.Fn != nil && call.Fn.TypeEx == nil {
		f.call(call)
		return
	}

	f.expr(x)

	if isResult(x.Typ()) {
		f.emit(0x1a)
	}

	f.emit(0x1a)
}

func (f *function) ret(x ir.Expr) {
	if (x == nil) != (f.fn.Ret == nil) {
		f.fail("返回值与函数签名不一致")
		return
	}

	if x != nil {
		f.expr(x)
	}

	f.emit(0x0f)
}

func (f *function) branch(st *ir.If, depth int) bool {
	if depth >= 0 {
		depth++
	}

	f.expr(st.Cond)
	f.emit(ifOp, void)
	before := f.known
	f.known = maps.Clone(before)
	f.known.assume(st.Cond, true)
	thenStops := f.stmts(st.Then, depth)
	yes := f.known

	f.emit(elseOp)
	f.known = before
	f.known.assume(st.Cond, false)
	elseStops := f.stmts(st.Else, depth)
	f.emit(end)

	switch {
	case elseStops:
		f.known = yes
	case !thenStops:
		for v := range f.known {
			if !yes[v] {
				delete(f.known, v)
			}
		}
	}

	return thenStops && elseStops
}

func (f *function) forRange(st *ir.ForIn) {
	r, ok := st.Iter.(*ir.Range)
	if !ok {
		f.fail("仅支持 for i in lo..hi")
		return
	}

	i, limit := f.temp(i64), f.temp(i64)
	f.expr(r.Lo)
	f.set(i)
	f.expr(r.Hi)
	f.set(limit)
	f.slots[st.Var] = i

	f.known = f.known.invariant()

	// 短区间逐项计算开销更小。已知界限时只发射一种实现。
	const threshold = 64

	lo, fixedLo := r.Lo.(*ir.Const)
	hi, fixedHi := r.Hi.(*ir.Const)
	fixed := fixedLo && fixedHi
	rec := recurrence{env: map[*ir.Local]form{}}
	fast := f.optimize && (!fixed || hi.I64-lo.I64 >= threshold) && rec.analyze(st)

	if fast {
		if fixed {
			f.accelerate(rec, i, limit)
			return
		}

		// 先按有符号数排除空区间，再按无符号数比较长度，允许跨越整个 int64 值域。
		f.get(i)
		f.get(limit)
		f.emit(0x53) // i64.lt_s
		f.get(limit)
		f.get(i)
		f.emit(sub)
		f.integer(threshold)
		f.emit(0x5a, 0x71, ifOp, void) // i64.ge_u, i32.and
		f.accelerate(rec, i, limit)
		f.emit(elseOp)
	}

	f.emit(block, void, loop, void)
	f.get(i)
	f.get(limit)
	f.emit(0x59, brIf, 1, block, void) // i64.ge_s

	if fixedLo && lo.I64 > 0 {
		f.known[st.Var] = true
	}

	f.stmts(st.Body, 0)
	f.emit(end)
	f.get(i)
	f.integer(1)
	f.emit(add)
	f.set(i)
	f.emit(br, 0, end, end)

	if fast {
		f.emit(end)
	}

	f.known = f.known.invariant()
}
