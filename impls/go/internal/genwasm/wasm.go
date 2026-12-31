// Package genwasm 将 Core IR 编码为独立函数库或带运行时接口的可执行模块。
package genwasm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"lang-go/internal/ir"
	"lang-go/internal/semantic"
	"lang-go/internal/types"
)

const (
	i32    = 0x7f
	i64    = 0x7e
	f64    = 0x7c
	void   = 0x40
	block  = 0x02
	loop   = 0x03
	ifOp   = 0x04
	elseOp = 0x05
	end    = 0x0b
	br     = 0x0c
	brIf   = 0x0d
	eqz    = 0x50 // i64.eqz
	add    = 0x7c
	sub    = 0x7d
	mul    = 0x7e
)

// Wasm 中长度与索引用无符号 LEB128，整数常量用有符号 LEB128。
type code []byte

func (c *code) emit(b ...byte) { *c = append(*c, b...) }
func (c *code) index(n int) {
	// n 只取自长度、槽号或非负的分支深度。
	*c = binary.AppendUvarint(*c, uint64(n)) //nolint:gosec // 内部索引不接受外部整数。
}
func (c *code) blob(b []byte) { c.index(len(b)); c.emit(b...) }
func (c *code) get(slot int)  { c.emit(0x20); c.index(slot) }
func (c *code) set(slot int)  { c.emit(0x21); c.index(slot) }

func (c *code) integer(n int64) { c.signedConst(0x42, n) }

func (c *code) signedConst(op byte, n int64) {
	c.emit(op)

	for n < -64 || n > 63 {
		c.emit(byte(n&127) | 128)
		n >>= 7
	}

	c.emit(byte(n & 127))
}

// Compile 输入须通过 pipeline 的语义检查。关闭优化仍须通过相同的安全检查。
func Compile(p *ir.Prog, optimize bool) ([]byte, error) {
	data, err := library(p, optimize)
	if err != nil && p.Main != nil {
		return executable(p)
	}

	return data, err
}

func library(p *ir.Prog, optimize bool) ([]byte, error) {
	if len(p.Globals) != 0 {
		return nil, errors.New("不支持全局绑定，请改用参数")
	}

	if len(p.Fns) == 0 {
		return nil, errors.New("至少需要一个可导出的函数")
	}

	ids := make(map[*semantic.Symbol]int, len(p.Fns))
	for i, fn := range p.Fns {
		if fn.Extern || fn.Recv != nil || len(fn.TypeParams) != 0 || fn.Sym == nil {
			return nil, fmt.Errorf("%s: 仅支持非泛型顶层函数，不能调用外部代码", fn.Name)
		}

		ids[fn.Sym] = i
	}

	layout := memoryLayout{records: make(map[string][]ir.FieldDecl)}
	for _, s := range p.Structs {
		layout.records[s.Name] = s.Fields
	}

	var signatures, functions, exports, bodies code
	for _, section := range []*code{&signatures, &functions, &bodies} {
		section.index(len(p.Fns))
	}

	for i, fn := range p.Fns {
		f := function{
			layout: &layout, fn: fn, ids: ids, slots: map[*ir.Local]int{}, known: nonzero{}, optimize: optimize,
		}

		f.signature(&signatures)
		functions.index(i)
		exports.blob([]byte(fn.Name))
		exports.emit(0) // 外部类型为函数
		exports.index(i)

		body := f.body()
		if f.err != nil {
			return nil, fmt.Errorf("%s（函数声明第 %d 行）: %w", fn.Name, fn.Sym.Line, f.err)
		}

		bodies.blob(body)
	}

	return layout.module(p, signatures, functions, exports, bodies)
}

func (f *function) signature(sig *code) {
	sig.emit(0x60)
	sig.index(len(f.fn.Params))

	for j, param := range f.fn.Params {
		sig.emit(f.valueType(param.Typ))
		f.slots[param] = j
	}

	switch {
	case f.fn.Ret == nil:
		sig.emit(0)
	case isResult(f.fn.Ret):
		sig.emit(2, i64, i32)

		f.layout.used = true
	default:
		sig.emit(1, f.valueType(f.fn.Ret))
	}
}

func (layout *memoryLayout) module(p *ir.Prog, signatures, functions, exports, bodies code) ([]byte, error) {
	module := code{0, 'a', 's', 'm', 1, 0, 0, 0}
	module.emit(1)
	module.blob(signatures)
	module.emit(3)
	module.blob(functions)

	exportCount := len(p.Fns)
	if layout.used {
		for _, fn := range p.Fns {
			if fn.Name == "memory" {
				return nil, errors.New("复合值模块保留 memory 导出名")
			}
		}

		module.emit(5, 3, 1, 0, 2)
		exports.blob([]byte("memory"))
		exports.emit(2, 0)

		exportCount++
	}

	var table code
	table.index(exportCount)
	module.emit(7)
	module.blob(append(table, exports...))
	module.emit(10)
	module.blob(bodies)

	if len(layout.data) != 0 {
		segment := code{1, 0, 0x41, 8, end}
		segment.blob(layout.data)
		module.emit(11)
		module.blob(segment)
	}

	return module, nil
}

type function struct {
	code
	layout   *memoryLayout
	fn       *ir.Fn
	ids      map[*semantic.Symbol]int
	slots    map[*ir.Local]int
	locals   []byte
	known    nonzero
	optimize bool
	err      error
}

func (f *function) fail(format string, args ...any) {
	if f.err == nil {
		f.err = fmt.Errorf(format, args...)
	}
}

var valueTypes = map[types.Kind]byte{types.KInt: i64, types.KBool: i32, types.KFloat: f64}

func (f *function) valueType(t *types.Type) byte {
	if t.Kind == types.KSlice || t.Kind == types.KStruct {
		if _, ok := f.layout.fields(t); ok {
			f.layout.used = true
			return i32
		}
	}

	typ, ok := valueTypes[t.Kind]
	if !ok {
		f.fail("不支持类型 %s", t)
	}

	return typ
}

func (f *function) temp(t byte) int {
	f.locals = append(f.locals, t)
	return len(f.fn.Params) + len(f.locals) - 1
}

func (f *function) slot(v *ir.Local) int {
	id, ok := f.slots[v]
	if !ok {
		f.fail("无法解析局部变量 %s", v.Name)
	}

	return id
}

func (f *function) body() code {
	// 宿主可以传入任意 i32。入口将布尔值规范化，保证相等比较的语义。
	for i, p := range f.fn.Params {
		if p.Typ.Kind == types.KBool {
			f.get(i)
			f.emit(0x45, 0x45)
			f.set(i)
		}
	}

	stops := f.stmts(f.fn.Body, -1)
	if f.fn.Ret != nil {
		if !stops {
			f.fail("存在未返回 %s 的路径", f.fn.Ret)
		}
		// 两支都 return 的 if 在 Wasm 验证器中仍有一个结构化出口。
		f.emit(0x00)
	}

	f.emit(end)

	var body code
	body.index(len(f.locals))

	for _, t := range f.locals {
		body.emit(1, t)
	}

	body.emit(f.code...)

	return body
}
