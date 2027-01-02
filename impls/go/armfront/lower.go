// Package armfront 将检查后的 IR 降到自举核心；不解释用户代码。
// 与 native/lower.py 共用 values.cpp ABI，捕获 cell，参数按值快照。
package armfront

import (
	"errors"
	"fmt"
	"lang-go/internal/hir"
	"lang-go/internal/ir"
	"lang-go/internal/load"
	"lang-go/internal/pipeline"
	"lang-go/internal/semantic"
	"lang-go/internal/syntax"
	"lang-go/internal/types"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type module struct {
	ids             map[*semantic.Symbol]int
	direct          map[int]bool
	writes          map[int]map[string]bool
	globals, names  map[string]string
	shapes          map[string][]string
	primitives      map[string]string
	indirect, tasks map[int]int
	calls           map[int]bool
	next            int
	code            strings.Builder
}
type function struct {
	*module
	lines            strings.Builder
	plain            bool
	writes           map[string]bool
	ints             map[*ir.Local]string
	cells            map[*ir.Local]string
	seq              int
	borrowed         *ir.Local
	columns          map[int]string
	snapshot         bool
	lengthOf, length string
	rows, index      string
}

var (
	num = strconv.Itoa
	ops = map[ir.Op]string{"+": "add", "-": "sub", "*": "mul", "/": "div", "%": "rem", "<": "lt", ">": "gt", "<=": "le", ">=": "ge", "==": "eq", "!=": "ne", "&": "and", "|": "or", "^": "xor", "<<": "shl", ">>": "shr"}
)

func (m *module) primitive(name string, args ...string) string {
	if name == "" {
		panic("invalid primitive")
	}

	var params []string

	for i, a := range args {
		typ := "int"
		if strings.HasPrefix(a, "\"") {
			typ = "string"
		}

		params = append(params, "a"+num(i)+": "+typ)
	}

	signature := strings.Join(params, ", ")
	if prev, ok := m.primitives[name]; ok && prev != signature {
		panic("inconsistent ABI " + name)
	}

	m.primitives[name] = signature

	return "v_" + name + "(" + strings.Join(args, ", ") + ")"
}

func (m *module) newFn() *function { return &function{module: m, cells: make(map[*ir.Local]string)} }

func (m *module) id(s *semantic.Symbol) int {
	i, ok := m.ids[s]
	if !ok {
		panic("unresolved function")
	}

	return i
}

func (m *module) emit(id int, params, captures []*ir.Local, body []ir.Stmt) {
	f := m.newFn()
	f.plain = m.direct[id]
	f.writes = m.writes[id]
	f.ints = make(map[*ir.Local]string)
	f.line("let frame = " + m.primitive("mark"))

	for i, c := range captures {
		f.cells[c] = f.call("at", "env", num(i))
	}

	sig := "env: int"

	var signature strings.Builder

	for i, p := range params {
		a := "a" + num(i)

		signature.WriteString(", " + a + ": int")

		if p.Name != "_" {
			if f.unboxed(p) {
				f.cells[p] = a
			} else {
				f.cells[p] = f.call("parameter", a)
			}
		}
	}

	sig += signature.String()

	if !f.block(body) {
		f.line("return " + m.primitive("release", "frame", "0"))
	}

	fmt.Fprintf(&m.code, "fn f%d(%s): int {\n%s}\n", id, sig, f.lines.String())
}

func (m *module) define(fn *ir.Fn) {
	if fn.Extern {
		panic("unsupported extern")
	}

	params := fn.Params
	if fn.Recv != nil {
		params = append([]*ir.Local{fn.Recv}, params...)
	}

	m.emit(m.id(fn.Sym), params, nil, fn.Body)
}

func (m *module) dispatch() {
	for _, arity := range slices.Sorted(maps.Keys(m.calls)) {
		sig, args := "", ""

		var (
			arguments strings.Builder
			signature strings.Builder
		)

		for i := range arity {
			a := ", a" + num(i)
			signature.WriteString(a + ": int")
			arguments.WriteString(a)
		}

		args += arguments.String()
		sig += signature.String()

		fmt.Fprintf(&m.code, "fn apply%d(fun: int%s): int {\nlet n = %s\n", arity, sig, m.primitive("code", "fun", num(arity)))

		for _, id := range slices.Sorted(maps.Keys(m.indirect)) {
			if m.indirect[id] == arity {
				fmt.Fprintf(&m.code, "if n == %d { return f%d(%s%s) }\n", id, id, m.primitive("env", "fun"), args)
			}
		}

		m.code.WriteString("assert(false, \"invalid closure\")\nreturn 0\n}\n")
	}

	if _, ok := m.primitives["b_recv"]; !ok {
		return
	}

	fmt.Fprintf(&m.code, "fn receive(args: int): int {\nwhile %s != 0 {\nlet task = %s\nlet argv = %s\n", m.primitive("pending", "args"), m.primitive("target"), m.primitive("resume"))

	for _, id := range slices.Sorted(maps.Keys(m.tasks)) {
		args := ""

		var arguments strings.Builder
		for i := range m.tasks[id] {
			arguments.WriteString(", " + m.primitive("at", "argv", num(i)))
		}

		args += arguments.String()

		fmt.Fprintf(&m.code, "if task == %d { f%d(0%s) }\n", id, id, args)
	}

	m.code.WriteString("}\nreturn v_b_recv(args)\n}\n")
}

// Analyze 使用 CLI 同一装载器与诊断；仅在标量核心无法直接编译时展开装箱。
func Analyze() (func() []byte, error) {
	ast, _, err := load.Program(".", false)
	if err != nil {
		return nil, err
	}

	a, err := pipeline.AnalyzeStmts(ast)
	if err != nil {
		var lines []string
		for _, d := range pipeline.Diagnostics(err) {
			lines = append(lines, d.Error())
		}

		if len(lines) > 0 {
			return nil, fmt.Errorf("%s", strings.Join(lines, "\n"))
		}

		return nil, err
	}

	p := a.Prog
	if p.Main == nil || p.Main.Recv != nil || len(p.Main.Params) != 0 {
		return nil, errors.New("expected fn main()")
	}

	return func() []byte { return lower(p, a.HIR) }, nil
}

func (m *module) analyzeBindings(h *hir.Prog) {
	// 以函数为边界：含捕获或取址的函数保留原有 cell 语义。
	m.direct = make(map[int]bool)

	m.writes = make(map[int]map[string]bool)
	for _, fn := range h.Fns {
		if id, ok := m.ids[fn.Sym]; ok {
			m.direct[id] = true
			// 同名遮蔽保守合并；数组元素写入不改变绑定本身。
			m.writes[id] = map[string]bool{}

			hir.WalkStmts(fn.Body, func(stmt hir.Stmt) {
				if a, ok := stmt.(*hir.Assign); ok {
					if l, ok := a.Target.(*hir.LocalRef); ok {
						m.writes[id][l.Name] = true
					}
				}
			}, func(x hir.Expr) {
				switch x := x.(type) {
				case *hir.FnLit:
					m.direct[id] = false
				case *hir.Unary:
					if x.Op == syntax.Amp {
						m.direct[id] = false
					}
				}
			}, nil)
		}
	}
}

func lower(p *ir.Prog, h *hir.Prog) []byte {
	m := &module{ids: map[*semantic.Symbol]int{}, globals: map[string]string{}, primitives: map[string]string{}, calls: map[int]bool{}, tasks: map[int]int{}, indirect: map[int]int{}, next: len(p.Fns)}
	m.names = make(map[string]string)

	m.shapes = make(map[string][]string)
	for i, fn := range p.Fns {
		m.ids[fn.Sym] = i
	}

	m.analyzeBindings(h)

	for i, g := range p.Globals {
		m.globals[g.Local.Name] = "g" + num(i)
	}

	for _, fn := range p.Fns {
		m.define(fn)
	}

	entry := m.newFn()
	for _, g := range p.Globals {
		entry.line(m.globals[g.Local.Name] + " = " + entry.call("cell", entry.expr(g.Init)))
	}

	// 在用户全局初始化和首次 mark 前分配，回收循环临时值时不移动这些名字。
	m.code.WriteString("fn main() {\n")

	for _, name := range slices.Sorted(maps.Keys(m.names)) {
		fmt.Fprintf(&m.code, "%s = %s\n", m.names[name], m.primitive("text", fmt.Sprintf("\"%x\"", name)))
	}

	for _, name := range slices.Sorted(maps.Keys(m.shapes)) {
		fmt.Fprintf(&m.code, "row%s = %s\n", name, m.primitive("record", name))

		for _, key := range m.shapes[name] {
			m.code.WriteString(m.primitive("set", "row"+name, key, "0") + "\n")
		}
	}

	fmt.Fprintf(&m.code, "%sf%d(0)\n}\n", entry.lines.String(), m.id(p.Main.Sym))
	m.dispatch()

	var out strings.Builder
	for _, name := range slices.Sorted(maps.Keys(m.primitives)) {
		fmt.Fprintf(&out, "extern fn v_%s(%s): int\n", name, m.primitives[name])
	}

	for i := range p.Globals {
		fmt.Fprintf(&out, "var g%d = 0\n", i)
	}

	for i := range len(m.names) {
		fmt.Fprintf(&out, "var key%d = 0\n", i)
	}

	for _, name := range slices.Sorted(maps.Keys(m.shapes)) {
		fmt.Fprintf(&out, "var row%s = 0\n", name)
	}

	out.WriteString(m.code.String())

	return []byte(out.String())
}
func (f *function) line(s string) { f.lines.WriteString(s + "\n") }
func (f *function) temp(kind, rhs string) string {
	f.seq++
	name := "t" + num(f.seq)
	f.line(kind + " " + name + " = " + rhs)

	return name
}

func (f *function) call(name string, args ...string) string {
	return f.temp("let", f.primitive(name, args...))
}

func (m *module) key(s string) string {
	if m.names[s] == "" {
		m.names[s] = "key" + num(len(m.names))
	}

	return m.names[s]
}

func directType(t *types.Type) bool {
	return t != nil && (t.Kind == types.KInt || t.Kind == types.KBool || t.Kind == types.KSlice)
}

func (f *function) unboxed(l *ir.Local) bool {
	return f.plain && directType(l.Typ) && (!l.Mutable || l.Typ.Kind == types.KSlice && !f.writes[l.Name])
}

func (f *function) bind(l *ir.Local, v string) {
	if l.Name == "_" {
		return
	}

	if f.unboxed(l) {
		f.cells[l] = v
	} else {
		f.cells[l] = f.call("cell", v)
	}
}

func (f *function) slot(l *ir.Local) string {
	if v, ok := f.cells[l]; ok {
		return v
	}

	if v, ok := f.globals[l.Name]; ok {
		return v
	}

	panic("unresolved variable " + l.Name)
}

func (f *function) args(nodes []ir.Expr, copyValue bool) string {
	buf := f.call("list")
	for _, x := range nodes {
		v := f.expr(x)
		if copyValue {
			v = f.call("copy", v)
		}

		f.line(f.primitive("append", buf, v))
	}

	return buf
}

// 两个寄存器传数组和共享布局；剩余六个传按源码顺序求值的字段。
func (f *function) appendRow(dst string, x ir.Expr) string {
	row, ok := x.(*ir.StructLit)
	if !ok || len(row.Fields) == 0 || len(row.Fields) > 6 {
		if x.Typ().Kind == types.KStruct {
			return f.primitive("append_row", dst, f.expr(x))
		}

		return f.primitive("append", dst, f.expr(x))
	}

	for _, field := range row.Fields {
		if k := field.Val.Typ().Kind; k != types.KInt && k != types.KBool {
			return f.primitive("append_row", dst, f.expr(x))
		}
	}

	name := f.key(row.Struct.Name)

	var keys []string

	args := []string{dst, "row" + name}

	for _, field := range row.Fields {
		keys = append(keys, f.key(field.Name))
		args = append(args, f.expr(field.Val))
	}

	f.shapes[name] = keys

	for len(args) < 8 {
		args = append(args, "0")
	}

	return f.primitive("pack", args...)
}

func readOnlyArgs(args []ir.Expr) bool {
	for _, a := range args {
		if !readOnly(a) {
			return false
		}
	}

	return true
}

// 只借用不会跨调用、写入或闭包捕获的元素。未识别的 IR 仍逐次复制。
func readOnly(x ir.Expr) bool {
	switch x := x.(type) {
	case nil, *ir.Const, *ir.LocalGet:
		return true
	case *ir.Field:
		return readOnly(x.Obj)
	case *ir.Binary:
		return readOnly(x.L) && readOnly(x.R)
	case *ir.Unary:
		return x.Op != ir.OpRef && readOnly(x.X)
	case *ir.Match:
		for _, arm := range x.Arms {
			if !readOnly(arm.Body) {
				return false
			}
		}

		return readOnly(x.Scrut)
	case *ir.Ctor:
		return readOnlyArgs(x.Args)
	case *ir.Call:
		return readOnlyCall(x)
	}

	return false
}

func readOnlyCall(x *ir.Call) bool {
	return (x.Builtin == "err" || x.Builtin == "println") && readOnlyArgs(x.Args)
}

func canBorrow(body []ir.Stmt, item *ir.Local) bool {
	for _, stmt := range body {
		if !borrowStmt(stmt, item) {
			return false
		}
	}

	return true
}

func borrowStmt(stmt ir.Stmt, item *ir.Local) bool {
	switch s := stmt.(type) {
	case *ir.Assign:
		dst, ok := s.Target.(*ir.LocalGet)
		if !ok || dst.Local == item || !readOnly(s.Val) {
			return false
		}
	case *ir.Let:
		if !readOnly(s.Init) {
			return false
		}
	case *ir.Eval:
		if !readOnly(s.X) {
			return false
		}
	case *ir.Return:
		if !readOnly(s.Val) {
			return false
		}
	case *ir.If:
		return borrowBranches(s, item)
	case *ir.Break, *ir.Continue:
	default:
		return false
	}

	return true
}

func borrowBranches(s *ir.If, item *ir.Local) bool {
	return readOnly(s.Cond) && canBorrow(s.Then, item) && canBorrow(s.Else, item)
}

// ? 的 IR 类型有时仍为 unknown；仅从已确定的 Result 成功类型恢复。
func integerInit(x ir.Expr) bool {
	if t, ok := x.(*ir.Try); ok && x.Typ().Kind == types.KUnknown {
		return types.ResultOk(t.X.Typ()).Kind == types.KInt
	}

	return x.Typ().Kind == types.KInt
}

// 只复用直接数组绑定的长度；短路右侧不能提前执行。
func (f *function) lengthSource(x ir.Expr) string {
	c, ok := x.(*ir.Call)
	if !ok || c.Builtin != "len" || len(c.Args) != 1 {
		return ""
	}

	l, ok := c.Args[0].(*ir.LocalGet)
	if !ok || l.Typ().Kind != types.KSlice || !f.unboxed(l.Local) {
		return ""
	}

	return f.cells[l.Local]
}

func (f *function) rememberLength(cond ir.Expr) {
	first := cond
	for {
		b, ok := first.(*ir.Binary)
		if !ok {
			break
		}

		first = b.L
	}

	if src := f.lengthSource(first); src != "" && f.rowExpr(cond, nil) != "" {
		f.lengthOf, f.length = src, f.call("count", src)
	}
}

func (f *function) local(s *ir.Let) {
	// 仅无捕获、无取址的局部整数可跨回收点保留原始 i64。
	if f.borrowed != nil && f.unboxed(s.Local) && s.Local.Typ.Kind == types.KBool {
		if cond := f.scalar(s.Init); cond != "" {
			v := f.temp("var", "1")
			f.line("if " + cond + " { " + v + " = 2 }")
			f.bind(s.Local, v)

			return
		}
	}

	f.localValue(s)
}

func (f *function) localValue(s *ir.Let) {
	if f.unboxed(s.Local) && s.Local.Typ.Kind == types.KInt && s.Local.Name != "_" {
		switch s.Init.(type) {
		case *ir.Binary, *ir.Match:
			if v := f.rawInt(s.Init); v != "" {
				f.ints[s.Local] = f.temp("let", v)
				return
			}
		}
	}

	if f.plain && s.Local.Name != "_" && s.Local.Mutable && s.Local.Typ != nil && s.Local.Typ.Kind == types.KInt && integerInit(s.Init) {
		f.ints[s.Local] = f.temp("var", f.integer(s.Init))
	} else {
		f.bind(s.Local, f.expr(s.Init))
	}
}

func (f *function) forIn(s *ir.ForIn, countSrc, countValue string) {
	// 先按源码顺序冻结两端；循环变量为当前值快照，continue 不能重复本轮。
	if r, ok := s.Iter.(*ir.Range); ok && f.plain && s.Kind == ir.IterRange {
		cur := f.temp("var", f.integer(r.Lo))
		end := f.temp("let", f.integer(r.Hi))
		mark := f.call("mark")
		f.line("while " + cur + " < " + end + " {")
		f.line(f.primitive("reclaim", mark))
		f.ints[s.Var] = f.temp("let", cur)
		f.line(cur + " += 1")
		f.block(s.Body)
		delete(f.ints, s.Var)
		f.line("}")

		return
	}

	src := f.expr(s.Iter)
	borrow := s.Kind == ir.IterSlice && canBorrow(s.Body, s.Var)

	var index, count, it string

	if borrow {
		if src == countSrc && countValue != "" {
			count = countValue
		} else {
			count = f.call("count", src)
		}

		index = f.temp("var", "0")
		f.scanPrefix(s, src, index, count)
	} else {
		it = f.call("iter", src)
	}

	mark := f.call("mark")
	f.line("while true {")

	if borrow {
		// 首次进入尚无本轮分配；耗尽后由外层回收。
		f.line("if " + index + " >= " + count + " { break }")
		f.line("if " + index + " != 0 { " + f.primitive("reclaim", mark) + " }")
		f.borrowed, f.rows, f.index = s.Var, src, f.temp("let", index)
		// 在循环体之前递增，continue 不会重复读取当前元素。
		f.line(index + " += 1")
		f.snapshotRow(s, src)
	} else {
		f.line(f.primitive("reclaim", mark))
		item := f.call("next", it)
		f.line("if " + item + " == 0 { break }")
		f.bind(s.Var, item)
	}

	f.block(s.Body)
	f.snapshot = false
	f.borrowed = nil
	delete(f.cells, s.Var)
	f.line("}")
}

func (f *function) snapshotRow(s *ir.ForIn, src string) {
	// 仅借用循环使用帧内快照。canBorrow 不允许嵌套循环或写入数组。
	if t := s.Var.Typ; t != nil && t.Kind == types.KStruct && t.Sym != nil && len(t.Sym.Fields) >= 2 && len(t.Sym.Fields) <= 4 && len(s.Body) > 1 {
		f.snapshot = true
		f.line(f.primitive("snapshot", src, f.index, f.rowShape(t)))
	}
}

func (f *function) block(stmts []ir.Stmt) bool {
	prevSrc, prevLen := f.lengthOf, f.length

	f.lengthOf, f.length = "", ""
	defer func() { f.lengthOf, f.length = prevSrc, prevLen }()

	saved := maps.Clone(f.cells)
	outer := f.columns

	f.columns = maps.Clone(outer)
	defer func() { f.cells = saved; f.columns = outer }()

	for _, node := range stmts {
		// 仅从纯长度守卫穿过常量声明到紧随的循环；任何其他语句都可能经别名改变长度。
		countSrc, countValue := f.lengthOf, f.length
		f.lengthOf, f.length = "", ""

		switch s := node.(type) {
		case *ir.Let:
			if _, ok := s.Init.(*ir.Const); ok {
				f.lengthOf, f.length = countSrc, countValue
			}

			f.local(s)
		case *ir.Eval:
			f.expr(s.X)
		case *ir.Assign:
			f.assign(s)
		case *ir.Return, *ir.If, *ir.Break, *ir.Continue:
			if f.exit(node) {
				return true
			}
		case *ir.While:
			mark := f.call("mark")
			f.line("while true {")
			f.line(f.primitive("reclaim", mark))
			f.line("if " + f.expr(s.Cond) + " != 2 { break }")
			f.block(s.Body)
			f.line("}")
		case *ir.ForIn:
			f.forIn(s, countSrc, countValue)
		case *ir.Spawn:
			id := f.id(s.Fn)
			f.tasks[id] = len(s.Args)
			f.line(f.primitive("spawn", num(id), f.args(s.Args, true)))
		case *ir.FnDef:
			f.ids[s.Fn.Sym] = f.next
			f.next++
			f.define(s.Fn)
		default:
			panic(fmt.Sprintf("unsupported statement %T", node))
		}
	}

	return false
}

// 同一只读行内只复用支配当前语句的列。短路右侧不提前读，也不向外发布。
func (f *function) scalar(x ir.Expr) string {
	v := f.rowExpr(x, nil)
	if v != "" && f.borrowed != nil {
		f.cacheFields(x, "")
		return f.rowExpr(x, nil)
	}

	return v
}

// 仅用于命中即退出的纯 || 条件。走到后续语句必已检查所有项；
// 命中分支则不能使用可能被短路跳过的列。
func (f *function) guard(x ir.Expr) string {
	if b, ok := x.(*ir.Binary); ok && b.Op == "||" {
		skip := f.temp("let", f.guard(b.L))
		f.cacheFields(b.R, skip)

		return "(" + skip + " || " + f.rowExpr(b.R, nil) + ")"
	}

	return f.scalar(x)
}

func (f *function) cacheFields(node ir.Expr, skip string) {
	switch x := node.(type) {
	case *ir.Field:
		i := fieldSlot(x)

		if f.columns == nil {
			f.columns = map[int]string{}
		}

		if f.columns[i] == "" {
			op := "row_int"
			if f.snapshot {
				op = "pick"
			}

			load := f.primitive(op, f.rows, f.index, f.key(x.Name), num(i))
			if skip == "" {
				f.columns[i] = f.temp("let", load)
			} else {
				v := f.temp("var", "0")
				f.line("if !" + skip + " { " + v + " = " + load + " }")
				f.columns[i] = v
			}
		}
	case *ir.Unary:
		f.cacheFields(x.X, skip)
	case *ir.Binary:
		f.cacheFields(x.L, skip)

		if x.Op != "&&" && x.Op != "||" {
			f.cacheFields(x.R, skip)
		}
	}
}

// if 表达式降级为 true / _ 两臂。两侧只生成表达式，不提前读取未选中的字段。
func (f *function) rawInt(x ir.Expr) string {
	m, ok := x.(*ir.Match)
	if !ok {
		return f.scalar(x)
	}

	if len(m.Arms) != 2 || m.Kind != ir.MatchLiteral {
		return ""
	}

	lit, ok := m.Arms[0].Pat.(*ir.LitPat)
	if !ok {
		return ""
	}

	c, ok := lit.Val.(*ir.Const)
	if !ok || c.Kind != ir.KBool || !c.B {
		return ""
	}

	if _, ok := m.Arms[1].Pat.(*ir.WildPat); !ok {
		return ""
	}

	a, b := f.rowExpr(m.Arms[0].Body, nil), f.rowExpr(m.Arms[1].Body, nil)
	if a == "" || b == "" {
		return ""
	}

	cond := f.scalar(m.Scrut)
	if cond == "" {
		return ""
	}

	v := f.temp("var", "0")
	f.line("if " + cond + " { " + v + " = " + a + " } else { " + v + " = " + b + " }")

	return v
}

func (f *function) integer(x ir.Expr) string {
	if v := f.rawInt(x); v != "" {
		return v
	}

	return f.call("number", f.expr(x))
}

func (f *function) assignScalar(s *ir.Assign, x *ir.LocalGet) bool {
	if dst := f.ints[x.Local]; dst != "" {
		switch string(s.Op) {
		case "=":
			f.line(dst + " = " + f.integer(s.Val))
		case "+=", "-=", "*=":
			f.line(dst + " = " + dst + " " + string(s.Op[:1]) + " " + f.integer(s.Val))
		default:
			old := f.call("integer", dst)
			rhs := f.call(ops[ir.Op(strings.TrimSuffix(string(s.Op), "="))], old, f.expr(s.Val))
			f.line(dst + " = " + f.call("number", rhs))
		}

		return true
	}

	if f.borrowed != nil && s.Op == "+=" && x.Typ().Kind == types.KInt && s.Val.Typ().Kind == types.KInt {
		if rhs := f.rowExpr(s.Val, nil); rhs != "" {
			f.line(f.primitive("accumulate", f.slot(x.Local), rhs))
			return true
		}
	}

	return false
}

func (f *function) storeScalar(s *ir.Assign, x *ir.Field, idx *ir.Index, rows string) bool {
	// 纯下标和无副作用、无错误的标量 RHS 可以共用 row_set 的边界检查。
	if s.Op != "=" || x.Typ().Kind != types.KInt || f.borrowed != nil {
		return false
	}

	i := f.rowExpr(idx.Idx, nil)
	if i == "" {
		return false
	}

	v := f.rawInt(s.Val)
	if v == "" {
		return false
	}

	f.line(f.primitive("row_set", rows, i, f.key(x.Name), num(fieldSlot(x)), f.call("integer", v)))

	return true
}

func (f *function) assign(s *ir.Assign) {
	var base []string

	read, write := "get", "set"

	switch x := s.Target.(type) {
	case *ir.LocalGet:
		if f.assignScalar(s, x) {
			return
		}

		base = []string{f.slot(x.Local)}
		read, write = "read", "store"
	case *ir.Index:
		base = []string{f.expr(x.Obj), f.expr(x.Idx)}
	case *ir.Field:
		if idx, ok := x.Obj.(*ir.Index); ok && idx.Obj.Typ().Kind == types.KSlice && readOnly(s.Val) && fieldSlot(x) >= 0 {
			rows := f.expr(idx.Obj)
			if f.storeScalar(s, x, idx, rows) {
				return
			}

			base = []string{rows, f.call("row_index", rows, f.expr(idx.Idx)), f.key(x.Name), num(fieldSlot(x))}
			read, write = "row_field", "row_set"

			break
		}

		base = []string{f.expr(x.Obj), f.key(x.Name)}
	default:
		panic("invalid assignment")
	}

	old := ""
	if s.Op != "=" {
		old = f.call(read, base...)
	}

	rhs := f.expr(s.Val)
	if old != "" {
		op := ops[ir.Op(strings.TrimSuffix(string(s.Op), "="))]
		if s.Op == "+=" {
			op = "extend"
		}

		rhs = f.call(op, old, rhs)
	}

	f.line(f.primitive(write, append(base, rhs)...))
}

func (f *function) expr(node ir.Expr) string {
	switch x := node.(type) {
	case *ir.Const:
		return f.constant(x)
	case *ir.LocalGet:
		if v := f.ints[x.Local]; v != "" {
			return f.call("integer", v)
		}

		if x.Local == f.borrowed {
			return f.call("at", f.rows, f.index)
		}

		if value, ok := f.cells[x.Local]; ok && f.unboxed(x.Local) {
			return value
		}

		return f.call("read", f.slot(x.Local))
	case *ir.Ctor, *ir.Try, *ir.Match:
		return f.variant(node)
	case *ir.Call:
		return f.invoke(x, false)
	case *ir.FnGet:
		id := f.id(x.Sym)
		f.indirect[id] = x.Sym.Arity

		return f.call("closure", num(id), "0", num(x.Sym.Arity))
	case *ir.FnLit:
		id := f.next
		f.next++
		captures := slices.Collect(maps.Keys(f.cells))
		slices.SortFunc(captures, func(a, b *ir.Local) int { return strings.Compare(f.cells[a], f.cells[b]) })
		f.emit(id, x.Params, captures, x.Body)

		env := f.call("list")
		for _, l := range captures {
			f.line(f.primitive("append", env, f.cells[l]))
		}

		f.indirect[id] = len(x.Params)

		return f.call("closure", num(id), env, num(len(x.Params)))
	}

	return f.operation(node)
}

func (f *function) pattern(pat ir.Pat, v string) int {
	switch p := pat.(type) {
	case *ir.WildPat:
		return 0
	case *ir.BindPat:
		f.bind(p.Local, v)
		return 0
	case *ir.LitPat:
		f.line("if " + f.call("eq", v, f.expr(p.Val)) + " == 2 {")
		return 1
	case *ir.CtorPat:
		f.line("if " + f.call("tag", v, f.key(p.Sym.Name)) + " != 0 {")

		n := 1
		for i, s := range p.Subs {
			n += f.pattern(s, f.call("at", v, num(i)))
		}

		return n
	}

	panic("invalid pattern")
}

func (f *function) invoke(x *ir.Call, transit bool) string {
	if x.Builtin != "" {
		if x.Builtin == "push" && len(x.Args) == 2 {
			return f.temp("let", f.appendRow(f.expr(x.Args[0]), x.Args[1]))
		}

		if x.Builtin == "len" {
			return f.call("length", f.expr(x.Args[0]))
		}

		args := f.args(x.Args, false)
		if x.Builtin == "recv" {
			f.primitive("b_recv", args)
			return f.temp("let", "receive("+args+")")
		}

		return f.call("b_"+x.Builtin, args)
	}

	var name string

	args := "0"

	switch {
	case x.Callee != nil:
		args = f.expr(x.Callee)
		f.calls[len(x.Args)] = true
		name = "apply" + num(len(x.Args))
	case x.Method != nil:
		name = "f" + num(f.id(x.Method))
		args += ", " + f.call("copy", f.expr(x.Recv))
	default:
		name = "f" + num(f.id(x.Fn))

		if transit {
			args = "-1"
		}
	}

	var arguments strings.Builder

	for _, a := range x.Args {
		arg := f.expr(a)
		if !directType(a.Typ()) {
			arg = f.call("copy", arg)
		}

		arguments.WriteString(", " + arg)
	}

	args += arguments.String()

	return f.temp("let", name+"("+args+")")
}

func fieldSlot(x *ir.Field) int {
	if t := x.Obj.Typ(); t.Kind == types.KStruct && t.Sym != nil {
		return slices.Index(t.Sym.Fields, x.Name)
	}

	return -1
}

func (f *function) fieldValue(x *ir.Field) string {
	if i := fieldSlot(x); i >= 0 {
		if local, ok := x.Obj.(*ir.LocalGet); ok && local.Local == f.borrowed {
			if v := f.columns[i]; v != "" {
				return f.call("integer", v)
			}

			return f.call("row_field", f.rows, f.index, f.key(x.Name), num(i))
		}

		if idx, ok := x.Obj.(*ir.Index); ok && idx.Obj.Typ().Kind == types.KSlice {
			rows := f.expr(idx.Obj)
			pos := f.call("row_index", rows, f.expr(idx.Idx))

			return f.call("row_field", rows, pos, f.key(x.Name), num(i))
		}

		return f.call("field", f.expr(x.Obj), f.key(x.Name), num(i))
	}

	return f.call("get", f.expr(x.Obj), f.key(x.Name))
}

func (f *function) collection(node ir.Expr) string {
	switch x := node.(type) {
	case *ir.Range:
		return f.call("range", f.expr(x.Lo), f.expr(x.Hi))
	case *ir.Slice:
		return f.call("slice", f.expr(x.Obj), f.expr(x.Lo), f.expr(x.Hi))
	case *ir.Index:
		return f.call("get", f.expr(x.Obj), f.expr(x.Idx))
	case *ir.Field:
		return f.fieldValue(x)
	case *ir.SliceLit:
		dst := f.call("list")
		for _, elem := range x.Elems {
			f.line(f.appendRow(dst, elem))
		}

		return dst
	case *ir.MapLit:
		r := f.call("map")
		for i, k := range x.Keys {
			f.line(f.primitive("set", r, f.expr(k), f.expr(x.Vals[i])))
		}

		return r
	case *ir.StructLit:
		r := f.call("record", f.key(x.Struct.Name))
		for _, field := range x.Fields {
			f.line(f.primitive("set", r, f.key(field.Name), f.expr(field.Val)))
		}

		return r
	}

	panic(fmt.Sprintf("invalid collection %T", node))
}

func (f *function) operation(node ir.Expr) string {
	switch x := node.(type) {
	case *ir.Unary:
		if x.Op == "&" {
			local, ok := x.X.(*ir.LocalGet)
			if !ok {
				panic("expected local reference")
			}

			return f.call("ref", f.slot(local.Local))
		}

		if x.Op == "!" {
			return f.call("not", f.expr(x.X))
		}

		return f.call("neg", f.expr(x.X))
	case *ir.Binary:
		// 进入通用值接口时只编码运算结果，不逐个编码原始操作数。
		if len(f.ints) > 0 && x.Typ().Kind == types.KInt {
			if v := f.rowExpr(x, nil); v != "" {
				return f.call("integer", v)
			}
		}

		left := f.expr(x.L)
		if x.Op == "&&" || x.Op == "||" {
			result := f.temp("var", left)

			skip := "1"
			if x.Op == "||" {
				skip = "2"
			}

			f.line("if " + left + " != " + skip + " {")
			f.line(result + " = " + f.expr(x.R))
			f.line("}")

			return result
		}

		return f.call(ops[x.Op], left, f.expr(x.R))
	default:
		return f.collection(node)
	}
}

// 只有记录需要递归值拷贝；未知或泛型类型继续走运行时检查。
func (f *function) copied(x ir.Expr) string {
	v := f.expr(x)
	if directType(x.Typ()) || x.Typ().Kind == types.KResult {
		return v
	}

	return f.call("copy", v)
}

// 直接调用的 env=-1 表示调用者立即消费 Result[int,E]。负槽是 Ok 的
// 小整数载荷；宽整数、Err、间接调用和逃逸值保留完整 Variant。
func transitCall(x ir.Expr) (*ir.Call, bool) {
	c, ok := x.(*ir.Call)
	return c, ok && c.Fn != nil && c.Callee == nil && c.Method == nil && c.Builtin == "" && types.ResultOk(c.Typ()).Kind == types.KInt
}

func identityOK(m *ir.Match) bool {
	if len(m.Arms) == 0 {
		return false
	}

	a := m.Arms[0]

	p, ok := a.Pat.(*ir.CtorPat)
	if !ok || p.Sym.Name != "Ok" || len(p.Subs) != 1 {
		return false
	}

	b, ok := p.Subs[0].(*ir.BindPat)
	v, isLocal := a.Body.(*ir.LocalGet)

	return ok && isLocal && b.Local == v.Local
}

func (f *function) variant(node ir.Expr) string {
	switch x := node.(type) {
	case *ir.Ctor:
		tag := f.key(x.Sym.Name)
		if len(x.Args) > 2 {
			return f.call("variant", tag, f.args(x.Args, false))
		}

		args := []string{tag}
		for _, a := range x.Args {
			args = append(args, f.copied(a))
		}

		if len(x.Args) == 1 && x.Typ().Kind == types.KResult {
			return f.call("result", args...)
		}

		return f.call("variant"+num(len(x.Args)), args...)
	case *ir.Try:
		var v, out string
		if call, ok := transitCall(x.X); ok {
			v = f.invoke(call, true)
			out = f.temp("var", v)
			f.line("if " + v + " >= 0 {")
		} else {
			v = f.expr(x.X)
		}

		ok := f.call("tag", v, f.key("Ok"))
		f.line("if " + ok + " == 0 { return " + f.primitive("release", "frame", v) + " }")

		payload := f.call("at", v, "0")
		if out == "" {
			return payload
		}

		f.line(out + " = " + payload + "\n}")

		return out
	case *ir.Match:
		var v, result, done string
		if c, ok := transitCall(x.Scrut); ok && identityOK(x) {
			v = f.invoke(c, true)
			result = f.temp("var", v)
			done = f.temp("var", v+" < 0")
		} else {
			v = f.expr(x.Scrut)
			result = f.temp("var", "0")
			done = f.temp("var", "false")
		}

		for _, a := range x.Arms {
			saved := maps.Clone(f.cells)
			f.line("if !" + done + " {")
			depth := f.pattern(a.Pat, v)
			f.line(result + " = " + f.expr(a.Body))
			f.line(done + " = true")
			f.line(strings.Repeat("}\n", depth+1))
			f.cells = saved
		}

		f.line("assert(" + done + ", \"no matching arm\")")

		return result
	}

	panic(fmt.Sprintf("invalid variant %T", node))
}

func (f *function) rowShape(t *types.Type) string {
	name := f.key(t.Sym.Name)

	var keys []string
	for _, field := range t.Sym.Fields {
		keys = append(keys, f.key(field))
	}

	f.shapes[name] = keys

	return "row" + name
}

func (f *function) scanGuards(body []ir.Stmt, cols map[int]string) ([]string, bool) {
	var guards []string

	for _, stmt := range body {
		guard, ok := stmt.(*ir.If)
		if !ok || len(guard.Then) != 1 || len(guard.Else) != 0 {
			return nil, false
		}

		switch guard.Then[0].(type) {
		case *ir.Return, *ir.Break, *ir.Continue:
		default:
			return nil, false
		}

		cond := f.rowExpr(guard.Cond, cols)
		if cond == "" {
			return nil, false
		}

		guards = append(guards, cond)
	}

	return guards, true
}

func scanAdd(stmt ir.Stmt) (*ir.Assign, *ir.LocalGet, bool) {
	add, ok := stmt.(*ir.Assign)
	if !ok || add.Op != "+=" || add.Val.Typ().Kind != types.KInt {
		return nil, nil, false
	}

	dst, ok := add.Target.(*ir.LocalGet)
	if !ok || dst.Typ().Kind != types.KInt {
		return nil, nil, false
	}

	return add, dst, true
}

// 仅处理零个或多个纯守卫加一次整数累加。遇到首个跳转留在当前行，
// 先写回已完成的前缀，再由常规循环执行原跳转及其可能有副作用的返回值。
func (f *function) scanPrefix(s *ir.ForIn, rows, index, count string) {
	t := s.Var.Typ
	if t == nil || t.Kind != types.KStruct || t.Sym == nil || len(t.Sym.Fields) > 4096 || len(s.Body) == 0 {
		return
	}

	last := len(s.Body) - 1

	add, dst, ok := scanAdd(s.Body[last])
	if !ok {
		return
	}

	f.borrowed, f.index = s.Var, index
	defer func() { f.borrowed = nil }()

	cols := make(map[int]string)

	rhs := f.rowExpr(add.Val, cols)
	if rhs == "" {
		return
	}

	guards, ok := f.scanGuards(s.Body[:last], cols)
	if !ok {
		return
	}

	if len(cols) == 0 {
		return
	}

	f.line("if " + f.primitive("scan_begin", rows, f.rowShape(t), count, num(len(t.Sym.Fields))) + " != 0 {")

	delta := f.fold(s.Body[:last], add.Val, cols)
	if delta == "" {
		delta = f.scalarScan(cols, guards, rhs)
	}

	f.line(index + " = " + f.primitive("scan_done"))

	if v := f.ints[dst.Local]; v != "" {
		f.line(v + " += " + delta)
	} else {
		f.line("if " + index + " != 0 { " + f.primitive("accumulate", f.slot(dst.Local), delta) + " }")
	}

	f.line("}")
}

func (f *function) scalarScan(cols map[int]string, guards []string, rhs string) string {
	delta := f.temp("var", "0")
	f.line("while " + f.primitive("scan_more") + " != 0 {")

	for _, slot := range slices.Sorted(maps.Keys(cols)) {
		f.line("let " + cols[slot] + " = " + f.primitive("scan_load", num(slot)))
	}

	for _, cond := range guards {
		f.line("if " + cond + " { break }")
	}

	f.line(delta + " += " + rhs)
	f.line(f.primitive("scan_step"))
	f.line("}")

	return delta
}

// scanPrefix 已证明参与的字段全部来自同一只读行。只把简单比较和乘加
// 组成无调用循环，不支持的表达式保留原有标量扫描。
func foldSlot(x ir.Expr) int {
	if field, ok := x.(*ir.Field); ok {
		return fieldSlot(field)
	}

	return -1
}

func (f *function) foldGuard(x ir.Expr, checks *[]string) bool {
	b, ok := x.(*ir.Binary)
	if !ok {
		return false
	}

	if b.Op == "||" {
		return f.foldGuard(b.L, checks) && f.foldGuard(b.R, checks)
	}

	pred := map[ir.Op]string{"<": "slt", ">": "sgt", "<=": "sle", ">=": "sge", "==": "eq", "!=": "ne"}[b.Op]

	a := foldSlot(b.L)
	if pred == "" || a < 0 {
		return false
	}

	name := "fold_" + pred
	if c, ok := b.R.(*ir.Const); ok {
		*checks = append(*checks, f.primitive(name, num(a), strconv.FormatInt(c.I64, 10), "1"))
		return true
	}

	if slot := foldSlot(b.R); slot >= 0 {
		*checks = append(*checks, f.primitive(name, num(a), num(slot), "0"))
		return true
	}

	return false
}

func (f *function) fold(body []ir.Stmt, rhs ir.Expr, cols map[int]string) string {
	mul, ok := rhs.(*ir.Binary)
	if !ok || mul.Op != "*" || len(cols) > 7 {
		return ""
	}

	a, b := foldSlot(mul.L), foldSlot(mul.R)
	if a < 0 || b < 0 {
		return ""
	}

	var checks []string

	for _, stmt := range body {
		guard, ok := stmt.(*ir.If)
		if !ok || !f.foldGuard(guard.Cond, &checks) {
			return ""
		}
	}

	for _, slot := range slices.Sorted(maps.Keys(cols)) {
		f.line(f.primitive("fold_load", num(slot)))
	}

	for _, check := range checks {
		f.line(check)
	}

	return f.call("fold_madd", num(a), num(b))
}

func (f *function) scalarBinding(node ir.Expr) string {
	switch x := node.(type) {
	case *ir.Call:
		if src := f.lengthSource(x); src != "" {
			if src == f.lengthOf {
				return f.length
			}

			return f.primitive("count", src)
		}
	case *ir.LocalGet:
		if v := f.cells[x.Local]; v != "" && f.unboxed(x.Local) && x.Typ().Kind == types.KBool {
			return "(" + v + " == 2)"
		}

		return f.ints[x.Local]
	}

	return ""
}

func (f *function) scalarField(x *ir.Field, cols map[int]string) string {
	l, ok := x.Obj.(*ir.LocalGet)
	if !ok || l.Local != f.borrowed || x.Typ().Kind != types.KInt {
		return ""
	}

	slot := fieldSlot(x)
	if slot < 0 {
		return ""
	}

	if cols != nil {
		cols[slot] = f.index + "c" + num(slot)
		return cols[slot]
	}

	if v := f.columns[slot]; v != "" {
		return v
	}

	return f.primitive("row_int", f.rows, f.index, f.key(x.Name), num(slot))
}

func (f *function) scalarBinary(x *ir.Binary, cols map[int]string) string {
	switch string(x.Op) {
	case "/", "%":
		if n, ok := x.R.(*ir.Const); cols != nil || !ok || n.Kind != ir.KInt || n.I64 <= 0 {
			return ""
		}

		fallthrough
	case "+", "-", "*", "&", "|", "^", "<", ">", "<=", ">=", "==", "!=", "&&", "||":
		left, right := f.rowExpr(x.L, cols), f.rowExpr(x.R, cols)
		if left != "" && right != "" {
			return "(" + left + " " + string(x.Op) + " " + right + ")"
		}
	}

	return ""
}

// 不逃逸的行字段算术、比较直接交给标量核心。只生成表达式，不提前执行短路右侧。
func (f *function) rowExpr(node ir.Expr, cols map[int]string) string {
	switch x := node.(type) {
	case *ir.Call, *ir.LocalGet:
		if cols == nil {
			return f.scalarBinding(node)
		}
	case *ir.Const:
		if x.Kind == ir.KInt && x.I64 >= 0 {
			return strconv.FormatInt(x.I64, 10)
		}
	case *ir.Field:
		return f.scalarField(x, cols)
	case *ir.Unary:
		if x.Op == "!" {
			if val := f.rowExpr(x.X, cols); val != "" {
				return "(!" + val + ")"
			}
		}
	case *ir.Binary:
		return f.scalarBinary(x, cols)
	}

	return ""
}

func (f *function) returnValue(s *ir.Return) {
	v := "0"

	if s.Val != nil {
		if c, ok := s.Val.(*ir.Ctor); ok && c.Sym.Name == "Ok" && len(c.Args) == 1 && types.ResultOk(c.Typ()).Kind == types.KInt {
			payload := f.expr(c.Args[0])
			f.line("if env == -1 && " + payload + " < 0 { return " + f.primitive("release", "frame", payload) + " }")
			v = f.call("result", f.key("Ok"), payload)
		} else {
			v = f.copied(s.Val)
		}
	}

	f.line("return " + f.primitive("release", "frame", v))
}

func (f *function) branch(s *ir.If) (string, map[int]string) {
	if len(s.Else) == 0 && len(s.Then) == 1 {
		if _, returns := s.Then[0].(*ir.Return); returns {
			f.rememberLength(s.Cond)
		}
	}

	var cond string

	before := f.columns

	b, disjunction := s.Cond.(*ir.Binary)
	if f.borrowed != nil && disjunction && b.Op == "||" && len(s.Then) == 1 && len(s.Else) == 0 && f.rowExpr(s.Cond, nil) != "" {
		switch s.Then[0].(type) {
		case *ir.Return, *ir.Break, *ir.Continue:
			f.columns = maps.Clone(before)
			cond = f.guard(s.Cond)
		}
	}

	if cond == "" {
		cond = f.scalar(s.Cond)
		before = f.columns
	}

	if cond == "" {
		cond = f.expr(s.Cond) + " == 2"
	}

	return cond, before
}

func (f *function) exit(node ir.Stmt) bool {
	switch s := node.(type) {
	case *ir.Return:
		f.returnValue(s)
		return true
	case *ir.If:
		cond, before := f.branch(s)
		f.line("if " + cond + " {")
		after := f.columns
		f.columns = before
		left := f.block(s.Then)
		f.columns = after
		f.line("} else {")
		right := f.block(s.Else)
		f.line("}")

		if left && right {
			return true
		}
	case *ir.Break:
		f.line("break")
		return true
	case *ir.Continue:
		f.line("continue")
		return true
	}

	return false
}

func (f *function) constant(x *ir.Const) string {
	switch x.Kind {
	case ir.KStr:
		return f.call("text", fmt.Sprintf("\"%x\"", x.S))
	case ir.KFloat:
		return f.call("real", strconv.Quote(strconv.FormatFloat(x.F64, 'g', -1, 64)))
	case ir.KBool:
		if x.B {
			return "2"
		}

		return "1"
	case ir.KInt:
		// 与 values.cpp 的 make 对齐：布尔为 1/2，小整数减去 2^62。
		if x.I64 >= 0 && x.I64 < 1<<62 {
			return strconv.FormatInt(x.I64-(1<<62), 10)
		}

		return f.call("integer", strconv.FormatInt(x.I64, 10))
	}

	panic("invalid constant")
}
