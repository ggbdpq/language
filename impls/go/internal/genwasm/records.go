package genwasm

import (
	"encoding/binary"
	"lang-go/internal/ir"
	"lang-go/internal/types"
)

// 线性内存的第一页放 UTF-8 常量，宿主从第二页开始写入本次调用的参数。
type memoryLayout struct {
	used    bool
	records map[string][]ir.FieldDecl
	data    code
}

func (m *memoryLayout) fields(t *types.Type) ([]ir.FieldDecl, bool) {
	if t.Kind == types.KSlice {
		t = t.Elem
	}

	if t.Kind != types.KStruct || t.Sym == nil {
		return nil, false
	}

	fields := m.records[t.Sym.Name]
	for _, field := range fields {
		if field.Typ.Kind != types.KInt {
			return nil, false
		}
	}

	return fields, len(fields) != 0
}

func (f *function) field(v *ir.Field) {
	fields, _ := f.layout.fields(v.Obj.Typ())
	for n, field := range fields {
		if field.Name == v.Name {
			f.expr(v.Obj)
			f.emit(0x29, 3)
			f.index(n * 8)

			return
		}
	}

	f.fail("不支持字段 %s", v.Name)
}

// 提取局部记录的字段和常量边界，不能合并两次函数调用。
func fieldLimit(e ir.Expr, op ir.Op) (*ir.Local, *ir.Field, int64) {
	if cmp, ok := e.(*ir.Binary); ok && cmp.Op == op {
		field, isField := cmp.L.(*ir.Field)

		limit, isConst := cmp.R.(*ir.Const)
		if isField && isConst && limit.Kind == ir.KInt {
			if obj, ok := field.Obj.(*ir.LocalGet); ok {
				return obj.Local, field, limit.I64
			}
		}
	}

	return nil, nil, 0
}

// x < lo || x > hi 等价于无符号 (x - lo) > hi - lo。左结合的前缀仍然短路。
func (f *function) outside(l, r ir.Expr) bool {
	var prefix ir.Expr
	if chain, ok := l.(*ir.Binary); ok && chain.Op == ir.OpOrOr {
		prefix, l = chain.L, chain.R
	}

	a, x, lo := fieldLimit(l, ir.OpLt)

	b, y, hi := fieldLimit(r, ir.OpGt)
	if a == nil || a != b || x.Name != y.Name || lo < 0 || hi < lo {
		return false
	}

	if prefix != nil {
		f.expr(prefix)
		f.emit(ifOp, i32, 0x41, 1, elseOp)
	}

	f.field(x)
	f.integer(lo)
	f.emit(sub)
	f.integer(hi - lo)
	f.emit(0x56)

	if prefix != nil {
		f.emit(end)
	}

	return true
}

// 长度存在头部，游标每轮递增一个记录的字节数。continue 也必须经过递增步骤。
func (f *function) forRows(st *ir.ForIn) {
	fields, ok := f.layout.fields(st.Iter.Typ())
	if !ok {
		f.fail("不支持遍历 %s", st.Iter.Typ())
		return
	}

	row, left := f.temp(i32), f.temp(i32)
	f.expr(st.Iter)
	f.emit(0x22)
	f.index(row)
	f.emit(0x28, 2, 0)
	f.set(left)
	f.get(row)
	f.emit(0x41, 8, 0x6a)
	f.set(row)
	f.slots[st.Var] = row
	f.known = f.known.invariant()
	// 入口只测一次空数组，后续用递减后的剩余行数直接决定是否回跳。
	f.emit(block, void)
	f.get(left)
	f.emit(0x45, brIf, 0, loop, void, block, void)
	f.stmts(st.Body, 0)
	f.emit(end)
	f.get(row)
	f.integer(int64(len(fields)) * 8)
	f.emit(0xa7, 0x6a)
	f.set(row)
	f.get(left)
	f.emit(0x41, 1, 0x6b)
	f.emit(0x22)
	f.index(left)
	f.emit(brIf, 0, end, end)
	f.known = f.known.invariant()
}

func isResult(t *types.Type) bool {
	return t != nil && t.Kind == types.KResult && types.ResultOk(t).Kind == types.KInt && types.ResultErr(t).Kind == types.KError
}

// Result 以 (i64 数值, i32 错误地址) 返回。0 地址表示成功，负整数也可以是成功值。
func (f *function) result(v *ir.Ctor) {
	if !isResult(f.fn.Ret) || len(v.Args) != 1 {
		f.fail("需要 Result[int, error]")
		return
	}

	if v.Sym.Name == "Ok" {
		f.expr(v.Args[0])
		f.emit(0x41, 0)

		return
	}

	call, ok := v.Args[0].(*ir.Call)
	if v.Sym.Name != "Err" || !ok || call.Builtin != "err" || len(call.Args) != 1 {
		f.fail("仅支持 Err(err(字符串常量))")
		return
	}

	msg, ok := call.Args[0].(*ir.Const)
	if !ok || msg.Kind != ir.KStr {
		f.fail("错误消息需要字符串常量")
		return
	}

	if len(msg.S) > 65528-len(f.layout.data)-4 {
		f.fail("字符串常量超过一页")
		return
	}

	f.integer(0)
	f.integer(8 + int64(len(f.layout.data)))
	f.emit(0xa7)
	f.layout.data = binary.LittleEndian.AppendUint32(f.layout.data, uint32(len(msg.S))) //nolint:gosec // 上方限制在一页以内。
	f.layout.data = append(f.layout.data, msg.S...)
}

func (f *function) tryResult(v *ir.Try) {
	if !isResult(f.fn.Ret) || !isResult(v.X.Typ()) {
		f.fail("? 需要 Result[int, error]")
		return
	}

	status := f.temp(i32)
	f.expr(v.X)
	f.emit(0x22)
	f.index(status)
	f.emit(ifOp, void)
	f.integer(0)
	f.get(status)
	f.emit(0x0f, end)
}
