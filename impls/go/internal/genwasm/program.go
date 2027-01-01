package genwasm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"lang-go/internal/ir"
	"lang-go/internal/types"
	"slices"
	"strconv"
	"strings"
)

// 所有用户函数为 () -> i32。函数表保存真实的 Wasm 函数，运行时只管理值和帧。
const runtimeABI = "0reset 0list 0dict 1reference 1float 1text 1get 1arg 1closure 1leave 1iter 1advance 1current 1failed 1scope 1unscope 2define 2assign 2append 2at 2field 2variant 2tag 2payload 2range 2unary 2builtin 2enter 2method 3put 3binary 3slice 0mark 1reclaim 1array 2sum 2param 1snapshot 1enter0 2enter1 3enter2 2method1 3method2 1builtin0 2builtin1 3builtin2 1variant0 2variant1 3variant2 4unbox_int 5box_int 6int_slot 2row 3member 3slot 2project 2host 2spawn 1pending 0resume"

type program struct {
	rowFields          map[string]int
	slots              map[string]map[string]int
	ids                map[string]int
	names              map[string]int
	data, bodies, code code
	count, temps       int
	err                error
}

func executable(ip *ir.Prog) ([]byte, error) {
	p := program{ids: map[string]int{}, names: map[string]int{}}
	module := code{0, 'a', 's', 'm', 1, 0, 0, 0}
	section := func(id byte, b code) { module.emit(id); module.blob(b) }

	types := code{7}
	for n := range 4 {
		types.emit(0x60)
		types.index(n)

		for range n {
			types.emit(i32)
		}

		types.emit(1, i32)
	}

	// 4、5 在句柄和 i64 之间转换，6 按声明槽直接读取整数。
	types.emit(0x60, 1, i32, 1, i64, 0x60, 1, i64, 1, i32, 0x60, 3, i32, i32, i32, 1, i64)
	section(1, types)

	abi := strings.Fields(runtimeABI)

	var imports code
	imports.index(len(abi) + 2)

	for i, v := range abi {
		p.ids[v[1:]] = i

		imports.blob([]byte("lang"))
		imports.blob([]byte(v[1:]))
		imports.emit(0, v[0]-'0')
	}

	imports.blob([]byte("lang"))
	imports.blob([]byte("memory"))
	imports.emit(2, 0, 1)
	imports.blob([]byte("lang"))
	imports.blob([]byte("pool"))
	imports.emit(3, i32, 0)
	section(2, imports)

	if err := p.start(ip); err != nil {
		return nil, err
	}

	if len(p.data) > 65536 {
		return nil, errors.New("wasm 常量区超过 64 KiB")
	}

	var funcs code
	funcs.index(p.count)

	for range p.count {
		funcs.emit(0)
	}

	section(3, funcs)

	table := code{1, 0x70, 0}
	table.index(p.count)
	section(4, table)

	exp := code{1}
	exp.blob([]byte("main"))
	exp.emit(0)
	exp.index(len(abi) + p.count - 1)
	section(7, exp)

	elem := code{1, 0, 0x41, 0, end}
	elem.index(p.count)

	for i := range p.count {
		elem.index(len(abi) + i)
	}

	section(9, elem)

	var bodies code
	bodies.index(p.count)
	section(10, append(bodies, p.bodies...))

	data := code{1, 0, 0x23, 0, end}
	data.blob(p.data)
	section(11, data)

	return module, nil
}

func (p *program) start(ip *ir.Prog) error {
	p.slots = make(map[string]map[string]int, len(ip.Structs))
	for _, s := range ip.Structs {
		offsets := make(map[string]int, len(s.Fields))
		for i, f := range s.Fields {
			offsets[f.Name] = i
		}

		p.slots[s.Name] = offsets
	}

	p.rt("reset")
	p.drop()

	for _, fn := range ip.Fns {
		name, params := fn.Name, fn.Params
		if fn.Recv != nil {
			if fn.Recv.Typ.Sym == nil {
				return fmt.Errorf("wasm 不支持该接收者 %s", name)
			}

			name = fn.Recv.Typ.Sym.Name + "." + name
			params = append([]*ir.Local{fn.Recv}, params...)
		}

		p.key(name)

		host := ""
		if fn.Extern {
			host = fn.ExternHost + "." + name
		}

		p.function(params, fn.Body, host)
		p.rt("define")
		p.drop()
	}

	for _, g := range ip.Globals {
		p.stmt(g, -1)
	}

	p.key("main")
	p.rt("get")
	p.rt("enter0")
	p.invoke()
	p.drop()
	p.finish()

	return p.err
}

