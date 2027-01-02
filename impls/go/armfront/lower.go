// Package armfront 将检查后的 IR 降到自举核心；不解释用户代码。
// 与 native/lower.py 共用 values.cpp ABI，捕获 cell，参数按值快照。
package armfront

import (
	"errors"
	"fmt"
	"lang-go/internal/ir"
	"lang-go/internal/load"
	"lang-go/internal/pipeline"
	"lang-go/internal/semantic"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type module struct {
	ids             map[*semantic.Symbol]int
	globals         map[string]string
	primitives      map[string]string
	indirect, tasks map[int]int
	calls           map[int]bool
	next            int
	code            strings.Builder
}
type function struct {
	*module
	lines strings.Builder
	cells map[*ir.Local]string
	seq   int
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
			f.cells[p] = f.call("parameter", a)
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

	return func() []byte { return lower(p) }, nil
}

func lower(p *ir.Prog) []byte {
	m := &module{ids: map[*semantic.Symbol]int{}, globals: map[string]string{}, primitives: map[string]string{}, calls: map[int]bool{}, tasks: map[int]int{}, indirect: map[int]int{}, next: len(p.Fns)}
	for i, fn := range p.Fns {
		m.ids[fn.Sym] = i
	}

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

	fmt.Fprintf(&m.code, "fn main() {\n%sf%d(0)\n}\n", entry.lines.String(), m.id(p.Main.Sym))
	m.dispatch()

	var out strings.Builder
	for _, name := range slices.Sorted(maps.Keys(m.primitives)) {
		fmt.Fprintf(&out, "extern fn v_%s(%s): int\n", name, m.primitives[name])
	}

	for i := range p.Globals {
		fmt.Fprintf(&out, "var g%d = 0\n", i)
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
func (f *function) text(s string) string { return f.call("text", fmt.Sprintf("\"%x\"", s)) }
func (f *function) bind(l *ir.Local, v string) {
	if l.Name != "_" {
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

func (f *function) block(stmts []ir.Stmt) bool {
	saved := maps.Clone(f.cells)
	defer func() { f.cells = saved }()

	for _, node := range stmts {
		switch s := node.(type) {
		case *ir.Let:
			f.bind(s.Local, f.expr(s.Init))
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
			f.line("if " + f.call("truth", f.expr(s.Cond)) + " == 0 { break }")
			f.block(s.Body)
			f.line("}")
		case *ir.ForIn:
			it := f.call("iter", f.expr(s.Iter))
			mark := f.call("mark")
			f.line("while true {")
			f.line(f.primitive("reclaim", mark))
			item := f.call("next", it)
			f.line("if " + item + " == 0 { break }")
			f.bind(s.Var, item)
			f.block(s.Body)
			delete(f.cells, s.Var)
			f.line("}")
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

func (f *function) assign(s *ir.Assign) {
	var base []string

	read, write := "get", "set"

	switch x := s.Target.(type) {
	case *ir.LocalGet:
		base = []string{f.slot(x.Local)}
		read, write = "read", "store"
	case *ir.Index:
		base = []string{f.expr(x.Obj), f.expr(x.Idx)}
	case *ir.Field:
		base = []string{f.expr(x.Obj), f.text(x.Name)}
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
		return f.call("read", f.slot(x.Local))
	case *ir.Ctor, *ir.Try, *ir.Match:
		return f.variant(node)
	case *ir.Call:
		return f.invoke(x)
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
		f.line("if " + f.call("truth", f.call("eq", v, f.expr(p.Val))) + " != 0 {")
		return 1
	case *ir.CtorPat:
		f.line("if " + f.call("tag", v, f.text(p.Sym.Name)) + " != 0 {")

		n := 1
		for i, s := range p.Subs {
			n += f.pattern(s, f.call("at", v, num(i)))
		}

		return n
	}

	panic("invalid pattern")
}

func (f *function) invoke(x *ir.Call) string {
	if x.Builtin != "" {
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
	}

	var arguments strings.Builder
	for _, a := range x.Args {
		arguments.WriteString(", " + f.call("copy", f.expr(a)))
	}

	args += arguments.String()

	return f.temp("let", name+"("+args+")")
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
		return f.call("get", f.expr(x.Obj), f.text(x.Name))
	case *ir.SliceLit:
		return f.args(x.Elems, false)
	case *ir.MapLit:
		r := f.call("map")
		for i, k := range x.Keys {
			f.line(f.primitive("set", r, f.expr(k), f.expr(x.Vals[i])))
		}

		return r
	case *ir.StructLit:
		r := f.call("record", f.text(x.Struct.Name))
		for _, field := range x.Fields {
			f.line(f.primitive("set", r, f.text(field.Name), f.expr(field.Val)))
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
		left := f.expr(x.L)
		if x.Op == "&&" || x.Op == "||" {
			result := f.temp("var", left)

			skip := "0"
			if x.Op == "||" {
				skip = "1"
			}

			f.line("if " + f.call("truth", left) + " != " + skip + " {")
			f.line(result + " = " + f.expr(x.R))
			f.line("}")

			return result
		}

		return f.call(ops[x.Op], left, f.expr(x.R))
	default:
		return f.collection(node)
	}
}

func (f *function) variant(node ir.Expr) string {
	switch x := node.(type) {
	case *ir.Ctor:
		tag := f.text(x.Sym.Name)
		if len(x.Args) > 2 {
			return f.call("variant", tag, f.args(x.Args, false))
		}

		args := []string{tag}
		for _, a := range x.Args {
			args = append(args, f.call("copy", f.expr(a)))
		}

		return f.call("variant"+num(len(x.Args)), args...)
	case *ir.Try:
		v := f.expr(x.X)
		ok := f.call("tag", v, f.text("Ok"))
		f.line("if " + ok + " == 0 { return " + f.primitive("release", "frame", v) + " }")

		return f.call("at", v, "0")
	case *ir.Match:
		v := f.expr(x.Scrut)
		result := f.temp("var", "0")

		done := f.temp("var", "false")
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

func (f *function) exit(node ir.Stmt) bool {
	switch s := node.(type) {
	case *ir.Return:
		v := "0"
		if s.Val != nil {
			v = f.call("copy", f.expr(s.Val))
		}

		f.line("return " + f.primitive("release", "frame", v))

		return true
	case *ir.If:
		f.line("if " + f.call("truth", f.expr(s.Cond)) + " != 0 {")
		left := f.block(s.Then)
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
		return f.text(x.S)
	case ir.KFloat:
		return f.call("real", strconv.Quote(strconv.FormatFloat(x.F64, 'g', -1, 64)))
	case ir.KBool:
		if x.B {
			return f.call("boolean", "1")
		}

		return f.call("boolean", "0")
	case ir.KInt:
		return f.call("integer", strconv.FormatInt(x.I64, 10))
	}

	panic("invalid constant")
}
