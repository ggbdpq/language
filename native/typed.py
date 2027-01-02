"""已检查的 Core IR → 静态布局 → Clang LLVM。不能证明布局时整模块保留原 ABI。"""
from lang_py.ir import nodes as I
from lang_py.typesys.model import TK


class Dynamic(Exception):
    """需要动态表示或尚不能保持语义的操作。"""


def require(ok):
    if not ok:
        raise Dynamic


# 用户名不进入 C++ 标识符空间。
def ident(s):
    return "u" + s.encode().hex()


def typ(t):
    if t is None:
        return "void"
    if t.kind in (TK.INT, TK.FLOAT, TK.BOOL, TK.STRING, TK.ERROR, TK.UNIT):
        return {TK.INT: "Word", TK.FLOAT: "double", TK.BOOL: "bool",
                TK.STRING: "Text", TK.ERROR: "Error", TK.UNIT: "void"}[t.kind]
    if t.kind in (TK.STRUCT, TK.ENUM):
        return ident(t.sym.name)
    if t.kind == TK.TYPE_ARG:
        return ident(t.name)
    if t.kind == TK.CHAN:
        require(t.elem.kind in (TK.INT, TK.UNKNOWN))
        return "Channel"
    if t.kind == TK.SLICE:
        require(t.elem.kind not in (TK.SLICE, TK.BOOL))
        return f"Array<{typ(t.elem)}>"
    if t.kind == TK.RESULT:
        require(t.ret.kind == TK.ERROR and t.params[0].kind != TK.SLICE)
        return f"Outcome<{typ(t.params[0])}>"
    if t.kind == TK.OPTION:
        require(t.elem.kind != TK.SLICE)
        return f"Maybe<{typ(t.elem)}>"
    raise Dynamic


HEADER = r"""
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <charconv>
#include <vector>
#include <memory>
using Word = long long;
using Text = const char*;
struct Error { Text msg; };
template<class T> struct Outcome { int tag; T ok; Error error; };
template<class T> struct Maybe { int tag; T value; };
template<class T> using Array = std::vector<T>*;
[[noreturn]] static void die(Text why) { std::fprintf(stderr,"%s\n",why); std::exit(1); }
template<class T> static T& element(Array<T> a, Word i) {
    if ((unsigned long long)i >= a->size()) die("index out of bounds");
    return (*a)[i];
}
static void display(Word v) { std::printf("%lld",v); }
static void display(bool v) { std::fputs(v?"true":"false",stdout); }
static void display(Text v) { std::fputs(v,stdout); }
static void display(double v) {
    if (v==0) { std::putchar('0'); return; }
    char buf[64]; auto r=std::to_chars(buf,buf+sizeof(buf),v);
    if (r.ec!=std::errc()) die("float format");
    std::fwrite(buf,1,r.ptr-buf,stdout);
}
template<class T> static void display(Maybe<T> v) {
    if (v.tag) { std::fputs("None",stdout); return; }
    std::fputs("Some(",stdout); display(v.value); std::putchar(')');
}
static Word quotient(Word x,Word y) {
    if(!y) die("division by zero");
    return y==-1 ? -x : x/y;
}
static Word remainder(Word x,Word y) {
    if(!y) die("division by zero");
    return y==-1 ? 0 : x%y;
}
"""


CHANNEL = r"""
#include <deque>
#include <functional>
using Channel = std::shared_ptr<std::deque<Word>>;
static std::deque<std::function<void()>> tasks;
static void send(const Channel& ch, Word n) {
    if (ch->size() >= 1024) die("channel 缓冲已满（1024）");
    ch->push_back(n);
}
"""

RECEIVE = r"""
static bool step() {
    if (tasks.empty()) return false;
#ifdef LG_PARALLEL
    startReady();
#endif
    auto task = std::move(tasks.front());
    tasks.pop_front();
    task();
    return true;
}
static Outcome<Word> receive(const Channel& ch) {
    while (ch->empty() && step()) {}
    if (ch->empty()) return {1, 0, {"channel 空"}};
    Word n = ch->front();
    ch->pop_front();
    return {0, n, {}};
}
"""