func (p *program) finish() {
	var body code
	body.emit(1)
	body.index(p.temps)
	body.emit(i32)
	body.emit(p.code...)
	body.emit(0x41, 0, end)
	p.bodies.blob(body)
	p.count++
}

func (p *program) function(params []*ir.Local, body []ir.Stmt, host string) {
	saved, n := p.code, p.temps

	p.code, p.temps = nil, 0
	for i, v := range params {
		p.key(v.Name)
		p.num(i)
		p.rt("param")
		p.drop()
	}

	if host != "" {
		p.key(host)
		p.num(len(params))
		p.rt("host")
		p.code.emit(15)
	} else {
		p.block(body, -1)
	}
	p.finish()
	p.code, p.temps = saved, n
	p.num(p.count - 1)
	p.rt("closure")
}

func (p *program) rt(name string) {
	id, ok := p.ids[name]
	if !ok {
		p.err = fmt.Errorf("wasm 未知运行时函数 %s", name)
		return
	}

	p.code.emit(0x10)
	p.code.index(id)
}
func (p *program) drop()     { p.code.emit(0x1a) }
func (p *program) num(n int) { p.code.signedConst(0x41, int64(n)) }
func (p *program) key(s string) {
	i, ok := p.names[s]
	if !ok {
		if len(s) > 65536 {
			p.err = errors.New("wasm 字符串过长")
			return
		}

		i = len(p.data)
		p.names[s] = i
		p.data = binary.LittleEndian.AppendUint32(p.data, uint32(len(s))) //nolint:gosec // 单条长度已检查。
		p.data = append(p.data, s...)
	}

	p.num(i)
}
func (p *program) save() int { n := p.temps; p.temps++; p.code.set(n); return n }
func (p *program) invoke()   { p.code.emit(0x11, 0, 0); p.rt("leave") }
func (p *program) args(items []ir.Expr) {
	p.rt("list")

	for _, item := range items {
		p.expr(item)
		p.rt("append")
	}
}

// 至多两个参数直接走 Wasm 操作数栈。先保存前一个参数的值，再求后一个。
func (p *program) arguments(kind string, args []ir.Expr) {
	if len(args) > 2 {
		p.args(args)
		p.rt(kind)

		return
	}

	for i, arg := range args {
		p.expr(arg)

		if i+1 < len(args) {
			p.rt("snapshot")
		}
	}

	p.rt(kind + strconv.Itoa(len(args)))
}

func (p *program) call(c *ir.Call) {
	switch {
	case c.Builtin != "":
		p.key(c.Builtin)

		if c.Builtin != "recv" {
			p.arguments("builtin", c.Args)
			return
		}
		// 接收方只求值一次。队列空时才让出执行权，返回后重新检查。
		p.expr(c.Args[0])
		ch := p.save()
		p.code.emit(loop, void)
		p.code.get(ch)
		p.rt("pending")
		p.code.emit(4, void)
		p.rt("resume")
		p.invoke()
		p.drop()
		p.code.emit(br, 1, end, end)
		p.code.get(ch)
		p.rt("builtin1")
	case c.Method != nil:
		p.key(c.Method.Name)
		p.arguments("method", append([]ir.Expr{c.Recv}, c.Args...))
		p.invoke()
	default:
		switch {
		case c.Callee != nil:
			p.expr(c.Callee)
		case c.Fn != nil:
			p.key(c.Fn.Name)
			p.rt("get")
		default:
			p.err = errors.New("wasm 无法识别的调用")
			return
		}

		p.arguments("enter", c.Args)
		p.invoke()
	}
}

