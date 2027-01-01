"""已检查的 Core IR → 自举核心的标量子集。仅生成源码，不解释程序。

局部变量用 cell，捕获时传 cell 而不是当前值；函数/闭包按 (env, a0, …) 传参。
只将编号、已知运算和十六进制 UTF-8 写进中间源码，不透传用户标识符。
"""
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "impls/python/src"))
sys.path.insert(0, str(Path(__file__).resolve().parent))
from typed import typed_source
from lang_py.errors import DiagnosticList, LangError, LexError, ParseError
from lang_py.ir import nodes as I
from lang_py.pipeline import format_diags, load_analyze

OPS = {
    "+": "add", "-": "sub", "*": "mul", "/": "div", "%": "rem",
    "<": "lt", ">": "gt", "<=": "le", ">=": "ge", "==": "eq", "!=": "ne",
    "&": "and", "|": "or", "^": "xor", "<<": "shl", ">>": "shr",
}
BUILTINS = {
    "print", "println", "len", "push", "has", "keys", "values", "isNone", "err",
    "char", "int", "float", "str", "makeChan", "send", "recv", "jsonStringify",
    "jsonParse", "assert",
}


class Module:
    def __init__(self, prog):
        self.prog = prog
        self.globals = {s.local.name: f"g{i}" for i, s in enumerate(prog.globals)}
        self.ids = {f.sym: i for i, f in enumerate(prog.fns)}
        self.primitives = {}
        self.functions = []
        self.indirect = {}
        self.calls = set()
        self.tasks = {}

    def primitive(self, name, *args):
        types = tuple("string" if arg.startswith('"') else "int" for arg in args)
        if self.primitives.setdefault(name, types) != types:
            raise LangError("native: inconsistent primitive " + name)
        return f"v_{name}({', '.join(args)})"

    def function(self, index, fn, captures=()):
        out = Function(self)
        out.lines.append("let frame = " + self.primitive("mark"))
        for i, local in enumerate(captures):
            out.cells[local] = out.call("at", "env", str(i))
        params = list(fn.params)
        if isinstance(fn, I.Fn) and fn.recv:
            params.insert(0, fn.recv)
        signature = ["env: int"]
        for i, local in enumerate(params):
            signature.append(f"a{i}: int")
            if local.name != "_":
                out.cells[local] = out.call("parameter", f"a{i}")
        if not out.block(fn.body):
            out.lines.append("return " + self.primitive("release", "frame", "0"))
        self.functions.extend([f"fn f{index}({', '.join(signature)}): int {{", *out.lines, "}"])

    def source(self):
        # 没有 main 的库仍能 build llvm；build native 在驱动侧拒绝。
        for f in self.prog.fns:
            if f.extern:
                raise LangError("native: unsupported extern")
            self.function(self.ids[f.sym], f)
        if self.prog.main:
            if self.prog.main.params or self.prog.main.recv:
                raise LangError("native: expected fn main()")
            entry = Function(self)
            for s in self.prog.globals:
                value = entry.call("cell", entry.expr(s.init))
                entry.lines.append(f"{self.globals[s.local.name]} = {value}")
            entry.lines.append(f"f{self.ids[self.prog.main.sym]}(0)")
            self.functions.extend(["fn main() {", *entry.lines, "}"])
        # 每种实际调用的参数数量只分派到同签名的目标。闭包仍需校验和提取环境。
        for arity in sorted(self.calls):
            code = self.primitive("code", "fun", str(arity))
            env = self.primitive("env", "fun")
            params = "".join(f", a{i}: int" for i in range(arity))
            args = "".join(f", a{i}" for i in range(arity))
            self.functions.extend([f"fn apply{arity}(fun: int{params}): int {{", f"let n = {code}"])
            for i, size in sorted(self.indirect.items()):
                if size == arity:
                    self.functions.append(f"if n == {i} {{ return f{i}({env}{args}) }}")
            self.functions.extend(['assert(false, "invalid closure")', "return 0", "}"])
        if "b_recv" in self.primitives:
            pending = self.primitive("pending", "args")
            target = self.primitive("target")
            resume = self.primitive("resume")
            self.functions.extend(["fn receive(args: int): int {", f"while {pending} != 0 {{",
                                   f"let task = {target}", f"let argv = {resume}"])
            for index, arity in sorted(self.tasks.items()):
                args = "".join(", " + self.primitive("at", "argv", str(i)) for i in range(arity))
                self.functions.append(f"if task == {index} {{ f{index}(0{args}) }}")
            self.functions.extend(["}", "return v_b_recv(args)", "}"])
        declarations = []
        for name, types in sorted(self.primitives.items()):
            params = ", ".join(f"a{i}: {t}" for i, t in enumerate(types))
            declarations.append(f"extern fn v_{name}({params}): int")
        slots = [f"var {name} = 0" for name in self.globals.values()]
        return "\n".join(declarations + slots + self.functions)


