using System.Text;
using System.Globalization;
using Lang.Core;
using Lang.Hir;
using Lang.Semantic;
using S = Lang.Hir.HirStmt;
using E = Lang.Hir.HirExpr;
using T = Lang.Types.TypeData;
using Bytes = Lang.Cli.Wasm.Bytes;

namespace Lang.Cli;

// 用户函数用 call_indirect 调用，标准库的值与帧操作使用静态导入。
internal sealed class WasmProgram(HirProg prog, Analysis analysis)
{
    private static readonly string[] Abi = "0reset 0list 0dict 1reference 1float 1text 1get 1arg 1closure 1leave 1iter 1advance 1current 1failed 1scope 1unscope 2define 2assign 2append 2at 2field 2variant 2tag 2payload 2range 2unary 2builtin 2enter 2method 3put 3binary 3slice 0mark 1reclaim 1array 2sum 2param 1snapshot 1enter0 2enter1 3enter2 2method1 3method2 1builtin0 2builtin1 3builtin2 1variant0 2variant1 3variant2 4unbox_int 5box_int 6int_slot 2row 3member 3slot 2project 2host 2spawn 1pending 0resume".Split(' ');
    private static readonly Dictionary<string, int> Ids = Abi.Select((key, i) => (key, i)).ToDictionary(t => t.key[1..], t => t.i);
    private readonly Bytes data = [];
    private readonly Dictionary<string, int> offsets = [];
    private readonly List<Bytes> bodies = [];
    private Bytes code = [];
    private int locals;
    private void Num(int n) => code.Const(65, n);
    private void Rt(string key) => code.Op(16, Ids[key]);
    private int Save()
    {
        code.Op(33, locals);
        return locals++;
    }
    private void Get(int n) => code.Op(32, n);
    private void Key(string name)
    {
        if (!offsets.TryGetValue(name, out int value))
        {
            value = data.Count;
            offsets.Add(name, value);
            var raw = Encoding.UTF8.GetBytes(name);
            Span<byte> size = stackalloc byte[4];
            System.Buffers.Binary.BinaryPrimitives.WriteInt32LittleEndian(size, raw.Length);
            data.AddRange(size.ToArray());
            data.AddRange(raw);
        }
        Num(value);
    }
    private void Symbol(SymbolId? s) => Key(analysis.Symbols.Get(s ?? throw new InvalidDataException("缺少符号")).Name);
    private void Invoke()
    {
        code.Emit(17, 0, 0);
        Rt("leave");
    }
    private void Seq(IEnumerable<E> args)
    {
        Rt("list");
        foreach (var x in args)
        {
            Expr(x);
            Rt("append");
        }
    }
    private void CallArgs(string kind, IReadOnlyList<E> args)
    {
        if (args.Count > 2)
        {
            Seq(args);
            Rt(kind);
            return;
        }
        for (int i = 0; i < args.Count; i++)
        {
            Expr(args[i]);
            if (i + 1 < args.Count) Rt("snapshot");
        }
        Rt(kind + args.Count);
    }
    private void Bind(HirPat pat, int n)
    {
        switch (pat)
        {
            case HirPat.Bind v:
                Key(v.Name);
                Get(n);
                Rt("define");
                code.Add(26);
                break;
            case HirPat.Ctor p:
                for (int i = 0; i < p.Subs.Count; i++)
                {
                    Get(n);
                    Num(i);
                    Rt("payload");
                    Bind(p.Subs[i], Save());
                }
                break;
        }
    }
    private void Match(E.Match m)
    {
        Expr(m.Scrutinee);
        int n = Save();
        foreach (var arm in m.Arms)
        {
            switch (arm.Pat)
            {
                case HirPat.Lit l:
                    Key("==");
                    Get(n);
                    Literal(l.Value);
                    Rt("binary");
                    code.Emit(65, 2, 70);
                    break;
                case HirPat.Ctor p:
                    Get(n);
                    Symbol(p.CtorSym);
                    Rt("tag");
                    break;
                default:
                    Num(1);
                    break;
            }
            code.Emit(4, 127);
            Num(0);
            Rt("scope");
            code.Add(26);
            Bind(arm.Pat, n);
            Expr(arm.Body);
            Rt("unscope");
            code.Add(5);
        }
        code.Add(0);
        foreach (var _ in m.Arms) code.Add(11);
    }
    private T? ExprType(E e) => HirFacts.TypeOf(e) is { } id ? analysis.Types.Data(id) : null;
    private readonly Dictionary<string, int> rowFields = [];
    private void Field(E.Field f, bool raw)
    {
        if (rowFields.TryGetValue(f.Name, out int local))
        {
            Get(local);
            if (raw) Rt("unbox_int");
            return;
        }
        Expr(f.Obj);
        Key(f.Name);
        int pos = ExprType(f.Obj) is T.Struct s
            ? analysis.Types.GetStruct(s.Def).Fields.FindIndex(x => x.Name == f.Name) : -1;
        if (pos >= 0)
        {
            Num(pos);
            Rt(raw ? "int_slot" : "slot");
        }
        else
        {
            Rt("field");
            if (raw) Rt("unbox_int");
        }
    }
    private byte? IntOp(E.Binary b) =>
        b.Op is not (BinaryOp.Div or BinaryOp.Rem) && ExprType(b.Lhs) is T.Int && ExprType(b.Rhs) is T.Int
            ? Wasm.IntOpcode(b.Op) : null;
    private void Integer(E e)
    {
        switch (e)
        {
            case E.Lit l when l.Value.Kind == LitKind.Int:
                code.Const(66, l.Value.I64);
                break;
            case E.Field f:
                Field(f, true);
                break;
            case E.Binary b when IntOp(b) is byte op:
                Integer(b.Lhs);
                Integer(b.Rhs);
                code.Add(op);
                break;
            default:
                Expr(e);
                Rt("unbox_int");
                break;
        }
    }
    private void Literal(HirLit v)
    {
        switch (v.Kind)
        {
            case LitKind.Int:
                if (v.I64 is >= -1073741824 and < 1073741824)
                    Num((int)v.I64 - 1073741824);
                else
                {
                    code.Const(66, v.I64);
                    Rt("box_int");
                }
                break;
            case LitKind.Float:
                Key(v.F64.ToString("R", CultureInfo.InvariantCulture));
                Rt("float");
                break;
            case LitKind.Bool:
                Num(v.B ? 2 : 1);
                break;
            case LitKind.Str:
                Key(v.S);
                Rt("text");
                break;
            default: throw new InvalidDataException("不支持此常量");
        }
    }
    private void Expr(E? e)
    {
        switch (e)
        {
            case null:
                Num(0);
                break;
            case E.Lit l:
                Literal(l.Value);
                break;
            case E.LocalRef v:
                Key(v.Name);
                Rt("get");
                break;
            case E.FnRef f:
                Key(f.Name);
                Rt("get");
                break;
            case E.FnLit f:
                Function(f.Params, f.Body);
                break;
            case E.Ctor c:
                Symbol(c.CtorSym);
                CallArgs("variant", c.Args);
                break;
            case E.Call { Builtin: { Length: > 0 } key } call:
                Key(key);
                if (key != "recv")
                {
                    CallArgs("builtin", call.Args);
                    break;
                }
                Expr(call.Args[0]);
                int ch = Save();
                code.Emit(3, 64);
                Get(ch);
                Rt("pending");
                code.Emit(4, 64);
                Rt("resume");
                Invoke();
                code.Emit(26, 12, 1, 11, 11);
                Get(ch);
                Rt("builtin1");
                break;
            case E.Call call:
                if (call.Callee != null) Expr(call.Callee);
                else
                {
                    Symbol(call.Func);
                    Rt("get");
                }
                CallArgs("enter", call.Args);
                Invoke();
                break;
            case E.MethodCall m:
                Symbol(m.Method);
                CallArgs("method", [m.Recv, .. m.Args]);
                Invoke();
                break;
            case E.Try t:
                Expr(t.Expr);
                int n = Save();
                Get(n);
                Rt("failed");
                code.Emit(4, 64);
                Get(n);
                code.Emit(15, 11);
                Get(n);
                Num(0);
                Rt("payload");
                break;
            case E.Unary { Op: UnaryOp.Ref, Expr: E.LocalRef local }:
                Key(local.Name);
                Rt("reference");
                break;
            case E.Unary u:
                Key(u.Op switch
                {
                    UnaryOp.Not => "!",
                    UnaryOp.Neg => "-",
                    UnaryOp.Ref => "&",
                    _ => throw new InvalidDataException("未知一元运算")
                });
                Expr(u.Expr);
                Rt("unary");
                break;
            case E.Binary b when IntOp(b) is byte op:
                Integer(b.Lhs);
                Integer(b.Rhs);
                code.Add(op);
                if (op < 0x60) code.Emit(65, 1, 106);
                else Rt("box_int");
                break;
            case E.Binary b:
                Key(b.Op switch
                {
                    BinaryOp.Eq => "==",
                    BinaryOp.Ne => "!=",
                    BinaryOp.Lt => "<",
                    BinaryOp.Le => "<=",
                    BinaryOp.Gt => ">",
                    BinaryOp.Ge => ">=",
                    BinaryOp.Add => "+",
                    BinaryOp.Sub => "-",
                    BinaryOp.Mul => "*",
                    BinaryOp.Div => "/",
                    BinaryOp.Rem => "%",
                    BinaryOp.BitAnd => "&",
                    BinaryOp.BitOr => "|",
                    BinaryOp.BitXor => "^",
                    BinaryOp.Shl => "<<",
                    BinaryOp.Shr => ">>",
                    _ => throw new InvalidDataException("未知二元运算")
                });
                Expr(b.Lhs);
                Expr(b.Rhs);
                Rt("binary");
                break;
            case E.AndThen a:
                Expr(a.Lhs);
                code.Emit(65, 2, 70);
                code.Emit(4, 127);
                Expr(a.Rhs);
                code.Add(5);
                Num(1);
                code.Add(11);
                break;
            case E.OrElse o:
                Expr(o.Lhs);
                code.Emit(65, 2, 70);
                code.Emit(4, 127);
                Num(2);
                code.Add(5);
                Expr(o.Rhs);
                code.Add(11);
                break;
            case E.Match m:
                Match(m);
                break;
            case E.MapLit map:
                Rt("dict");
                foreach (var p in map.Items)
                {
                    Expr(p.Key);
                    Expr(p.Val);
                    Rt("put");
                }
                break;
            case E.StructLit s:
                Symbol(s.StructSym);
                Num(s.Fields.Count);
                Rt("row");
                foreach (var f in s.Fields)
                {
                    Key(f.Name);
                    Expr(f.Value);
                    Rt("member");
                }
                break;
            case E.ArrayLit arr:
                Seq(arr.Elems);
                Rt("array");
                break;
            case E.Index i:
                Expr(i.Obj);
                Expr(i.Idx);
                Rt("at");
                break;
            case E.Field f:
                Field(f, false);
                break;
            case E.Slice s:
                Expr(s.Obj);
                Expr(s.Lo);
                Expr(s.Hi);
                Rt("slice");
                break;
            case E.Range r:
                Expr(r.Lo);
                Expr(r.Hi);
                Rt("range");
                break;
            default: throw new InvalidDataException("不支持的 Wasm 表达式 " + e.GetType().Name);
        }
    }
    private void Assign(HirAssign a)
    {
        bool local = a.Target is E.LocalRef;
        switch (a.Target)
        {
            case E.LocalRef v:
                Key(v.Name);
                break;
            case E.Field f:
                Expr(f.Obj);
                Key(f.Name);
                Rt("text");
                break;
            case E.Index i:
                Expr(i.Obj);
                Expr(i.Idx);
                break;
            default: throw new InvalidDataException("不支持此赋值位置");
        }
        if (a.Op != AssignOp.Assign)
        {
            int key = Save(), obj = local ? -1 : Save();
            if (!local) Get(obj);
            Get(key);
            Key(a.Op switch
            {
                AssignOp.AddAssign => "+=",
                AssignOp.SubAssign => "-",
                AssignOp.MulAssign => "*",
                AssignOp.DivAssign => "/",
                _ => throw new InvalidDataException("未知运算")
            });
            if (!local) Get(obj);
            Get(key);
            Rt(local ? "get" : "at");
        }
        Expr(a.Rhs);
        if (a.Op != AssignOp.Assign) Rt("binary");
        Rt(local ? "assign" : "put");
    }
    private void LoopHead()
    {
        Rt("mark");
        int mark = Save();
        code.Emit(2, 64, 3, 64);
        Get(mark);
        Rt("reclaim");
        code.Add(26);
    }