func (p *program) literal(v *ir.Const) {
	switch v.Kind {
	case ir.KInt:
		if v.I64 >= -(1<<30) && v.I64 < 1<<30 {
			p.num(int(v.I64) - (1 << 30))
		} else {
			p.code.integer(v.I64)
			p.rt("box_int")
		}
	case ir.KStr:
		p.key(v.S)
		p.rt("text")
	case ir.KFloat:
		p.key(strconv.FormatFloat(v.F64, 'g', -1, 64))
		p.rt("float")
	case ir.KBool:
		if v.B {
			p.num(2)
		} else {
			p.num(1)
		}
	}
}

func (p *program) expr(e ir.Expr) {
	switch v := e.(type) {
	case nil:
		p.num(0)
	case *ir.Const:
		p.literal(v)
	case *ir.LocalGet:
		p.key(v.Local.Name)
		p.rt("get")
	case *ir.FnGet:
		p.key(v.Name)
		p.rt("get")
	case *ir.FnLit:
		p.function(v.Params, v.Body, "")
	case *ir.Call:
		p.call(v)
	case *ir.Ctor:
		p.key(v.Sym.Name)
		p.arguments("variant", v.Args)
	case *ir.Try:
		p.expr(v.X)
		n := p.save()
		p.code.get(n)
		p.rt("failed")
		p.code.emit(ifOp, void)
		p.code.get(n)
		p.code.emit(15, end)
		p.code.get(n)
		p.num(0)
		p.rt("payload")
	case *ir.Binary:
		p.bin(v)
	case *ir.Unary:
		p.unary(v)
	case *ir.Match:
		p.match(v)
	default:
		p.container(e)
	}
}

func (p *program) unary(v *ir.Unary) {
	if x, ok := v.X.(*ir.LocalGet); ok && v.Op == ir.OpRef {
		p.key(x.Local.Name)
		p.rt("reference")

		return
	}

	p.key(string(v.Op))
	p.expr(v.X)
	p.rt("unary")
}

func (p *program) container(e ir.Expr) {
	switch v := e.(type) {
	case *ir.SliceLit:
		p.args(v.Elems)
		p.rt("array")
	case *ir.MapLit:
		p.rt("dict")

		for i, k := range v.Keys {
			p.expr(k)
			p.expr(v.Vals[i])
			p.rt("put")
		}
	case *ir.StructLit:
		p.key(v.Struct.Name)
		p.num(len(v.Fields))
		p.rt("row")

		for _, f := range v.Fields {
			p.key(f.Name)
			p.expr(f.Val)
			p.rt("member")
		}
	case *ir.Field:
		p.field(v, false)
	case *ir.Index:
		p.expr(v.Obj)
		p.expr(v.Idx)
		p.rt("at")
	case *ir.Slice:
		p.expr(v.Obj)
		p.expr(v.Lo)
		p.expr(v.Hi)
		p.rt("slice")
	case *ir.Range:
		p.expr(v.Lo)
		p.expr(v.Hi)
		p.rt("range")
	default:
		p.err = fmt.Errorf("wasm 不支持表达式 %T", e)
	}
}

func (p *program) field(v *ir.Field, raw bool) {
	if n, ok := p.rowFields[v.Name]; ok {
		p.code.get(n)

		if raw {
			p.rt("unbox_int")
		}

		return
	}
	p.expr(v.Obj)
	p.key(v.Name)

	if t := v.Obj.Typ(); t != nil && t.Kind == types.KStruct && t.Sym != nil {
		if pos, ok := p.slots[t.Sym.Name][v.Name]; ok {
			p.num(pos)

			if raw {
				p.rt("int_slot")
			} else {
				p.rt("slot")
			}

			return
		}
	}

	p.rt("field")

	if raw {
		p.rt("unbox_int")
	}
}

