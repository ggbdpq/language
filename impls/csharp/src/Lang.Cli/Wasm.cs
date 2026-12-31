using System.Text;
using Lang.Core;
using Lang.Hir;
using Lang.Semantic;
using Lang.Types;
using E = Lang.Hir.HirExpr;
using S = Lang.Hir.HirStmt;
using T = Lang.Types.TypeData;

namespace Lang.Cli;

// 直接消费保留字段类型与结构化控制流的 HIR。二进制接口见 specs/wasm.md。
internal sealed class Wasm(HirProg program, Analysis analysis)
{
    private const byte I32 = 0x7f, I64 = 0x7e;
    private readonly List<byte> data = [];
    private bool memory;
    private readonly Dictionary<string, int> functions = new(StringComparer.Ordinal);

    internal sealed class Bytes : List<byte>
    {
        public void Emit(params byte[] bytes) => AddRange(bytes);

        public void Index(int value)
        {
            ArgumentOutOfRangeException.ThrowIfNegative(value);
            while (value >= 128)
            {
                Add((byte)(128 | (value & 127)));
                value >>= 7;
            }
            Add((byte)value);
        }

        public void Blob(IReadOnlyCollection<byte> bytes)
        {
            Index(bytes.Count);
            AddRange(bytes);
        }

        public void Op(byte op, int index)
        {
            Add(op);
            Index(index);
        }

        public void Const(byte op, long value)
        {
            Add(op);
            while (value is < -64 or >= 64)
            {
                Add((byte)(128 | (value & 127)));
                value >>= 7;
            }
            Add((byte)(value & 127));
        }
    }

    private T? Type(TypeId? id) => id is null ? null : analysis.Types.Data(id.Value);

    private List<FieldDef> Fields(TypeId? id)
    {
        var type = Type(id);
        if (type is T.Slice slice) type = Type(slice.Elem);
        if (type is T.Struct s)
        {
            var fields = analysis.Types.GetStruct(s.Def).Fields;
            if (fields.Count > 0 && fields.All(f => Type(f.Ty) is T.Int)) return fields;
        }
        throw new InvalidDataException("需要仅含 int 字段的结构体");
    }

    private byte Val(TypeId? id)
    {
        if (Type(id) is T.Int) return I64;
        if (Type(id) is T.Bool) return I32;
        Fields(id);
        memory = true;
        return I32;
    }

    public byte[] Generate()
    {
        try { return Library(); }
        catch (InvalidDataException) when (program.Main is not null)
        {
            return new WasmProgram(program, analysis).Generate();
        }
    }

    private byte[] Library()
    {
        if (program.Globals.Count != 0 || program.Fns.Count == 0)
            throw new InvalidDataException("需要无全局绑定的顶层函数");
        var types = new Bytes();
        var ids = new Bytes();
        var exports = new Bytes();
        var bodies = new Bytes();
        int count = program.Fns.Count;
        types.Index(count);
        ids.Index(count);
        bodies.Index(count);
        for (int i = 0; i < count; i++)
        {
            var fn = program.Fns[i];
            if (fn.IsExtern || fn.Recv != null || fn.TypeParams.Count != 0)
                throw new InvalidDataException("需要非泛型顶层函数");
            functions.Add(fn.Name, i);
        }
        foreach (var fn in program.Fns)
        {
            ids.Index(functions[fn.Name]);
            exports.Blob(Encoding.UTF8.GetBytes(fn.Name));
            exports.Op(0, functions[fn.Name]);
            types.Op(0x60, fn.Params.Count);
            foreach (var p in fn.Params) types.Add(Val(p.TypeId));
            bool result = Type(fn.Ret) is T.Result r && Type(r.Ok) is T.Int && Type(r.Err) is T.Error;
            if (result)
            {
                memory = true;
                types.Emit(2, I64, I32);
            }
            else if (fn.Ret == null) types.Add(0);
            else types.Emit(1, Val(fn.Ret));
            bodies.Blob(Body(fn, result));
        }
        if (data.Count > 65528 || (memory && functions.ContainsKey("memory")))
            throw new InvalidDataException("常量越界或 memory 导出冲突");
        var module = new Bytes { 0, 97, 115, 109, 1, 0, 0, 0 };
        module.Add(1);
        module.Blob(types);
        module.Add(3);
        module.Blob(ids);
        if (memory)
        {
            module.Emit(5, 3, 1, 0, 2);
            exports.Blob("memory"u8.ToArray());
            exports.Emit(2, 0);
            count++;
        }
        var table = new Bytes();
        table.Index(count);
        table.AddRange(exports);
        module.Add(7);
        module.Blob(table);
        module.Add(10);
        module.Blob(bodies);
        if (data.Count > 0)
        {
            var segment = new Bytes { 1, 0, 0x41, 8, 11 };
            segment.Blob(data);
            module.Add(11);
            module.Blob(segment);
        }
        return module.ToArray();
    }