# 只有局部整型计算、有限区间循环、最后一次发送可提前执行。
# 不把读取通道、外部调用、可能抛错的运算或可逃逸引用移到线程上。
def pure_int(x):
    if not x.typ or x.typ.kind != TK.INT:
        return False
    if isinstance(x, I.Field):
        return isinstance(x.obj, I.LocalGet) and x.obj.typ.kind == TK.STRUCT
    if isinstance(x, (I.Const, I.LocalGet)):
        return True
    return (isinstance(x, I.Binary) and x.op in ("+", "-", "*", "&", "|", "^")
            and pure_int(x.l) and pure_int(x.r))


def local_work(s):
    if isinstance(s, I.Let):
        return pure_int(s.init)
    if isinstance(s, I.Assign):
        return (isinstance(s.target, I.LocalGet) and s.op in ("=", "+=", "-=", "*=")
                and pure_int(s.target) and pure_int(s.val))
    if not isinstance(s, I.ForIn) or not all(map(local_work, s.body)):
        return False
    if isinstance(s.iter, I.Range):
        return pure_int(s.iter.lo) and pure_int(s.iter.hi)
    return isinstance(s.iter, I.LocalGet) and int_array(s.iter.typ)


def int_array(t):
    return t.kind == TK.SLICE and t.elem.kind == TK.INT


def channel_pos(f):
    return next(i for i, a in enumerate(f.params) if a.typ.kind == TK.CHAN)


def spawns(s):
    if isinstance(s, I.If):
        return any(map(spawns, s.then)) or any(map(spawns, s.els))
    return isinstance(s, I.Spawn) or (isinstance(s, (I.While, I.ForIn)) and any(map(spawns, s.body)))


def parallel_worker(f):
    if not f.body or f.recv or f.type_params or sum(a.typ.kind == TK.CHAN for a in f.params) != 1:
        return False
    ch = f.params[channel_pos(f)]
    if (ch.typ.elem.kind != TK.INT
            or any(a is not ch and a.typ.kind not in (TK.INT, TK.STRUCT) and not int_array(a.typ) for a in f.params)
            or not isinstance(f.body[-1], I.Eval)):
        return False
    x = f.body[-1].x
    return (isinstance(x, I.Call) and x.builtin == "send" and len(x.args) == 2
            and isinstance(x.args[0], I.LocalGet) and x.args[0].local is ch
            and pure_int(x.args[1]) and all(map(local_work, f.body[:-1])))


PARALLEL = r"""
#include <algorithm>
#include <future>
#include <thread>
#include <condition_variable>
#include <mutex>
// 线程只计算返回值。队列、溢出检查和可观察的发送都留在调度线程。
#define LG_PARALLEL
struct Compute {
    Channel ch;
    std::function<Word()> work;
    std::shared_future<Word> result;
    void operator()() { send(ch, result.valid() ? result.get() : work()); }
};
static void schedule(Channel ch, std::function<Word()> work) {
    tasks.emplace_back(Compute{std::move(ch), std::move(work), {}});
}
// 主线程只投递已证明纯净的连续前缀；工作线程从不等待其他任务。
struct Pool {
    std::mutex lock;
    std::condition_variable ready;
    std::deque<std::packaged_task<Word()>> jobs;
    std::vector<std::thread> threads;
    bool stop = false;
    void worker() {
        for (;;) {
            std::unique_lock<std::mutex> guard(lock);
            ready.wait(guard, [this] { return stop || !jobs.empty(); });
            if (stop) return;
            auto job = std::move(jobs.front());
            jobs.pop_front();
            guard.unlock();
            job();
        }
    }
    void submit(Compute& task, size_t desired) {
        if (threads.size() < desired)
            threads.emplace_back([this] { worker(); });
        std::packaged_task<Word()> job(task.work);
        auto result = job.get_future().share();
        {
            std::lock_guard<std::mutex> guard(lock);
            jobs.emplace_back(std::move(job));
        }
        task.result = std::move(result);
        ready.notify_one();
    }
    ~Pool() {
        {
            std::lock_guard<std::mutex> guard(lock);
            stop = true;
        }
        ready.notify_all();
        for (auto& thread : threads) thread.join();
    }
};
static void startReady() {
    static const unsigned limit = std::min(16u, std::thread::hardware_concurrency());
    if (tasks.size() < 2 || limit < 2) return;
    static Pool pool;
    for (size_t i = 0; i < limit && i < tasks.size(); ++i) {
        auto* task = tasks[i].target<Compute>();
        if (!task) break;
        if (task->result.valid()) continue;
        try {
            pool.submit(*task, i + 1);
        } catch (const std::system_error&) {
            // 线程不可用时，尚未启动的工作仍可按序在调用线程完成。
            break;
        }
    }
}
"""


