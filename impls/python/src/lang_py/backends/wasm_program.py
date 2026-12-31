"""可执行 Core IR 直接生成 Wasm。值与帧由 lang_rt 维护，控制流由用户模块执行。"""

from ..ir import nodes as ir
from ..typesys.model import TK
from .wasm import OPS, leb, blob

ABI = "0reset 0list 0dict 1reference 1float 1text 1get 1arg 1closure 1leave 1iter 1advance 1current 1failed 1scope 1unscope 2define 2assign 2append 2at 2field 2variant 2tag 2payload 2range 2unary 2builtin 2enter 2method 3put 3binary 3slice 0mark 1reclaim 1array 2sum 2param 1snapshot 1enter0 2enter1 3enter2 2method1 3method2 1builtin0 2builtin1 3builtin2 1variant0 2variant1 3variant2 4unbox_int 5box_int 6int_slot 2row 3member 3slot 2project 2host 2spawn 1pending 0resume".split()
IDS = {entry[1:]: i for i, entry in enumerate(ABI)}


def executable(prog: ir.Prog) -> bytes:
    code = bytearray()
    data = bytearray()
    offsets = {}
    bodies = []
    locals_count = 0

    def emit(*ops):
        code.extend(ops)

    def num(i):
        emit(0x41)
        code.extend(leb(i, True))

    def key(s):
        if s not in offsets:
            offsets[s] = len(data)
            raw = s.encode()
            data.extend(len(raw).to_bytes(4, "little") + raw)
        num(offsets[s])

    def rt(fn):
        emit(16, IDS[fn])

    def get(i):
        emit(32)
        code.extend(leb(i))

    def save():
        nonlocal locals_count
        emit(33)
        code.extend(leb(locals_count))
        locals_count += 1
        return locals_count - 1

    def invoke():
        emit(17, 0, 0)
        rt("leave")

    def seq(items):
        rt("list")
        for item in items:
            expr(item)
            rt("append")

    def arguments(kind, args):
        if len(args) > 2:
            seq(args)
            rt(kind)
            return
        for i, arg in enumerate(args):
            expr(arg)
            if i + 1 < len(args):
                rt("snapshot")
        rt(kind + str(len(args)))

    def call(e):
        if e.builtin:
            key(e.builtin)
            if e.builtin != "recv":
                arguments("builtin", e.args)
                return
            expr(e.args[0])
            ch = save()
            emit(3, 64)
            get(ch)
            rt("pending")
            emit(4, 64)
            rt("resume")
            invoke()
            emit(26, 12, 1, 11, 11)
            get(ch)
            rt("builtin1")
        elif e.method:
            key(e.method.name)
            arguments("method", [e.recv, *e.args])
            invoke()
        else:
            if e.callee:
                expr(e.callee)
            else:
                key(e.fn.name)
                rt("get")
            arguments("enter", e.args)
            invoke()

    def bind(p, n):
        if isinstance(p, ir.BindPat):
            key(p.name)
            get(n)
            rt("define")
            emit(26)
        elif isinstance(p, ir.CtorPat):
            for i, child in enumerate(p.subs):
                get(n)
                num(i)
                rt("payload")
                bind(child, save())

    def match(e):
        expr(e.scrut)
        n = save()
        for a in e.arms:
            p = a.pat
            if isinstance(p, ir.LitPat):
                key("==")
                get(n)
                expr(p.val)
                rt("binary")
                emit(65, 2, 70)
            elif isinstance(p, ir.CtorPat):
                get(n)
                key(p.sym.name)
                rt("tag")
            else:
                num(1)
            emit(4, 127)
            num(0)
            rt("scope")
            emit(26)
            bind(p, n)
            expr(a.body)
            rt("unscope")
            emit(5)
        emit(0)
        for _ in e.arms:
            emit(11)

    slots = {(s.name, f.name): i for s in prog.structs for i, f in enumerate(s.fields)}

    row_fields = {}

    def field(e, raw=False):
        if e.name in row_fields:
            get(row_fields[e.name])
            if raw:
                rt("unbox_int")
            return
        expr(e.obj)
        key(e.name)
        t = e.obj.typ
        pos = slots.get((t.sym.name, e.name)) if t and t.kind == TK.STRUCT and t.sym else None
        if pos is None:
            rt("field")
            if raw:
                rt("unbox_int")
        else:
            num(pos)
            rt("int_slot" if raw else "slot")

    # 只在整个子表达式的操作数均为 int 时直发 i64。除、余和移位保留语言检查。
    def int_op(e):
        return (isinstance(e, ir.Binary) and e.op in OPS and e.op not in ("/", "%")
                and e.l.typ and e.l.typ.kind == TK.INT and e.r.typ and e.r.typ.kind == TK.INT)

    def integer(e):
        if isinstance(e, ir.Const) and e.kind == ir.ConstKind.INT:
            emit(66)
            code.extend(leb(e.i64, True))
        elif int_op(e):
            integer(e.l)
            integer(e.r)
            emit(OPS[e.op])
        elif isinstance(e, ir.Field):
            field(e, True)
        else:
            expr(e)
            rt("unbox_int")

    def expr(e):
        if e is None:
            num(0)
        elif isinstance(e, ir.Const):
            if e.kind == ir.ConstKind.BOOL:
                num(1 + int(e.b))
            elif e.kind == ir.ConstKind.INT:
                if -(1 << 30) <= e.i64 < 1 << 30:
                    num(e.i64 - (1 << 30))
                else:
                    integer(e)
                    rt("box_int")
            elif e.kind == ir.ConstKind.FLOAT:
                key(str(e.f64))
                rt("float")
            else:
                key(e.s)
                rt("text")
        elif isinstance(e, ir.LocalGet):
            key(e.local.name)
            rt("get")
        elif isinstance(e, ir.FnGet):
            key(e.name)
            rt("get")
        elif isinstance(e, ir.FnLit):
            function(e.params, e.body)
        elif isinstance(e, ir.Call):
            call(e)
        elif isinstance(e, ir.Ctor):
            key(e.sym.name)
            arguments("variant", e.args)
        elif isinstance(e, ir.Try):
            expr(e.x)
            n = save()
            get(n)
            rt("failed")
            emit(4, 64)
            get(n)
            emit(15, 11)
            get(n)
            num(0)
            rt("payload")
        elif isinstance(e, ir.Unary) and e.op == "&" and isinstance(e.x, ir.LocalGet):
            key(e.x.local.name)
            rt("reference")
        elif isinstance(e, ir.Unary):
            key(e.op)
            expr(e.x)
            rt("unary")
        elif isinstance(e, ir.Binary):
            if int_op(e):
                integer(e)
                if OPS[e.op] < 0x60:
                    emit(65, 1, 106)
                else:
                    rt("box_int")
            elif e.op in ("&&", "||"):
                expr(e.l)
                emit(65, 2, 70)
                emit(4, 127)
                if e.op == "&&":
                    expr(e.r)
                    emit(5)
                    num(1)
                else:
                    num(2)
                    emit(5)
                    expr(e.r)
                emit(11)
            else:
                key(e.op)
                expr(e.l)
                expr(e.r)
                rt("binary")
        elif isinstance(e, ir.Match):
            match(e)
        elif isinstance(e, ir.MapLit):
            rt("dict")
            for k, v in zip(e.keys, e.vals):
                expr(k)
                expr(v)
                rt("put")
        elif isinstance(e, ir.StructLit):
            key(e.struct.name)
            num(len(e.fields))
            rt("row")
            for f in e.fields:
                key(f.name)
                expr(f.val)
                rt("member")
        elif isinstance(e, ir.SliceLit):
            seq(e.elems)
            rt("array")
        elif isinstance(e, ir.Index):
            expr(e.obj)
            expr(e.idx)
            rt("at")
        elif isinstance(e, ir.Field):
            field(e)
        elif isinstance(e, ir.Slice):
            expr(e.obj)
            expr(e.lo)
            expr(e.hi)
            rt("slice")
        elif isinstance(e, ir.Range):
            expr(e.lo)
            expr(e.hi)
            rt("range")
        else:
            raise ValueError(f"不支持 Wasm 表达式 {type(e).__name__}")

    def assign(s):
        t = s.target
        local = isinstance(t, ir.LocalGet)
        if local:
            key(t.local.name)
        elif isinstance(t, ir.Field):
            expr(t.obj)
            key(t.name)
            rt("text")
        elif isinstance(t, ir.Index):
            expr(t.obj)
            expr(t.idx)
        else:
            raise ValueError("不支持此赋值目标")
        if s.op != "=":
            k = save()
            if not local:
                obj = save()
                get(obj)
            get(k)
            key(s.op if s.op == "+=" else s.op[:-1])
            if not local:
                get(obj)
            get(k)
            rt("get" if local else "at")
        expr(s.val)
        if s.op != "=":
            rt("binary")
        rt("assign" if local else "put")

    def loop_head():
        rt("mark")
        base = save()
        emit(2, 64, 3, 64)
        get(base)
        rt("reclaim")
        emit(26)

    def project(loop):
        # 只接收当前行的整数字段。遇到别名写入、取址、遮蔽或未知调用时保留普通迭代。
        fields = {}

        def pure(e):
            if isinstance(e, ir.Field):
                if (isinstance(e.obj, ir.LocalGet) and e.obj.local.name == loop.var.name
                        and e.obj.typ.kind == TK.STRUCT
                        and e.typ.kind == TK.INT):
                    fields[e.name] = None
                    return True
                return False
            if isinstance(e, ir.LocalGet):
                return e.local.name != loop.var.name
            if isinstance(e, ir.Binary):
                return pure(e.l) and pure(e.r)
            if isinstance(e, ir.Unary):
                return e.op != "&" and pure(e.x)
            if isinstance(e, ir.Match):
                return pure(e.scrut) and all(isinstance(a.pat, (ir.WildPat, ir.LitPat)) and pure(a.body)
                                             for a in e.arms)
            if isinstance(e, ir.Ctor) or (isinstance(e, ir.Call) and e.builtin == "err"):
                return len(e.args) == 1 and pure(e.args[0])
            return isinstance(e, ir.Const)

        def safe(s):
            if isinstance(s, ir.If):
                return pure(s.cond) and all(map(safe, s.then)) and all(map(safe, s.els))
            if isinstance(s, ir.Assign):
                return isinstance(s.target, ir.LocalGet) and s.target.typ.kind == TK.INT and pure(s.val)
            if isinstance(s, ir.Let):
                return s.local.name != loop.var.name and pure(s.init)
            if isinstance(s, ir.Return):
                return pure(s.val)
            return isinstance(s, (ir.Break, ir.Continue))

        if loop.kind != ir.IterKind.SLICE or not all(map(safe, loop.body)) or not fields:
            return False
        key(",".join(fields))
        rt("project")
        ptr = save()
        get(ptr)
        get(ptr)
        emit(40, 2, 0, 106)
        limit = save()
        loop_head()
        get(ptr)
        get(limit)
        emit(70, 13, 1)
        for i, name in enumerate(fields):
            get(ptr)
            emit(40, 2)
            code.extend(leb((i + 1) * 4))
            row_fields[name] = save()
        get(ptr)
        num(len(fields) * 4)
        emit(106, 33)
        code.extend(leb(ptr))
        num(0)
        rt("scope")
        emit(26)
        block(loop.body, 0)
        row_fields.clear()
        num(0)
        rt("unscope")
        emit(26, 12, 0, 11, 11)
        return True

    def block(stmts, d=-1):
        for s in stmts:
            if isinstance(s, ir.Let):
                key(s.local.name)
                expr(s.init)
                rt("define")
            elif isinstance(s, ir.Assign):
                assign(s)
            elif isinstance(s, ir.Eval):
                expr(s.x)
            elif isinstance(s, ir.Return):
                expr(s.val)
                emit(15)
                continue
            elif isinstance(s, ir.If):
                expr(s.cond)
                emit(65, 2, 70)
                rt("scope")
                emit(4, 64)
                block(s.then, d + 1)
                emit(5)
                block(s.els, d + 1)
                emit(11)
                num(0)
                rt("unscope")
                emit(26)
                continue
            elif isinstance(s, ir.While):
                loop_head()
                expr(s.cond)
                emit(65, 2, 70)
                emit(69, 13, 1)
                num(0)
                rt("scope")
                emit(26)
                block(s.body, 0)
                num(0)
                rt("unscope")
                emit(26)
                emit(12, 0, 11, 11)
                continue
            elif isinstance(s, ir.ForIn):
                expr(s.iter)
                if project(s):
                    continue
                a = s.body[0] if len(s.body) == 1 else None
                guarded = (
                    isinstance(a, ir.Assign)
                    and a.op == "+="
                    and isinstance(a.target, ir.LocalGet)
                    and isinstance(a.val, ir.LocalGet)
                    and a.val.local.name == s.var.name != a.target.local.name
                )
                if guarded:
                    source = save()
                    get(source)
                    key(a.target.local.name)
                    rt("sum")
                    emit(69, 4, 64)
                    get(source)
                rt("iter")
                it = save()
                loop_head()
                get(it)
                rt("advance")
                emit(69, 13, 1)
                num(0)
                rt("scope")
                emit(26)
                key(s.var.name)
                get(it)
                rt("current")
                rt("define")
                emit(26)
                block(s.body, 0)
                num(0)
                rt("unscope")
                emit(26)
                emit(12, 0, 11, 11)
                if guarded:
                    emit(11)
                continue
            elif isinstance(s, (ir.Break, ir.Continue)):
                for _ in range(d + 1):
                    num(0)
                    rt("unscope")
                    emit(26)
                emit(12)
                code.extend(leb(d + isinstance(s, ir.Break)))
                continue
            elif isinstance(s, ir.Spawn):
                key(s.fn.name)
                rt("get")
                seq(s.args)
                rt("spawn")
            elif isinstance(s, ir.FnDef):
                key(s.fn.name)
                function(s.fn.params, s.fn.body)
                rt("define")
            else:
                raise ValueError(f"不支持 Wasm 语句 {type(s).__name__}")
            emit(26)

    def finish():
        bodies.append(
            blob(
                bytes([1])
                + leb(locals_count)
                + bytes([127])
                + code
                + bytes([65, 0, 11])
            )
        )

    def function(params, stmts, host=None):
        nonlocal code, locals_count
        outer, saved = code, locals_count
        code, locals_count = bytearray(), 0
        for i, p in enumerate(params):
            key(p.name)
            num(i)
            rt("param")
            emit(26)
        if host:
            key(host)
            num(len(params))
            rt("host")
            emit(15)
        else:
            block(stmts)
        finish()
        code, locals_count = outer, saved
        num(len(bodies) - 1)
        rt("closure")

    rt("reset")
    emit(26)
    for fn in prog.fns:
        key(fn.recv.typ.sym.name + "." + fn.name if fn.recv else fn.name)
        function([fn.recv, *fn.params] if fn.recv else fn.params, fn.body,
                 fn.extern_host + "." + fn.name if fn.extern else None)
        rt("define")
        emit(26)
    block(prog.globals)
    key("main")
    rt("get")
    rt("enter0")
    invoke()
    emit(26)
    finish()
    if len(data) > 65536:
        raise ValueError("Wasm 常量区超过 64 KiB")
    n = len(bodies)
    mod = bytearray([0, 97, 115, 109, 1, 0, 0, 0])

    def section(t, b):
        mod.append(t)
        mod.extend(blob(b))

    section(
        1,
        bytes([7]) + b"".join(bytes([96, i] + [127] * i + [1, 127]) for i in range(4))
        + bytes([96, 1, 127, 1, 126, 96, 1, 126, 1, 127, 96, 3, 127, 127, 127, 1, 126]),
    )

    def imp(s, kind):
        return blob(b"lang") + blob(s.encode()) + bytes(kind)

    imports = b"".join(imp(a[1:], [0, int(a[0])]) for a in ABI)
    section(
        2,
        leb(len(ABI) + 2)
        + imports
        + imp("memory", [2, 0, 1])
        + imp("pool", [3, 127, 0]),
    )
    section(3, leb(n) + bytes(n))
    section(4, bytes([1, 112, 0]) + leb(n))
    section(7, bytes([1]) + blob(b"main") + bytes([0]) + leb(len(ABI) + n - 1))
    section(
        9,
        bytes([1, 0, 65, 0, 11])
        + leb(n)
        + b"".join(leb(len(ABI) + i) for i in range(n)),
    )
    section(10, leb(n) + b"".join(bodies))
    section(11, bytes([1, 0, 35, 0, 11]) + blob(data))
    return bytes(mod)