// 除法、取余和移位仍走带语言错误检查的运行时。
func programIntOp(b *ir.Binary) byte {
	l, r := b.L.Typ(), b.R.Typ()
	if l == nil || r == nil || l.Kind != types.KInt || r.Kind != types.KInt {
		return 0
	}

	if b.Op == ir.OpSlash || b.Op == ir.OpPercent || b.Op == ir.OpShl || b.Op == ir.OpShr {
		return 0
	}

	return intOps[b.Op]
}

func (p *program) integer(x ir.Expr) {
	switch v := x.(type) {
	case *ir.Const:
		p.code.integer(v.I64)

		return
	case *ir.Field:
		p.field(v, true)

		return
	case *ir.Binary:
		if op := programIntOp(v); op != 0 {
			p.integer(v.L)
			p.integer(v.R)
			p.code.emit(op)

			return
		}
	}

	p.expr(x)
	p.rt("unbox_int")
}

func (p *program) bin(b *ir.Binary) {
	if op := programIntOp(b); op != 0 {
		p.integer(b)

		if op < 0x60 {
			p.code.emit(0x41, 1, 0x6a) // 比较结果 0/1 对应布尔句柄 1/2。
		} else {
			p.rt("box_int")
		}

		return
	}

	if b.Op != ir.OpAndAnd && b.Op != ir.OpOrOr {
		p.key(string(b.Op))
		p.expr(b.L)
		p.expr(b.R)
		p.rt("binary")

		return
	}

	p.expr(b.L)
	p.code.emit(0x41, 2, 0x46)
	p.code.emit(ifOp, i32)

	if b.Op == ir.OpAndAnd {
		p.expr(b.R)
	} else {
		p.num(2)
	}

	p.code.emit(elseOp)

	if b.Op == ir.OpOrOr {
		p.expr(b.R)
	} else {
		p.num(1)
	}

	p.code.emit(end)
}

func (p *program) match(m *ir.Match) {
	p.expr(m.Scrut)
	n := p.save()

	for _, a := range m.Arms {
		switch pat := a.Pat.(type) {
		case *ir.LitPat:
			p.key("==")
			p.code.get(n)
			p.expr(pat.Val)
			p.rt("binary")
			p.code.emit(0x41, 2, 0x46)
		case *ir.CtorPat:
			p.code.get(n)
			p.key(pat.Sym.Name)
			p.rt("tag")
		default:
			p.num(1)
		}

		p.code.emit(ifOp, i32)
		p.num(0)
		p.rt("scope")
		p.drop()
		p.bind(a.Pat, n)
		p.expr(a.Body)
		p.rt("unscope")
		p.code.emit(elseOp)
	}

	p.code.emit(0)

	for range m.Arms {
		p.code.emit(end)
	}
}

func (p *program) bind(pat ir.Pat, n int) {
	switch v := pat.(type) {
	case *ir.BindPat:
		p.key(v.Name)
		p.code.get(n)
		p.rt("define")
		p.drop()
	case *ir.CtorPat:
		for i, sub := range v.Subs {
			p.code.get(n)
			p.num(i)
			p.rt("payload")
			p.bind(sub, p.save())
		}
	}
}

// 先保存迭代器等跨轮值。正常回边和 continue 共用同一个回收点。
func (p *program) loopHead() {
	p.rt("mark")
	base := p.save()
	p.code.emit(block, void, loop, void)
	p.code.get(base)
	p.rt("reclaim")
	p.drop()
}

func (p *program) block(body []ir.Stmt, depth int) {
	for _, s := range body {
		p.stmt(s, depth)
	}
}

// 仅折叠无额外副作用的累加。运行时不支持该数组时复用已求值的迭代对象。
func (p *program) sumGuard(v *ir.ForIn) bool {
	if len(v.Body) != 1 {
		return false
	}

	a, ok := v.Body[0].(*ir.Assign)
	if !ok || a.Op != ir.OpPlusA {
		return false
	}

	dst, local := a.Target.(*ir.LocalGet)
	if !local || dst.Local.Name == v.Var.Name {
		return false
	}

	src, ref := a.Val.(*ir.LocalGet)
	if !ref || src.Local.Name != v.Var.Name {
		return false
	}

	input := p.save()
	p.code.get(input)
	p.key(dst.Local.Name)
	p.rt("sum")
	p.code.emit(0x45, ifOp, void)
	p.code.get(input)

	return true
}