    // 仅对只读行投影。遇到取址、遮蔽、字段写入或未知调用时保留普通迭代。
    private bool Project(S.ForIn loop)
    {
        List<string> fields = [];
        bool Pure(E? e)
        {
            if (e is E.Field { Obj: E.LocalRef local } f && local.Name == loop.Variable &&
                ExprType(local) is T.Struct && ExprType(f) is T.Int)
            {
                if (!fields.Contains(f.Name)) fields.Add(f.Name);
                return true;
            }
            return e switch
            {
                E.Lit => true,
                E.Match m => Pure(m.Scrutinee) &&
                    m.Arms.All(a => a.Pat is HirPat.Lit or HirPat.Wild && Pure(a.Body)),
                E.LocalRef l => l.Name != loop.Variable,
                E.Binary b => Pure(b.Lhs) && Pure(b.Rhs),
                E.AndThen b => Pure(b.Lhs) && Pure(b.Rhs),
                E.OrElse b => Pure(b.Lhs) && Pure(b.Rhs),
                E.Unary u => u.Op != UnaryOp.Ref && Pure(u.Expr),
                E.Ctor { Args: [var arg] } => Pure(arg),
                E.Call { Builtin: "err", Args: [var arg] } => Pure(arg),
                _ => false,
            };
        }
        bool Safe(S s) => s switch
        {
            S.If b => Pure(b.Cond) && b.Then.All(Safe) && b.Els.All(Safe),
            S.Assign a => a.Value.Target is E.LocalRef && ExprType(a.Value.Target) is T.Int && Pure(a.Value.Rhs),
            S.Let l => l.Value.Name != loop.Variable && Pure(l.Value.Init),
            S.Return r => Pure(r.Val),
            S.Break or S.Continue => true,
            _ => false,
        };
        if (ExprType(loop.Iter) is not T.Slice || !loop.Body.All(Safe) || fields.Count == 0) return false;
        Key(string.Join(",", fields));
        Rt("project");
        int ptr = Save();
        Get(ptr);
        Get(ptr);
        code.Emit(40, 2, 0, 106);
        int limit = Save();
        LoopHead();
        Get(ptr);
        Get(limit);
        code.Emit(70, 13, 1);
        foreach (string name in fields)
        {
            Get(ptr);
            code.Emit(40, 2);
            code.Index((rowFields.Count + 1) * 4);
            rowFields[name] = Save();
        }
        Get(ptr);
        Num(fields.Count * 4);
        code.Emit(106);
        code.Op(33, ptr);
        Num(0); Rt("scope"); code.Add(26);
        Block(loop.Body);
        rowFields.Clear();
        Num(0); Rt("unscope"); code.Add(26);
        code.Emit(12, 0, 11, 11);
        return true;
    }
    private void Block(IReadOnlyList<S> body, int d = 0)
    {
        foreach (var s in body)
        {
            switch (s)
            {
                case S.Let l:
                    Key(l.Value.Name);
                    Expr(l.Value.Init);
                    Rt("define");
                    break;
                case S.Assign a:
                    Assign(a.Value);
                    break;
                case S.Eval e:
                    Expr(e.Expr);
                    break;
                case S.Return r:
                    Expr(r.Val);
                    code.Add(15);
                    continue;
                case S.If b:
                    Expr(b.Cond);
                    code.Emit(65, 2, 70);
                    Rt("scope");
                    code.Emit(4, 64);
                    Block(b.Then, d + 1);
                    code.Add(5);
                    Block(b.Els, d + 1);
                    code.Add(11);
                    Num(0); Rt("unscope"); code.Add(26);
                    continue;
                case S.While w:
                    LoopHead();
                    Expr(w.Cond);
                    code.Emit(65, 2, 70);
                    code.Emit(69, 13, 1);
                    Num(0); Rt("scope"); code.Add(26);
                    Block(w.Body);
                    Num(0); Rt("unscope"); code.Add(26);
                    code.Emit(12, 0, 11, 11);
                    continue;
                case S.ForIn f:
                    Expr(f.Iter);
                    if (Project(f)) continue;
                    string? accum = f.Body is [S.Assign
                    {
                        Value:
                        {
                            Op: AssignOp.AddAssign, Target: E.LocalRef dst, Rhs: E.LocalRef src
                        }
                    }] && src.Name == f.Variable && dst.Name != f.Variable ? dst.Name : null;
                    if (accum != null)
                    {
                        int source = Save();
                        Get(source);
                        Key(accum);
                        Rt("sum");
                        code.Emit(69, 4, 64);
                        Get(source);
                    }
                    Rt("iter");
                    int it = Save();
                    LoopHead();
                    Get(it);
                    Rt("advance");
                    code.Emit(69, 13, 1);
                    Num(0); Rt("scope"); code.Add(26);
                    Key(f.Variable);
                    Get(it);
                    Rt("current");
                    Rt("define");
                    code.Add(26);
                    Block(f.Body);
                    Num(0); Rt("unscope"); code.Add(26);
                    code.Emit(12, 0, 11, 11);
                    if (accum != null) code.Add(11);
                    continue;
                case S.Break:
                    for (int i = 0; i <= d; i++) { Num(0); Rt("unscope"); code.Add(26); }
                    code.Op(12, d + 1);
                    continue;
                case S.Continue:
                    for (int i = 0; i <= d; i++) { Num(0); Rt("unscope"); code.Add(26); }
                    code.Op(12, d);
                    continue;
                case S.Spawn spawn:
                    Symbol(spawn.Func);
                    Rt("get");
                    Seq(spawn.Args);
                    Rt("spawn");
                    break;
                case S.FnStmt fn:
                    Declare(fn.Func);
                    break;
                default: throw new InvalidDataException("不支持此 Wasm 语句");
            }
            code.Add(26);
        }
    }
    private void Finish()
    {
        var body = new Bytes{
1};
        body.Index(locals);
        body.Add(127);
        body.AddRange(code);
        body.Emit(65, 0, 11);
        bodies.Add(body);
    }
    private void Function(IEnumerable<HirParam> args, IReadOnlyList<S> body, string? host = null)
    {
        var outer = code;
        var saved = locals;
        code = [];
        locals = 0;
        int i = 0;
        foreach (var p in args)
        {
            Key(p.Name);
            Num(i++);
            Rt("param");
            code.Add(26);
        }
        if (host is not null)
        {
            Key(host);
            Num(i);
            Rt("host");
            code.Add(15);
        }
        else Block(body);
        Finish();
        code = outer;
        locals = saved;
        Num(bodies.Count - 1);
        Rt("closure");
    }
    private void Declare(HirFn f)
    {
        if (f.Recv != null)
        {
            if (f.Recv.TypeId is not
                {
                }
             id || analysis.Types.Data(id) is not T.Struct s) throw new InvalidDataException("不支持此接收者");
            Key(analysis.Types.GetStruct(s.Def).Name + "." + f.Name);
            Function(f.Params.Prepend(f.Recv), f.Body);
        }
        else
        {
            Key(f.Name);
            Function(f.Params, f.Body, f.IsExtern ? f.ExternHost + "." + f.Name : null);
        }
        Rt("define");
    }
    public byte[] Generate()
    {
        Rt("reset");
        code.Add(26);
        foreach (var f in prog.Fns)
        {
            Declare(f);
            code.Add(26);
        }
        foreach (var g in prog.Globals)
        {
            Key(g.Name);
            Expr(g.Init);
            Rt("define");
            code.Add(26);
        }
        Key("main");
        Rt("get");
        Rt("enter0");
        Invoke();
        code.Add(26);
        Finish();
        if (data.Count > 65536) throw new InvalidDataException("Wasm 常量区超过 64 KiB");
        var mod = new Bytes{
0,97,115,109,1,0,0,0};
        void Section(byte tag, Bytes bytes)
        {
            mod.Add(tag);
            mod.Blob(bytes);
        }
        var types = new Bytes { 7 };
        for (byte i = 0; i < 4; i++)
        {
            types.Emit(96, i);
            for (int j = 0; j < i; j++) types.Add(127);
            types.Emit(1, 127);
        }
        types.Emit(96, 1, 127, 1, 126, 96, 1, 126, 1, 127, 96, 3, 127, 127, 127, 1, 126);
        Section(1, types);
        var imports = new Bytes();
        imports.Index(Abi.Length + 2);
        void Import(string key, params byte[] desc)
        {
            imports.Blob("lang"u8.ToArray());
            imports.Blob(Encoding.UTF8.GetBytes(key));
            imports.AddRange(desc);
        }
        foreach (string a in Abi) Import(a[1..], 0, (byte)(a[0] - '0'));
        Import("memory", 2, 0, 1);
        Import("pool", 3, 127, 0);
        Section(2, imports);
        int n = bodies.Count;
        var funcs = new Bytes();
        funcs.Index(n);
        funcs.AddRange(new byte[n]);
        Section(3, funcs);
        var table = new Bytes{
1,112,0};
        table.Index(n);
        Section(4, table);
        var exports = new Bytes{
1};
        exports.Blob("main"u8.ToArray());
        exports.Op(0, Abi.Length + n - 1);
        Section(7, exports);
        var elem = new Bytes{
1,0,65,0,11};
        elem.Index(n);
        for (int i = 0; i < n; i++) elem.Index(Abi.Length + i);
        Section(9, elem);
        var functions = new Bytes();
        functions.Index(n);
        foreach (var b in bodies) functions.Blob(b);
        Section(10, functions);
        var constants = new Bytes{
1,0,35,0,11};
        constants.Blob(data);
        Section(11, constants);
        return mod.ToArray();
    }
}