class Emitter:
    def __init__(self, p):
        self.p = p
        self.ids = {f.sym: "fn" + str(i) for i, f in enumerate(p.fns)}
        self.aliases = {}
        self.tags = {}
        self.fields = {}
        self.names = {}
        self.serial = 0
        self.lines = [HEADER]

    def fresh(self):
        self.serial += 1
        return "v" + str(self.serial)

    def name(self, local):
        if local not in self.names:
            self.names[local] = self.fresh()
        return self.names[local]

    def emit(self, s):
        self.lines.append(s)

    def save(self, rhs):
        n = self.fresh()
        self.emit(f"auto {n} = {rhs};")
        return n

    def signature(self, f):
        require(not f.extern)
        params = ([f.recv] if f.recv else []) + list(f.params)
        args = ", ".join(typ(x.typ) + " " + self.name(x) for x in params)
        prefix = ""
        if f.type_params:
            prefix = "template<" + ",".join("class " + ident(t) for t in f.type_params) + "> "
        # 借用只在调用期有效，源语言返回/嵌套的容器走有所有权的路径。
        require(not f.ret or f.ret.kind not in (TK.SLICE, TK.UNKNOWN))
        return f"{prefix}static {typ(f.ret)} {self.ids[f.sym]}({args})"

    def source(self):
        require(self.p.main and not self.p.main.params and not self.p.globals)
        # 避免把小型动态脚本也交给 C++ 前端。
        channels = any(x.typ and x.typ.kind == TK.CHAN for f in self.p.fns for x in f.params)
        if channels:
            self.lines.append(CHANNEL)
        self.workers = {f.sym: f for f in self.p.fns if channels and parallel_worker(f)}
        arrays = any(int_array(a.typ) for f in self.workers.values() for a in f.params)
        self.shared_arrays = arrays
        if arrays:
            self.lines[0] = HEADER.replace("using Array = std::vector<T>*;",
                                           "using Array = std::shared_ptr<std::vector<T>>;")
        self.mutable = not arrays
        if self.workers:
            self.lines.append(PARALLEL)
        if channels:
            self.lines.append(RECEIVE)
        self.channels = channels
        self.received = set()
        require(channels or self.p.structs or self.p.enums or any(f.type_params for f in self.p.fns)
                or any(x.typ and x.typ.kind == TK.SLICE for f in self.p.fns for x in f.params)
                or any(isinstance(s, I.Let) and isinstance(s.init, I.SliceLit)
                       and s.local.typ.elem.kind in (TK.INT, TK.FLOAT)
                       for f in self.p.fns for s in f.body))
        defined = set()
        for s in self.p.structs:
            require(not s.type_params)
            self.fields[s.name] = {a.name: a.typ for a in s.fields}
            self.emit("struct " + ident(s.name) + " {")
            for a in s.fields:
                require(a.typ and (a.typ.kind in (TK.INT, TK.FLOAT, TK.STRING, TK.BOOL)
                        or (a.typ.kind == TK.STRUCT and a.typ.sym.name in defined)))
                self.emit(typ(a.typ) + " " + ident(a.name) + ";")
            self.emit("};")
            defined.add(s.name)
        for e in self.p.enums:
            require(not e.type_params)
            self.emit("struct " + ident(e.name) + " { int tag;")
            for i, c in enumerate(e.cases):
                fields = []
                for j, t in enumerate(c.payloads):
                    require(t and (t.kind in (TK.INT, TK.FLOAT, TK.STRING, TK.BOOL)
                            or (t.kind == TK.STRUCT and t.sym.name in defined)))
                    fields.append(f"p{i}_{j}")
                    self.emit(typ(t) + " " + fields[-1] + ";")
                self.tags[c.name] = (i, fields)
            self.emit("};")
        for f in self.p.fns:
            self.emit(self.signature(f) + ";")
        for sym, f in self.workers.items():
            self.fn = f
            args = ", ".join(typ(a.typ) + " " + self.name(a) for a in f.params if a.typ.kind != TK.CHAN)
            self.emit(f"static Word compute_{self.ids[sym]}({args}) {{")
            self.block(f.body[:-1])
            self.emit("return " + self.expr(f.body[-1].x.args[1]) + "; }")
        for f in self.p.fns:
            self.fn = f
            self.emit(self.signature(f) + "{")
            if f.sym in self.workers:
                args = ", ".join(self.name(a) for a in f.params if a.typ.kind != TK.CHAN)
                self.emit(f"send({self.name(f.params[channel_pos(f)])}, compute_{self.ids[f.sym]}({args}));")
            elif arrays and f is self.p.main:
                # 仅允许入队前初始化，潜在共享写入沿用串行路径。
                self.mutable = True
                for stmt in f.body:
                    self.mutable = self.mutable and not spawns(stmt)
                    self.block([stmt])
                self.mutable = False
            else:
                self.block(f.body)
            if typ(f.ret) != "void":
                self.emit('die("missing return");')
            self.emit("}")
        self.emit('extern "C" void rt_init() {}')
        self.emit('extern "C" Word lg_main() { ' + self.ids[self.p.main.sym] + '(); return 0; }')
        return "\n".join(self.lines)

    def block(self, body):
        for s in body:
            if isinstance(s, I.Let):
                # 固定的顶层函数别名只在调用处替换。传递或返回别名时由 place 拒绝静态布局。
                if isinstance(s.init, I.FnGet) and not s.local.mutable:
                    require(s.init.sym in self.ids)
                    self.aliases[s.local] = s.init.sym
                    continue
                name = self.name(s.local)
                if isinstance(s.init, I.SliceLit):
                    # 不逃逸的数组在词法作用域拥有缓冲，别名、函数参数仅借用。
                    t = s.local.typ
                    require(t and t.kind == TK.SLICE)
                    typ(t)
                    if self.shared_arrays:
                        self.emit(f"auto {name} = std::make_shared<std::vector<{typ(t.elem)}>>();")
                    else:
                        self.emit(f"std::vector<{typ(t.elem)}> {name}_buf;")
                        self.emit(f"auto {name} = &{name}_buf;")
                    if s.init.elems:
                        self.emit(f"{name}->reserve({len(s.init.elems)});")
                    for a in s.init.elems:
                        require(a.typ.kind == t.elem.kind)
                        self.emit(f"{name}->push_back({self.expr(a)});")
                else:
                    value = self.expr(s.init)
                    self.emit(f"auto {name} = {value};")
            elif isinstance(s, I.Spawn):
                require(self.channels and s.fn in self.ids)
                # 入队前求值；不捕获借用数组或循环变量的引用。
                require(s.fn in self.workers or all(a.typ.kind in (TK.INT, TK.FLOAT, TK.STRING, TK.BOOL, TK.CHAN) for a in s.args))
                values = [self.expr(a) for a in s.args]
                if s.fn in self.workers:
                    # 任务按值捕获共享所有权；入队后写入仍由 mutable 检查拒绝。
                    ch = values.pop(channel_pos(self.workers[s.fn]))
                    args = ", ".join(values)
                    self.emit(f"schedule({ch}, [=]() {{ return compute_{self.ids[s.fn]}({args}); }});")
                else:
                    self.emit("tasks.emplace_back([=]() { " + self.ids[s.fn] + "(" + ", ".join(values) + "); });")
            elif isinstance(s, I.Eval):
                self.expr(s.x, True)
            elif isinstance(s, I.Assign):
                require(self.mutable or not isinstance(s.target, I.Index))
                require(s.op in ("=", "+=", "-=", "*=", "/="))
                require(not isinstance(s.target, I.LocalGet) or s.target.local.typ.kind != TK.SLICE)
                lhs = self.place(s.target)
                old = self.save(lhs) if s.op != "=" else None
                rhs = self.expr(s.val)
                if old:
                    t = s.target.typ
                    if isinstance(s.target, I.Field) and t.kind == TK.UNKNOWN:
                        obj = s.target.obj.typ
                        require(obj.kind == TK.STRUCT and obj.sym.name in self.fields)
                        t = self.fields[obj.sym.name][s.target.name]
                    rhs = self.binary(s.op[0], old, rhs, t)
                self.emit(f"{lhs} = {rhs};")
            elif isinstance(s, I.Return):
                if s.val:
                    require(s.val.typ.kind != TK.SLICE)
                    self.emit("return " + self.expr(s.val) + ";")
                else:
                    self.emit("return;")
            elif isinstance(s, I.If):
                self.emit("if (" + self.expr(s.cond) + ") {")
                self.block(s.then)
                self.emit("} else {")
                self.block(s.els)
                self.emit("}")
            elif isinstance(s, I.While):
                self.emit("for (;;) {")
                self.emit("if (!" + self.expr(s.cond) + ") break;")
                self.block(s.body)
                self.emit("}")
            elif isinstance(s, I.ForIn):
                n = self.name(s.var)
                if isinstance(s.iter, I.Range):
                    lo, hi = self.expr(s.iter.lo), self.expr(s.iter.hi)
                    # 每轮恰好追加一次、次数静态可知时，一次性预留空间。
                    if (len(s.body) == 1 and isinstance(s.body[0], I.Eval)
                            and isinstance(s.iter.lo, I.Const) and isinstance(s.iter.hi, I.Const)):
                        call = s.body[0].x
                        count = s.iter.hi.i64 - s.iter.lo.i64
                        if (isinstance(call, I.Call) and call.builtin == "push"
                                and isinstance(call.args[0], I.LocalGet)
                                and call.args[0].typ.elem.kind in (TK.INT, TK.FLOAT, TK.STRUCT)
                                and 0 < count <= 1048576):
                            arr = self.place(call.args[0])
                            elem = typ(call.args[0].typ.elem)
                            # 整体预留仍限制为 8 MiB，避免宽结构体放大内存峰值。
                            self.emit(f"if constexpr (sizeof({elem}) <= 8388608/{count}) "
                                      f"{arr}->reserve({arr}->size()+{count});")
                    self.emit(f"for (Word {n}={lo}; {n}<{hi}; ++{n}) {{")
                else:
                    require(s.iter.typ.kind == TK.SLICE)
                    arr = self.expr(s.iter)
                    length = self.save(arr + "->size()")
                    i = self.fresh()
                    self.emit(f"for (size_t {i}=0; {i}<{length}; ++{i}) {{")
                    self.emit(f"auto {n}=(*{arr})[{i}];")
                self.block(s.body)
                self.emit("}")
            elif isinstance(s, (I.Break, I.Continue)):
                self.emit("break;" if isinstance(s, I.Break) else "continue;")
            else:
                raise Dynamic

    def place(self, x):
        if isinstance(x, I.LocalGet):
            require(x.local in self.names)
            return self.names[x.local]
        if isinstance(x, I.Field):
            return self.place(x.obj) + "." + ident(x.name)
        if isinstance(x, I.Index):
            require(x.obj.typ.kind == TK.SLICE)
            return f"element({self.expr(x.obj)}, {self.expr(x.idx)})"
        raise Dynamic

    def binary(self, op, a, b, t):
        require(op in ("+", "-", "*", "/", "%", "&", "|", "^", "<", ">", "<=", ">=", "==", "!="))
        if t.kind == TK.STRING:
            require(op in ("==", "!=", "<", ">", "<=", ">="))
            return f"std::strcmp({a},{b}) {op} 0"
        require(t.kind in (TK.INT, TK.FLOAT, TK.BOOL))
        if op in ("/", "%") and t.kind == TK.INT:
            return ("quotient" if op == "/" else "remainder") + f"({a},{b})"
        return f"({a} {op} {b})"

    def variant(self, name):
        if name in ("Ok", "Err"):
            return (0, ["ok"]) if name == "Ok" else (1, ["error"])
        if name in ("Some", "None"):
            return (0, ["value"]) if name == "Some" else (1, [])
        require(name in self.tags)
        return self.tags[name]

    def expr(self, x, effect=False):
        if isinstance(x, I.Const):
            if x.kind == I.ConstKind.INT:
                return f"Word({x.i64})"
            if x.kind == I.ConstKind.BOOL:
                return "true" if x.b else "false"
            if x.kind == I.ConstKind.FLOAT:
                require(abs(x.f64) < float("inf"))
                return repr(x.f64)
            require("\0" not in x.s)
            return 'Text("' + ''.join(f'\\x{c:02x}' for c in x.s.encode()) + '")'
        if isinstance(x, I.LocalGet):
            return self.save(self.place(x))
        if isinstance(x, I.Index):
            return self.save(self.place(x))
        if isinstance(x, I.Field):
            field = "msg" if x.obj.typ.kind == TK.ERROR else ident(x.name)
            # 在读取点只取字段，保留快照语义，让 LLVM 合并中间没有写入的重复读。
            obj = self.place(x.obj) if isinstance(x.obj, I.LocalGet) else self.expr(x.obj)
            return self.save(obj + "." + field)
        if isinstance(x, I.Unary):
            require(x.op in ("-", "!"))
            return self.save(x.op + self.expr(x.x))
        if isinstance(x, I.Binary):
            a = self.expr(x.l)
            if x.op in ("&&", "||"):
                out = self.save(a)
                self.emit("if (" + ("!" if x.op == "||" else "") + out + ") {")
                self.emit(f"{out} = {self.expr(x.r)};")
                self.emit("}")
                return out
            return self.save(self.binary(x.op, a, self.expr(x.r), x.l.typ))
        if isinstance(x, I.StructLit):
            fields = {a.name: self.expr(a.val) for a in x.fields}
            order = self.fields[x.struct.name]
            require(set(fields) == set(order))
            return self.save(ident(x.struct.name) + "{" + ",".join(fields[k] for k in order) + "}")
        if isinstance(x, I.Ctor):
            tag, fields = self.variant(x.sym.name)
            t = x.typ
            if t.kind in (TK.RESULT, TK.OPTION):
                require(self.fn.ret and self.fn.ret.kind == t.kind)
                t = self.fn.ret
            out = self.save(typ(t) + "{}")
            self.emit(f"{out}.tag={tag};")
            require(len(fields) == len(x.args))
            for field, value in zip(fields, x.args):
                self.emit(f"{out}.{field}={self.expr(value)};")
            return out
        if isinstance(x, I.Try):
            require(self.fn.ret and self.fn.ret.kind == TK.RESULT)
            value = self.expr(x.x)
            self.emit(f"if ({value}.tag) return {{1, {{}}, {value}.error}};")
            return self.save(value + ".ok")
        if isinstance(x, I.Match):
            value = self.expr(x.scrut)
            result, done = self.fresh(), self.fresh()
            if not effect:
                require(x.typ.kind not in (TK.UNKNOWN, TK.UNIT, TK.SLICE))
                self.emit(f"{typ(x.typ)} {result}{{}};")
            self.emit(f"bool {done}=false;")
            for arm in x.arms:
                pat = arm.pat
                cond, bindings = "true", []
                if isinstance(pat, I.CtorPat):
                    tag, fields = self.variant(pat.sym.name)
                    cond = f"{value}.tag=={tag}"
                    require(len(fields) == len(pat.subs))
                    bindings = zip(pat.subs, fields)
                elif isinstance(pat, I.LitPat):
                    cond = self.binary("==", value, self.expr(pat.val), pat.val.typ)
                else:
                    require(isinstance(pat, I.WildPat))
                self.emit(f"if (!{done} && ({cond})) {{")
                for sub, field in bindings:
                    if isinstance(sub, I.WildPat):
                        continue
                    require(isinstance(sub, I.BindPat))
                    if self.channels and isinstance(x.scrut, I.Call) and x.scrut.builtin == "recv" and field == "ok":
                        self.received.add(sub.local)
                    self.emit(f"auto {self.name(sub.local)}={value}.{field};")
                if effect:
                    self.expr(arm.body, True)
                else:
                    self.emit(f"{result}={self.expr(arm.body)};")
                self.emit(f"{done}=true;")
                self.emit("}")
            self.emit(f'if (!{done}) die("no matching arm");')
            return result
        if isinstance(x, I.Call):
            target = x.method or x.fn
            if x.callee:
                require(isinstance(x.callee, I.LocalGet) and x.callee.local in self.aliases)
                target = self.aliases[x.callee.local]
            # 接收者先于显式参数求值，按值传给对应的静态方法。
            args = [self.expr(x.recv)] if x.recv else []
            args.extend(self.expr(a) for a in x.args)
            if self.channels and x.builtin == "makeChan":
                require(not args)
                return self.save("std::make_shared<std::deque<Word>>()")
            if self.channels and x.builtin == "send":
                require(effect and len(args) == 2 and x.args[0].typ.kind == TK.CHAN
                        and x.args[1].typ.kind == TK.INT)
                self.emit(f"send({args[0]}, {args[1]});")
                return ""
            if self.channels and x.builtin == "recv":
                require(len(args) == 1 and x.args[0].typ.kind == TK.CHAN)
                return self.save(f"receive({args[0]})")
            if x.builtin == "err":
                return self.save("Error{" + args[0] + "}")
            if x.builtin == "len":
                require(x.args[0].typ.kind == TK.SLICE)
                return self.save(f"Word({args[0]}->size())")
            if x.builtin == "push":
                require(self.mutable)
                require(effect)
                self.emit(f"{args[0]}->push_back({args[1]});")
                return ""
            if x.builtin in ("print", "println"):
                require(effect)
                for i, a in enumerate(x.args):
                    require(a.typ.kind in (TK.INT, TK.FLOAT, TK.BOOL, TK.STRING, TK.TYPE_ARG, TK.OPTION)
                            or (isinstance(a, I.LocalGet) and a.local in self.received))
                    if i:
                        self.emit("std::putchar(' ');")
                    self.emit(f"display({args[i]});")
                if x.builtin == "println":
                    self.emit("std::putchar(10);")
                return ""
            require(target in self.ids)
            call = self.ids[target] + "(" + ", ".join(args) + ")"
            if effect:
                self.emit(call + ";")
                return ""
            return self.save(call)
        raise Dynamic


def typed_source(prog):
    try:
        return Emitter(prog).source()
    except Dynamic:
        return None