// 循环体只能读取当前行的整数字段。遇到写字段、取址、遮蔽和未知调用就保留普通迭代。
type projection struct {
	row    string
	fields []string
}

func (r *projection) field(x *ir.Field) bool {
	obj, ok := x.Obj.(*ir.LocalGet)
	if !ok || obj.Local.Name != r.row || obj.Typ().Kind != types.KStruct || x.Typ().Kind != types.KInt {
		return false
	}

	if !slices.Contains(r.fields, x.Name) {
		r.fields = append(r.fields, x.Name)
	}

	return true
}

func (r *projection) pure(e ir.Expr) bool {
	switch x := e.(type) {
	case *ir.Const:
		return true
	case *ir.LocalGet:
		return x.Local.Name != r.row
	case *ir.Binary:
		return r.pure(x.L) && r.pure(x.R)
	case *ir.Unary:
		return x.Op != ir.OpRef && r.pure(x.X)
	case *ir.Field:
		return r.field(x)
	case *ir.Match:
		return r.pure(x.Scrut) && r.arms(x.Arms)
	case *ir.Ctor:
		return r.argument(x.Args)
	case *ir.Call:
		return x.Builtin == "err" && r.argument(x.Args)
	}

	return false
}

func (r *projection) argument(args []ir.Expr) bool {
	return len(args) == 1 && r.pure(args[0])
}

func (r *projection) arms(arms []ir.Arm) bool {
	for _, a := range arms {
		switch a.Pat.(type) {
		case *ir.WildPat, *ir.LitPat:
			if !r.pure(a.Body) {
				return false
			}
		default:
			return false
		}
	}

	return true
}

func (r *projection) safe(stmt ir.Stmt) bool {
	switch a := stmt.(type) {
	case *ir.If:
		return r.pure(a.Cond) && r.body(a.Then) && r.body(a.Else)
	case *ir.Assign:
		l, ok := a.Target.(*ir.LocalGet)
		return ok && l.Typ().Kind == types.KInt && r.pure(a.Val)
	case *ir.Let:
		return a.Local.Name != r.row && r.pure(a.Init)
	case *ir.Return:
		return r.pure(a.Val)
	case *ir.Break, *ir.Continue:
		return true
	}

	return false
}

func (r *projection) body(stmts []ir.Stmt) bool {
	for _, s := range stmts {
		if !r.safe(s) {
			return false
		}
	}

	return true
}

func (p *program) forRows(v *ir.ForIn, fields []string) {
	p.key(strings.Join(fields, ","))
	p.rt("project")
	ptr := p.save()
	p.code.get(ptr)
	p.code.get(ptr)
	p.code.emit(0x28, 2, 0, 0x6a)
	limit := p.save()
	p.loopHead()
	p.code.get(ptr)
	p.code.get(limit)
	p.code.emit(0x46, brIf, 1)

	p.rowFields = map[string]int{}
	for i, k := range fields {
		p.code.get(ptr)
		p.code.emit(0x28, 2)
		p.code.index((i + 1) * 4)
		p.rowFields[k] = p.save()
	}

	p.code.get(ptr)
	p.num(len(fields) * 4)
	p.code.emit(0x6a)
	p.code.set(ptr)

	p.num(0)
	p.rt("scope")
	p.drop()
	p.block(v.Body, 0)
	p.rowFields = nil
	p.num(0)
	p.rt("unscope")
	p.drop()
	p.code.emit(br, 0, end, end)
}