    private Bytes Body(HirFn fn, bool result)
    {
        var code = new Bytes();
        var locals = new List<byte>();
        var slots = new Dictionary<string, int>(StringComparer.Ordinal);
        for (int i = 0; i < fn.Params.Count; i++) slots.Add(fn.Params[i].Name, i);

        int Temp(byte type)
        {
            locals.Add(type);
            return fn.Params.Count + locals.Count - 1;
        }

        // 合并同一记录字段的上下界，保留左侧条件的短路行为。
        bool Outside(E.OrElse test)
        {
            var chain = test.Lhs as E.OrElse;
            if ((chain?.Rhs ?? test.Lhs) is not E.Binary
                { Op: BinaryOp.Lt, Lhs: E.Field { Obj: E.LocalRef a } x, Rhs: E.Lit { Value.Kind: LitKind.Int } lo } ||
                test.Rhs is not E.Binary
                { Op: BinaryOp.Gt, Lhs: E.Field { Obj: E.LocalRef b } y, Rhs: E.Lit { Value.Kind: LitKind.Int } hi } ||
                a.Name != b.Name || x.Name != y.Name || lo.Value.I64 < 0 || hi.Value.I64 < lo.Value.I64)
                return false;
            if (chain != null)
            {
                Expr(chain.Lhs);
                code.Emit(4, I32, 0x41, 1, 5);
            }
            Expr(x);
            code.Const(0x42, lo.Value.I64);
            code.Add(0x7d);
            code.Const(0x42, hi.Value.I64 - lo.Value.I64);
            code.Add(0x56);
            if (chain != null) code.Add(11);
            return true;
        }

        void Expr(E e)
        {
            switch (e)
            {
                case E.Lit { Value.Kind: LitKind.Int } v:
                    code.Const(0x42, v.Value.I64);
                    break;
                case E.Lit { Value.Kind: LitKind.Bool } v:
                    code.Const(0x41, v.Value.B ? 1 : 0);
                    break;
                case E.LocalRef local:
                    code.Op(0x20, slots[local.Name]);
                    break;
                case E.Field field:
                    int index = Fields(HirFacts.TypeOf(field.Obj)).FindIndex(f => f.Name == field.Name);
                    if (index < 0) throw new InvalidDataException("未知字段 " + field.Name);
                    Expr(field.Obj);
                    code.Emit(0x29, 3);
                    code.Index(index * 8);
                    break;
                case E.Unary u when u.Op is UnaryOp.Neg or UnaryOp.Not:
                    if (u.Op == UnaryOp.Neg) code.Const(0x42, 0);
                    Expr(u.Expr);
                    code.Add(u.Op == UnaryOp.Not ? (byte)0x45 : (byte)0x7d);
                    break;
                case E.Binary b:
                    Expr(b.Lhs);
                    Expr(b.Rhs);
                    code.Add(b.Op switch
                    {
                        BinaryOp.Eq when Type(HirFacts.TypeOf(b.Lhs)) is T.Bool => 0x46,
                        BinaryOp.Ne when Type(HirFacts.TypeOf(b.Lhs)) is T.Bool => 0x47,
                        BinaryOp.Eq => 0x51,
                        BinaryOp.Ne => 0x52,
                        BinaryOp.Lt => 0x53,
                        BinaryOp.Gt => 0x55,
                        BinaryOp.Le => 0x57,
                        BinaryOp.Ge => 0x59,
                        BinaryOp.Add => 0x7c,
                        BinaryOp.Sub => 0x7d,
                        BinaryOp.Mul => 0x7e,
                        BinaryOp.Div => 0x7f,
                        BinaryOp.Rem => 0x81,
                        BinaryOp.BitAnd => 0x83,
                        BinaryOp.BitOr => 0x84,
                        BinaryOp.BitXor => 0x85,
                        _ => throw new InvalidDataException("不支持此运算"),
                    });
                    break;
                case E.AndThen andExpr:
                    Expr(andExpr.Lhs);
                    code.Emit(4, I32);
                    Expr(andExpr.Rhs);
                    code.Emit(5, 0x41, 0, 11);
                    break;
                case E.OrElse orExpr:
                    if (Outside(orExpr)) break;
                    Expr(orExpr.Lhs);
                    code.Emit(4, I32, 0x41, 1, 5);
                    Expr(orExpr.Rhs);
                    code.Add(11);
                    break;
                case E.Call { Builtin: "len", Args: [var array] } when Type(HirFacts.TypeOf(array)) is T.Slice:
                    Expr(array);
                    code.Emit(0x28, 2, 0, 0xad);
                    break;
                case E.Call { Func: { } symbol } call when functions.TryGetValue(analysis.Symbols.Get(symbol).Name, out int id):
                    foreach (var arg in call.Args) Expr(arg);
                    code.Op(0x10, id);
                    break;
                case E.Ctor { CtorSym: { } ctor, Args: [var value] } when result:
                    string name = analysis.Symbols.Get(ctor).Name;
                    if (name == "Ok")
                    {
                        Expr(value);
                        code.Const(0x41, 0);
                    }
                    else if (name == "Err" && value is E.Call { Builtin: "err", Args: [E.Lit { Value.Kind: LitKind.Str } msg] })
                    {
                        byte[] raw = Encoding.UTF8.GetBytes(msg.Value.S);
                        code.Const(0x42, 0);
                        code.Const(0x41, data.Count + 8);
                        var size = new byte[4];
                        System.Buffers.Binary.BinaryPrimitives.WriteInt32LittleEndian(size, raw.Length);
                        data.AddRange(size);
                        data.AddRange(raw);
                    }
                    else throw new InvalidDataException("需要 Ok(int) 或 Err(err(字符串常量))");
                    break;
                case E.Try attempt when result:
                    Expr(attempt.Expr);
                    int status = Temp(I32);
                    code.Op(0x22, status);
                    code.Emit(4, 0x40, 0x42, 0);
                    code.Op(0x20, status);
                    code.Emit(15, 11);
                    break;
                case E.Match { Arms: [{ Pat: HirPat.Lit { Value.Kind: LitKind.Bool } flag }, { Pat: HirPat.Wild }] } m:
                    Expr(m.Scrutinee);
                    if (!flag.Value.B) code.Add(0x45);
                    code.Emit(4, Val(HirFacts.TypeOf(m)));
                    Expr(m.Arms[0].Body);
                    code.Add(5);
                    Expr(m.Arms[1].Body);
                    code.Add(11);
                    break;
                default: throw new InvalidDataException("不支持表达式 " + e.GetType().Name);
            }
        }

        void Block(IReadOnlyList<S> stmts, int depth)
        {
            var saved = new Dictionary<string, int>(slots, StringComparer.Ordinal);
            foreach (var s in stmts)
            {
                switch (s)
                {
                    case S.Let(var l):
                        Expr(l.Init);
                        slots[l.Name] = Temp(Val(HirFacts.TypeOf(l.Init) ?? l.Meta.TypeId));
                        code.Op(0x21, slots[l.Name]);
                        break;
                    case S.Assign({ Target: E.LocalRef target } a):
                        int slot = slots[target.Name];
                        if (a.Op != AssignOp.Assign) code.Op(0x20, slot);
                        Expr(a.Rhs);
                        if (a.Op != AssignOp.Assign)
                            code.Add(a.Op switch
                            {
                                AssignOp.AddAssign => 0x7c,
                                AssignOp.SubAssign => 0x7d,
                                AssignOp.MulAssign => 0x7e,
                                AssignOp.DivAssign => 0x7f,
                                _ => throw new InvalidDataException("不支持赋值"),
                            });
                        code.Op(0x21, slot);
                        break;
                    case S.Return ret:
                        if (ret.Val != null) Expr(ret.Val);
                        code.Add(15);
                        break;
                    case S.If branch:
                        Expr(branch.Cond);
                        code.Emit(4, 0x40);
                        Block(branch.Then, depth + 1);
                        code.Add(5);
                        Block(branch.Els, depth + 1);
                        code.Add(11);
                        break;
                    case S.ForIn loop when Type(HirFacts.TypeOf(loop.Iter)) is T.Slice:
                        int stride = Fields(HirFacts.TypeOf(loop.Iter)).Count * 8;
                        int row = Temp(I32), left = Temp(I32);
                        Expr(loop.Iter);
                        code.Op(0x22, row);
                        code.Emit(0x28, 2, 0);
                        code.Op(0x21, left);
                        code.Op(0x20, row);
                        code.Emit(0x41, 8, 0x6a);
                        code.Op(0x21, row);
                        code.Emit(2, 0x40);
                        code.Op(0x20, left);
                        code.Emit(0x45, 13, 0, 3, 0x40, 2, 0x40);
                        var outer = new Dictionary<string, int>(slots, StringComparer.Ordinal);
                        slots[loop.Variable] = row;
                        Block(loop.Body, 0);
                        slots = outer;
                        code.Add(11);
                        code.Op(0x20, row);
                        code.Const(0x41, stride);
                        code.Add(0x6a);
                        code.Op(0x21, row);
                        code.Op(0x20, left);
                        code.Emit(0x41, 1, 0x6b);
                        code.Op(0x22, left);
                        code.Emit(13, 0, 11, 11);
                        break;
                    case S.Continue: code.Op(12, depth); break;
                    case S.Break: code.Op(12, depth + 2); break;
                    default: throw new InvalidDataException("不支持语句 " + s.GetType().Name);
                }
            }
            slots = saved;
        }

        for (int i = 0; i < fn.Params.Count; i++)
        {
            if (Type(fn.Params[i].TypeId) is not T.Bool) continue;
            code.Op(0x20, i);
            code.Emit(0x45, 0x45);
            code.Op(0x21, i);
        }
        Block(fn.Body, 0);
        if (fn.Ret != null) code.Add(0);
        code.Add(11);
        var body = new Bytes();
        body.Index(locals.Count);
        foreach (byte type in locals) body.Emit(1, type);
        body.AddRange(code);
        return body;
    }
}
