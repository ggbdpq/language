"""从本地树形 IR 编码 Wasm。数组与 Result 的边界布局见 specs/wasm.md。"""
from __future__ import annotations

from ..ir import nodes as ir
from ..typesys.model import TK, Type

I32, I64 = 0x7f, 0x7e
OPS = {"+": 0x7c, "-": 0x7d, "*": 0x7e, "/": 0x7f, "%": 0x81,
       "&": 0x83, "|": 0x84, "^": 0x85, "==": 0x51, "!=": 0x52,
       "<": 0x53, ">": 0x55, "<=": 0x57, ">=": 0x59}


def leb(n: int, signed: bool = False) -> bytes:
    if not signed and n < 0:
        raise ValueError("无效的 Wasm 索引")
    out = bytearray()
    while n < (-64 if signed else 0) or n >= (64 if signed else 128):
        out.append(128 | (n & 127))
        n >>= 7
    out.append(n & 127)
    return bytes(out)


def blob(b: bytes | bytearray) -> bytes:
    return leb(len(b)) + b


def compile_wasm(prog: ir.Prog) -> bytes:
    try:
        return library(prog)
    except (ValueError, KeyError):
        if not prog.main:
            raise
    from .wasm_program import executable
    return executable(prog)


def library(prog: ir.Prog) -> bytes:
    if prog.globals or not prog.fns:
        raise ValueError("需要无全局变量的顶层函数")
    funcs = {fn.name: i for i, fn in enumerate(prog.fns)}
    records = {s.name: [f.name for f in s.fields] for s in prog.structs
               if s.fields and all(f.typ and f.typ.kind == TK.INT for f in s.fields)}
    data = bytearray()
    types, bodies, exports = bytearray(), bytearray(), bytearray()
    memory = False

    def fields(t: Type | None) -> list[str]:
        if t and t.kind == TK.SLICE:
            t = t.elem
        if t and t.kind == TK.STRUCT and t.sym and t.sym.name in records:
            return records[t.sym.name]
        raise ValueError("需要仅含 int 字段的结构体")

    def valtype(t: Type | None) -> int:
        nonlocal memory
        if t and t.kind == TK.INT:
            return I64
        if t and t.kind == TK.BOOL:
            return I32
        fields(t)
        memory = True
        return I32

    def body(fn: ir.Fn, result: bool) -> bytes:
        code = bytearray()
        slots = {v: i for i, v in enumerate(fn.params)}
        locals_: list[int] = []

        def temp(t: int) -> int:
            locals_.append(t)
            return len(fn.params) + len(locals_) - 1

        def op(byte: int, n: int) -> None:
            code.append(byte)
            code.extend(leb(n, byte in (0x41, 0x42)))

        def outside(left: ir.Expr, right: ir.Expr) -> bool:
            # (x - lo) 无符号比较。前缀可以短路，x 必须是同一局部记录的字段。
            chain = left if isinstance(left, ir.Binary) and left.op == "||" else None
            low = chain.r if chain else left
            if not (isinstance(low, ir.Binary) and low.op == "<" and isinstance(right, ir.Binary) and right.op == ">"
                    and isinstance(low.l, ir.Field) and isinstance(right.l, ir.Field) and low.l.name == right.l.name
                    and isinstance(low.l.obj, ir.LocalGet) and isinstance(right.l.obj, ir.LocalGet)
                    and low.l.obj.local is right.l.obj.local
                    and isinstance(low.r, ir.Const) and low.r.kind == ir.ConstKind.INT
                    and isinstance(right.r, ir.Const) and right.r.kind == ir.ConstKind.INT
                    and 0 <= low.r.i64 <= right.r.i64):
                return False
            if chain:
                expr(chain.l)
                code.extend((4, I32, 0x41, 1, 5))
            expr(low.l)
            op(0x42, low.r.i64)
            code.append(0x7d)
            op(0x42, right.r.i64 - low.r.i64)
            code.append(0x56)
            if chain:
                code.append(11)
            return True

        def expr(e: ir.Expr) -> None:
            if isinstance(e, ir.LocalGet):
                op(0x20, slots[e.local])
            elif isinstance(e, ir.Const) and e.kind == ir.ConstKind.INT:
                op(0x42, e.i64)
            elif isinstance(e, ir.Const) and e.kind == ir.ConstKind.BOOL:
                op(0x41, int(e.b))
            elif isinstance(e, ir.Field):
                expr(e.obj)
                code.extend((0x29, 3))
                code.extend(leb(fields(e.obj.typ).index(e.name) * 8))
            elif isinstance(e, ir.Unary) and e.op in ("!", "-"):
                if e.op == "-":
                    op(0x42, 0)
                expr(e.x)
                code.append(0x45 if e.op == "!" else 0x7d)
            elif isinstance(e, ir.Binary):
                if e.op == "||" and outside(e.l, e.r):
                    return
                expr(e.l)
                if e.op in ("&&", "||"):
                    code.extend((4, I32))
                    if e.op == "&&":
                        expr(e.r)
                        code.extend((5, 0x41, 0))
                    else:
                        code.extend((0x41, 1, 5))
                        expr(e.r)
                    code.append(11)
                else:
                    expr(e.r)
                    if e.l.typ.kind == TK.BOOL:
                        code.append({"==": 0x46, "!=": 0x47}[e.op])
                    else:
                        code.append(OPS[e.op])
            elif isinstance(e, ir.Call) and e.builtin == "len" and e.args[0].typ.kind == TK.SLICE:
                expr(e.args[0])
                code.extend((0x28, 2, 0, 0xad))
            elif isinstance(e, ir.Call) and e.fn and e.fn.name in funcs:
                for arg in e.args:
                    expr(arg)
                op(0x10, funcs[e.fn.name])
            elif isinstance(e, ir.Ctor) and result and e.sym.name == "Ok":
                expr(e.args[0])
                op(0x41, 0)
            elif isinstance(e, ir.Ctor) and result and e.sym.name == "Err":
                call = e.args[0]
                if not isinstance(call, ir.Call) or call.builtin != "err":
                    raise ValueError("需要 err(字符串常量)")
                msg = call.args[0]
                if not isinstance(msg, ir.Const) or msg.kind != ir.ConstKind.STR:
                    raise ValueError("需要错误字符串常量")
                raw = msg.s.encode()
                op(0x42, 0)
                op(0x41, 8 + len(data))
                data.extend(len(raw).to_bytes(4, "little") + raw)
            elif isinstance(e, ir.Try) and result:
                expr(e.x)
                status = temp(I32)
                op(0x22, status)
                code.extend((4, 0x40, 0x42, 0))
                op(0x20, status)
                code.extend((15, 11))
            elif isinstance(e, ir.Match) and len(e.arms) == 2:
                a, b = e.arms
                if not (isinstance(a.pat, ir.LitPat) and isinstance(a.pat.val, ir.Const)
                        and a.pat.val.kind == ir.ConstKind.BOOL and isinstance(b.pat, ir.WildPat)):
                    raise ValueError("仅支持布尔条件表达式")
                expr(e.scrut)
                if not a.pat.val.b:
                    code.append(0x45)
                code.extend((4, valtype(e.typ)))
                expr(a.body)
                code.append(5)
                expr(b.body)
                code.append(11)
            else:
                raise ValueError(f"不支持表达式 {type(e).__name__}")

        def block(stmts: list[ir.Stmt], depth: int = -1) -> None:
            for s in stmts:
                if isinstance(s, ir.Let):
                    expr(s.init)
                    slots[s.local] = temp(valtype(s.local.typ))
                    op(0x21, slots[s.local])
                elif isinstance(s, ir.Assign) and isinstance(s.target, ir.LocalGet):
                    if s.op != "=":
                        expr(s.target)
                    expr(s.val)
                    if s.op != "=":
                        code.append(OPS[s.op[:-1]])
                    op(0x21, slots[s.target.local])
                elif isinstance(s, ir.Return):
                    if s.val:
                        expr(s.val)
                    code.append(15)
                elif isinstance(s, ir.If):
                    expr(s.cond)
                    code.extend((4, 0x40))
                    block(s.then, depth + 1)
                    code.append(5)
                    block(s.els, depth + 1)
                    code.append(11)
                elif isinstance(s, ir.ForIn) and s.iter.typ.kind == TK.SLICE:
                    row, left = temp(I32), temp(I32)
                    slots[s.var] = row
                    expr(s.iter)
                    op(0x22, row)
                    code.extend((0x28, 2, 0))
                    op(0x21, left)
                    op(0x20, row)
                    code.extend((0x41, 8, 0x6a))
                    op(0x21, row)
                    code.extend((2, 0x40))
                    op(0x20, left)
                    code.extend((0x45, 13, 0, 3, 0x40, 2, 0x40))
                    block(s.body, 0)
                    code.append(11)
                    op(0x20, row)
                    op(0x41, 8 * len(fields(s.iter.typ)))
                    code.append(0x6a)
                    op(0x21, row)
                    op(0x20, left)
                    code.extend((0x41, 1, 0x6b))
                    op(0x22, left)
                    code.extend((13, 0, 11, 11))
                elif isinstance(s, (ir.Break, ir.Continue)) and depth >= 0:
                    op(12, depth + (2 if isinstance(s, ir.Break) else 0))
                else:
                    raise ValueError(f"不支持语句 {type(s).__name__}")

        for i, param in enumerate(fn.params):
            if param.typ and param.typ.kind == TK.BOOL:
                op(0x20, i)
                code.extend((0x45, 0x45))
                op(0x21, i)
        block(fn.body)
        if fn.ret:
            code.append(0)
        code.append(11)
        return leb(len(locals_)) + b"".join(bytes((1, t)) for t in locals_) + code

    for i, fn in enumerate(prog.fns):
        if fn.recv or fn.type_params or fn.extern:
            raise ValueError(f"需要非泛型的顶层函数 {fn.name}")
        result = bool(fn.ret and fn.ret.kind == TK.RESULT and fn.ret.params[0].kind == TK.INT
                      and fn.ret.ret and fn.ret.ret.kind == TK.ERROR)
        memory |= result
        types.append(0x60)
        types.extend(blob(bytes(valtype(p.typ) for p in fn.params)))
        types.extend(bytes((2, I64, I32)) if result else bytes((1, valtype(fn.ret))) if fn.ret else bytes((0,)))
        bodies.extend(blob(body(fn, result)))
        exports.extend(blob(fn.name.encode()) + bytes((0,)) + leb(i))

    if len(data) > 65528 or (memory and "memory" in funcs):
        raise ValueError("Wasm 常量越界或 memory 导出冲突")
    count = leb(len(prog.fns))
    module = bytearray(b"\0asm\1\0\0\0")

    def section(tag: int, payload: bytes) -> None:
        module.append(tag)
        module.extend(blob(payload))

    section(1, count + types)
    section(3, count + b"".join(leb(i) for i in range(len(prog.fns))))
    if memory:
        section(5, bytes((1, 0, 2)))
        exports.extend(blob(b"memory") + bytes((2, 0)))
    section(7, leb(len(prog.fns) + int(memory)) + exports)
    section(10, count + bodies)
    if data:
        section(11, bytes((1, 0, 0x41, 8, 11)) + blob(data))
    return bytes(module)