func (p *program) stmt(s ir.Stmt, d int) {
	switch v := s.(type) {
	case *ir.Let:
		p.key(v.Local.Name)
		p.expr(v.Init)
		p.rt("define")
		p.drop()
	case *ir.Assign:
		p.assign(v)
	case *ir.Return:
		p.expr(v.Val)
		p.code.emit(15)
	case *ir.Eval:
		p.expr(v.X)
		p.drop()
	case *ir.If:
		p.expr(v.Cond)
		p.code.emit(0x41, 2, 0x46)
		p.rt("scope")
		p.code.emit(ifOp, void)
		p.block(v.Then, d+1)
		p.code.emit(elseOp)
		p.block(v.Else, d+1)
		p.code.emit(end)
		p.num(0)
		p.rt("unscope")
		p.drop()
	case *ir.While:
		p.loopHead()
		p.expr(v.Cond)
		p.code.emit(0x41, 2, 0x46)
		p.code.emit(0x45, brIf, 1)
		p.num(0)
		p.rt("scope")
		p.drop()
		p.block(v.Body, 0)
		p.num(0)
		p.rt("unscope")
		p.drop()
		p.code.emit(br, 0, end, end)
	case *ir.ForIn:
		p.expr(v.Iter)

		r := projection{row: v.Var.Name}
		if v.Kind == ir.IterSlice && r.body(v.Body) && len(r.fields) > 0 {
			p.forRows(v, r.fields)
			return
		}
		guarded := p.sumGuard(v)
		p.rt("iter")
		it := p.save()
		p.loopHead()
		p.code.get(it)
		p.rt("advance")
		p.code.emit(0x45, brIf, 1)
		p.num(0)
		p.rt("scope")
		p.drop()
		p.key(v.Var.Name)
		p.code.get(it)
		p.rt("current")
		p.rt("define")
		p.drop()
		p.block(v.Body, 0)
		p.num(0)
		p.rt("unscope")
		p.drop()
		p.code.emit(br, 0, end, end)

		if guarded {
			p.code.emit(end)
		}
	case *ir.Break:
		p.jump(d+1, d+1)
	case *ir.Continue:
		p.jump(d+1, d)
	case *ir.Spawn:
		p.key(v.Fn.Name)
		p.rt("get")
		p.args(v.Args)
		p.rt("spawn")
		p.drop()
	case *ir.FnDef:
		p.key(v.Fn.Name)
		p.function(v.Fn.Params, v.Fn.Body, "")
		p.rt("define")
		p.drop()
	default:
		p.err = fmt.Errorf("wasm 不支持语句 %T", s)
	}
}

// 跳出循环体前退出内层条件块和循环作用域。break 比 continue 多跨越一个标签。
func (p *program) jump(scopes, label int) {
	for range scopes {
		p.num(0)
		p.rt("unscope")
		p.drop()
	}

	p.code.emit(br)
	p.code.index(label)
}

func (p *program) assign(v *ir.Assign) {
	target := "put"

	switch t := v.Target.(type) {
	case *ir.LocalGet:
		p.key(t.Local.Name)

		target = "assign"
	case *ir.Field:
		p.expr(t.Obj)
		p.key(t.Name)
		p.rt("text")
	case *ir.Index:
		p.expr(t.Obj)
		p.expr(t.Idx)
	default:
		p.err = fmt.Errorf("wasm 不支持赋值目标 %T", t)
		return
	}

	if v.Op != ir.OpAssign {
		p.compound(v, target)
	}

	p.expr(v.Val)

	if v.Op != ir.OpAssign {
		p.rt("binary")
	}

	p.rt(target)
	p.drop()
}

// 先保存目标和下标，确保复合赋值只计算一次左值。
func (p *program) compound(v *ir.Assign, target string) {
	key := p.save()

	obj := -1
	if target == "put" {
		obj = p.save()
		p.code.get(obj)
	}

	p.code.get(key)

	if v.Op == ir.OpPlusA {
		p.key("+=")
	} else {
		p.key(strings.TrimSuffix(string(v.Op), "="))
	}

	if obj >= 0 {
		p.code.get(obj)
		p.code.get(key)
		p.rt("at")
	} else {
		p.code.get(key)
		p.rt("get")
	}
}