class Function:
    def __init__(self, module):
        self.m = module
        self.lines = []
        self.cells = {}
        self.serial = 0

    def temp(self, rhs, mutable=False):
        self.serial += 1
        name = f"t{self.serial}"
        self.lines.append(f"{'var' if mutable else 'let'} {name} = {rhs}")
        return name

    def call(self, name, *args):
        return self.temp(self.m.primitive(name, *args))

    def effect(self, name, *args):
        self.lines.append(self.m.primitive(name, *args))

    def text(self, s):
        return self.call("text", '"' + s.encode("utf-8").hex() + '"')

    def bind(self, local, value):
        if local.name != "_":
            self.cells[local] = self.call("cell", value)

    def slot(self, local):
        if local in self.cells:
            return self.cells[local]
        if local.name not in self.m.globals:
            raise LangError(f"native: unbound {local.name}")
        return self.m.globals[local.name]

    def pack(self, values):
        buf = self.call("list")
        for value in values:
            self.effect("append", buf, value)
        return buf

    def args(self, nodes):
        return self.pack(self.expr(x) for x in nodes)

    def invoke(self, fn, env, nodes):
        # 后一个实参可能修改先前的结构体。每次求值后立即快照，数组仍共享。
        args = [env]
        for node in nodes:
            args.append(self.call("copy", self.expr(node)))
        return self.temp(f"{fn}({', '.join(args)})")

    def block(self, stmts):
        saved = self.cells.copy()
        exits = False
        for stmt in stmts:
            if self.statement(stmt):
                exits = True
                break
        self.cells = saved
        return exits

    def statement(self, s):
        if isinstance(s, I.Let):
            self.bind(s.local, self.expr(s.init))
        elif isinstance(s, I.Assign):
            self.assign(s)
        elif isinstance(s, I.Eval):
            self.expr(s.x)
        elif isinstance(s, I.Return):
            value = self.call("copy", self.expr(s.val)) if s.val else "0"
            self.lines.append("return " + self.m.primitive("release", "frame", value))
            return True
        elif isinstance(s, I.If):
            self.lines.append(f"if {self.call('truth', self.expr(s.cond))} != 0 {{")
            left = self.block(s.then)
            self.lines.append("} else {")
            right = self.block(s.els)
            self.lines.append("}")
            return left and right
        elif isinstance(s, (I.While, I.ForIn)):
            saved = self.cells.copy()
            if isinstance(s, I.ForIn):
                it = self.call("iter", self.expr(s.iter))
            mark = self.call("mark")
            self.lines.append("while true {")
            self.effect("reclaim", mark)
            if isinstance(s, I.While):
                self.lines.append(f"if {self.call('truth', self.expr(s.cond))} == 0 {{ break }}")
            else:
                item = self.call("next", it)
                self.lines.append(f"if {item} == 0 {{ break }}")
                self.bind(s.var, item)
            self.block(s.body)
            self.lines.append("}")
            self.cells = saved
        elif isinstance(s, (I.Break, I.Continue)):
            self.lines.append("break" if isinstance(s, I.Break) else "continue")
            return True
        elif isinstance(s, I.Spawn):
            index = self.m.ids[s.fn]
            self.m.tasks[index] = len(s.args)
            args = self.pack(self.call("copy", self.expr(x)) for x in s.args)
            self.effect("spawn", str(index), args)
        elif isinstance(s, I.FnDef):
            index = len(self.m.ids)
            self.m.ids[s.fn.sym] = index
            self.m.function(index, s.fn)
        else:
            raise LangError(f"native: unsupported statement {type(s).__name__}")
        return False

    def assign(self, s):
        # 左值的容器和下标只求值一次，先于右侧。
        x = s.target
        if isinstance(x, I.LocalGet):
            base, read, write = [self.slot(x.local)], "read", "store"
        elif isinstance(x, (I.Index, I.Field)):
            obj = self.expr(x.obj)
            key = self.expr(x.idx) if isinstance(x, I.Index) else self.text(x.name)
            base, read, write = [obj, key], "get", "set"
        else:
            raise LangError("native: invalid assignment")
        old = self.call(read, *base) if s.op != "=" else None
        rhs = self.expr(s.val)
        if old:
            rhs = self.call("extend" if s.op == "+=" else OPS[s.op[:-1]], old, rhs)
        self.effect(write, *base, rhs)

    def expr(self, x):
        if isinstance(x, I.Const):
            if x.kind == I.ConstKind.STR:
                return self.text(x.s)
            if x.kind == I.ConstKind.FLOAT:
                return self.call("real", f'"{x.f64!r}"')
            if x.kind == I.ConstKind.BOOL:
                return self.call("boolean", str(int(x.b)))
            return self.call("integer", str(x.i64))
        if isinstance(x, I.LocalGet):
            return self.call("read", self.slot(x.local))
        if isinstance(x, I.Unary):
            if x.op == "&" and isinstance(x.x, I.LocalGet):
                return self.call("ref", self.slot(x.x.local))
            return self.call({"!": "not", "-": "neg"}[x.op], self.expr(x.x))
        if isinstance(x, I.Binary):
            left = self.expr(x.l)
            if x.op in ("&&", "||"):
                result = self.temp(left, True)
                skip = 0 if x.op == "&&" else 1
                self.lines.append(f"if {self.call('truth', left)} != {skip} {{")
                self.lines.append(f"{result} = {self.expr(x.r)}")
                self.lines.append("}")
                return result
            return self.call(OPS[x.op], left, self.expr(x.r))
        if isinstance(x, I.Range):
            return self.call("range", self.expr(x.lo), self.expr(x.hi))
        if isinstance(x, I.Slice):
            return self.call("slice", self.expr(x.obj), self.expr(x.lo), self.expr(x.hi))
        if isinstance(x, I.Index):
            return self.call("get", self.expr(x.obj), self.expr(x.idx))
        if isinstance(x, I.Field):
            return self.call("get", self.expr(x.obj), self.text(x.name))
        if isinstance(x, I.SliceLit):
            return self.args(x.elems)
        if isinstance(x, I.MapLit):
            out = self.call("map")
            for k, v in zip(x.keys, x.vals):
                self.effect("set", out, self.expr(k), self.expr(v))
            return out
        if isinstance(x, I.StructLit):
            out = self.call("record", self.text(x.struct.name))
            for field in x.fields:
                self.effect("set", out, self.text(field.name), self.expr(field.val))
            return out
        if isinstance(x, I.Ctor):
            tag = self.text(x.sym.name)
            if len(x.args) <= 2:
                payload = [self.call("copy", self.expr(a)) for a in x.args]
                return self.call(f"variant{len(payload)}", tag, *payload)
            return self.call("variant", tag, self.args(x.args))
        if isinstance(x, I.Try):
            value = self.expr(x.x)
            ok = self.call("tag", value, self.text("Ok"))
            escaped = self.m.primitive("release", "frame", value)
            self.lines.append(f"if {ok} == 0 {{ return {escaped} }}")
            return self.call("at", value, "0")
        if isinstance(x, I.Match):
            return self.match(x)
        if isinstance(x, I.Call):
            if x.builtin:
                if x.builtin not in BUILTINS:
                    raise LangError("native: unsupported builtin " + x.builtin)
                if x.builtin == "recv":
                    self.m.primitive("b_recv", "args")
                    return self.temp(f"receive({self.args(x.args)})")
                if x.builtin == "len":
                    return self.call("length", self.expr(x.args[0]))
                return self.call("b_" + x.builtin, self.args(x.args))
            if x.callee:
                callee = self.expr(x.callee)
                self.m.calls.add(len(x.args))
                return self.invoke(f"apply{len(x.args)}", callee, x.args)
            args = ([x.recv] if x.recv else []) + x.args
            return self.invoke(f"f{self.m.ids[x.method or x.fn]}", "0", args)
        if isinstance(x, (I.FnLit, I.FnGet)):
            if isinstance(x, I.FnLit):
                index = len(self.m.ids)
                self.m.ids[x] = index
                self.m.function(index, x, self.cells)
                env = self.pack(self.cells.values())
                arity = len(x.params)
            else:
                index = self.m.ids[x.sym]
                env = "0"
                arity = x.sym.arity
            self.m.indirect[index] = arity
            return self.call("closure", str(index), env, str(arity))
        raise LangError(f"native: unsupported expression {type(x).__name__}")

    def match(self, x):
        value = self.expr(x.scrut)
        result = self.temp("0", True)
        done = self.temp("false", True)
        for arm in x.arms:
            saved = self.cells.copy()
            self.lines.append(f"if !{done} {{")
            depth = self.pattern(arm.pat, value)
            self.lines.append(f"{result} = {self.expr(arm.body)}")
            self.lines.append(f"{done} = true")
            self.lines.extend(["}"] * (depth + 1))
            self.cells = saved
        self.lines.append(f'assert({done}, "no matching arm")')
        return result

    def pattern(self, pat, value):
        if isinstance(pat, I.WildPat):
            return 0
        if isinstance(pat, I.BindPat):
            self.bind(pat.local, value)
            return 0
        if isinstance(pat, I.LitPat):
            cond = self.call("truth", self.call("eq", value, self.expr(pat.val)))
            self.lines.append(f"if {cond} != 0 {{")
            return 1
        if isinstance(pat, I.CtorPat):
            cond = self.call("tag", value, self.text(pat.sym.name))
            self.lines.append(f"if {cond} != 0 {{")
            depth = 1
            for i, sub in enumerate(pat.subs):
                depth += self.pattern(sub, self.call("at", value, str(i)))
            return depth
        raise LangError("native: invalid pattern")


if __name__ == "__main__":
    try:
        _, analyzed = load_analyze(".")
        static = typed_source(analyzed.prog)
        print("// typed" + static if static else Module(analyzed.prog).source())
    except DiagnosticList as error:
        # str(DiagnosticList) 只显示首条，构建失败必须保留同一次检查的全部诊断。
        sys.exit(format_diags(error.diags))
    except (LangError, LexError, ParseError) as error:
        sys.exit(str(error))
