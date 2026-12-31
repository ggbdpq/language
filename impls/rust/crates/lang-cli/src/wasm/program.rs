//! 可执行程序以 Wasm 函数表表示闭包入口，以 i32 表示运行时值。
use super::*;
use lang_core::SymbolId;
use lang_hir::{HirAssign, HirLit, HirMatchArm, HirParam};
const ABI: &str = "0reset 0list 0dict 1reference 1float 1text 1get 1arg 1closure 1leave 1iter 1advance 1current 1failed 1scope 1unscope 2define 2assign 2append 2at 2field 2variant 2tag 2payload 2range 2unary 2builtin 2enter 2method 3put 3binary 3slice 0mark 1reclaim 1array 2sum 2param 1snapshot 1enter0 2enter1 3enter2 2method1 3method2 1builtin0 2builtin1 3builtin2 1variant0 2variant1 3variant2 4unbox_int 5box_int 6int_slot 2row 3member 3slot 2project 2host 2spawn 1pending 0resume";

struct Program<'a> {
    a: &'a Analysis,
    imports: HashMap<&'static str, u8>,
    offsets: HashMap<String, usize>,
    data: Vec<u8>,
    bodies: Vec<Vec<u8>>,
    code: Vec<u8>,
    locals: usize,
    row_fields: HashMap<String, usize>,
}
impl Program<'_> {
    fn emit(&mut self, b: &[u8]) {
        self.code.extend(b)
    }
    fn rt(&mut self, key: &str) {
        self.emit(&[16, self.imports[key]])
    }
    fn num(&mut self, mut n: usize) {
        self.code.push(65);
        while n >= 64 {
            self.code.push(128 | (n as u8));
            n >>= 7;
        }
        self.code.push(n as u8)
    }
    fn key(&mut self, s: &str) {
        let n = *self.offsets.entry(s.to_string()).or_insert_with(|| {
            let pos = self.data.len();
            self.data.extend((s.len() as u32).to_le_bytes());
            self.data.extend(s.as_bytes());
            pos
        });
        self.num(n)
    }
    fn sym(&mut self, id: Option<SymbolId>) -> Res<()> {
        let name = &self.a.symbols.get(id.ok_or("缺少符号")?).name;
        self.key(name);
        Ok(())
    }
    fn get(&mut self, n: usize) {
        self.code.push(32);
        index(&mut self.code, n)
    }
    fn save(&mut self) -> usize {
        let n = self.locals;
        self.locals += 1;
        self.code.push(33);
        index(&mut self.code, n);
        n
    }
    fn invoke(&mut self) {
        self.emit(&[17, 0, 0]);
        self.rt("leave")
    }
    fn seq(&mut self, items: &[E]) -> Res<()> {
        self.rt("list");
        for x in items {
            self.expr(x)?;
            self.rt("append")
        }
        Ok(())
    }
    fn bind(&mut self, p: &HirPat, n: usize) {
        match p {
            HirPat::Bind { name, .. } => {
                self.key(name);
                self.get(n);
                self.rt("define");
                self.code.push(26)
            }
            HirPat::Ctor { subs, .. } => {
                for (i, child) in subs.iter().enumerate() {
                    self.get(n);
                    self.num(i);
                    self.rt("payload");
                    let m = self.save();
                    self.bind(child, m)
                }
            }
            _ => (),
        }
    }
    fn arms(&mut self, arms: &[HirMatchArm]) -> Res<()> {
        let n = self.save();
        for arm in arms {
            match &arm.pat {
                HirPat::Lit { lit } => {
                    self.key("==");
                    self.get(n);
                    self.literal(lit);
                    self.rt("binary");
                    self.emit(&[65, 2, 70])
                }
                HirPat::Ctor { ctor_sym, .. } => {
                    self.get(n);
                    self.sym(*ctor_sym)?;
                    self.rt("tag")
                }
                _ => self.num(1),
            }
            self.emit(&[4, 127]);
            self.num(0);
            self.rt("scope");
            self.code.push(26);
            self.bind(&arm.pat, n);
            self.expr(&arm.body)?;
            self.rt("unscope");
            self.code.push(5)
        }
        self.code.push(0);
        self.code.extend(std::iter::repeat_n(11, arms.len()));
        Ok(())
    }
    fn field(&mut self, obj: &E, name: &str, raw: bool) -> Res<()> {
        if let Some(&n) = self.row_fields.get(name) {
            self.get(n);
            if raw {
                self.rt("unbox_int")
            }
            return Ok(());
        }
        self.expr(obj)?;
        self.key(name);
        if let Some(T::Struct(def)) = type_of(obj).map(|id| self.a.types.data(id))
            && let Some(pos) = self
                .a
                .types
                .struct_def(*def)
                .fields
                .iter()
                .position(|f| f.name == name)
        {
            self.num(pos);
            self.rt(if raw { "int_slot" } else { "slot" });
        } else {
            self.rt("field");
            if raw {
                self.rt("unbox_int")
            }
        }
        Ok(())
    }
    fn int_op(&self, e: &E) -> Option<u8> {
        let E::Binary { lhs, rhs, op, .. } = e else {
            return None;
        };
        let int = |x: &E| matches!(type_of(x).map(|id| self.a.types.data(id)), Some(T::Int));
        if !int(lhs) || !int(rhs) || matches!(op, B::Div | B::Rem) {
            return None;
        }
        int_opcode(op)
    }
    fn integer(&mut self, e: &E) -> Res<()> {
        match e {
            E::Lit(l) if matches!(l.kind, LitKind::Int) => constant(&mut self.code, 66, l.i64),
            E::Field { obj, name, .. } => self.field(obj, name, true)?,
            E::Binary { lhs, rhs, .. } if self.int_op(e).is_some() => {
                self.integer(lhs)?;
                self.integer(rhs)?;
                self.code.push(self.int_op(e).unwrap());
            }
            _ => {
                self.expr(e)?;
                self.rt("unbox_int")
            }
        }
        Ok(())
    }
    fn literal(&mut self, l: &HirLit) {
        match l.kind {
            LitKind::Int => {
                if (-(1 << 30)..(1 << 30)).contains(&l.i64) {
                    constant(&mut self.code, 65, l.i64 - (1 << 30));
                } else {
                    constant(&mut self.code, 66, l.i64);
                    self.rt("box_int")
                }
            }
            LitKind::Float => {
                self.key(&l.f64.to_string());
                self.rt("float")
            }
            LitKind::Str => {
                self.key(&l.s);
                self.rt("text")
            }
            LitKind::Bool => self.num(1 + l.b as usize),
        }
    }
    fn call_args(&mut self, kind: &str, recv: Option<&E>, args: &[E]) -> Res<()> {
        let n = args.len() + usize::from(recv.is_some());
        if n > 2 {
            self.rt("list");
        }
        for (i, x) in recv.into_iter().chain(args).enumerate() {
            self.expr(x)?;
            if n > 2 {
                self.rt("append");
            } else if i + 1 < n {
                self.rt("snapshot");
            }
        }
        if n > 2 {
            self.rt(kind);
        } else {
            self.rt(&format!("{kind}{n}"));
        }
        Ok(())
    }
    fn expr(&mut self, e: &E) -> Res<()> {
        match e {
            E::Lit(l) => self.literal(l),
            E::LocalRef { name, .. } | E::FnRef { name, .. } => {
                self.key(name);
                self.rt("get")
            }
            E::FnLit { params, body, .. } => self.function(None, params, body, None)?,
            E::Ctor { ctor_sym, args, .. } => {
                self.sym(*ctor_sym)?;
                self.call_args("variant", None, args)?
            }
            E::Call {
                builtin: Some(k),
                args,
                ..
            } => {
                self.key(k);
                if k == "recv" {
                    self.expr(&args[0])?;
                    let ch = self.save();
                    self.emit(&[3, 64]);
                    self.get(ch);
                    self.rt("pending");
                    self.emit(&[4, 64]);
                    self.rt("resume");
                    self.invoke();
                    self.emit(&[26, 12, 1, 11, 11]);
                    self.get(ch);
                    self.rt("builtin1");
                } else {
                    self.call_args("builtin", None, args)?;
                }
            }
            E::Call {
                func, callee, args, ..
            } => {
                if let Some(f) = callee {
                    self.expr(f)?
                } else {
                    self.sym(*func)?;
                    self.rt("get")
                }
                self.call_args("enter", None, args)?;
                self.invoke()
            }
            E::MethodCall {
                method, recv, args, ..
            } => {
                self.sym(*method)?;
                self.call_args("method", Some(recv), args)?;
                self.invoke()
            }
            E::Try { expr, .. } => {
                self.expr(expr)?;
                let n = self.save();
                self.get(n);
                self.rt("failed");
                self.emit(&[4, 64]);
                self.get(n);
                self.emit(&[15, 11]);
                self.get(n);
                self.num(0);
                self.rt("payload")
            }
            E::Unary {
                op: UnaryOp::Ref,
                expr,
                ..
            } if matches!(expr.as_ref(), E::LocalRef { .. }) => {
                if let E::LocalRef { name, .. } = expr.as_ref() {
                    self.key(name);
                    self.rt("reference")
                }
            }
            E::Unary { op, expr, .. } => {
                self.key(match op {
                    UnaryOp::Neg => "-",
                    UnaryOp::Ref => "&",
                    UnaryOp::Not => "!",
                });
                self.expr(expr)?;
                self.rt("unary")
            }
            E::Binary { lhs, rhs, op, .. } => {
                if let Some(byte) = self.int_op(e) {
                    self.integer(lhs)?;
                    self.integer(rhs)?;
                    self.code.push(byte);
                    if byte < 0x60 {
                        self.emit(&[65, 1, 106]);
                    } else {
                        self.rt("box_int");
                    }
                    return Ok(());
                }
                self.key(match op {
                    B::Add => "+",
                    B::Sub => "-",
                    B::Mul => "*",
                    B::Div => "/",
                    B::Rem => "%",
                    B::Eq => "==",
                    B::Ne => "!=",
                    B::Lt => "<",
                    B::Le => "<=",
                    B::Gt => ">",
                    B::Ge => ">=",
                    B::BitAnd => "&",
                    B::BitOr => "|",
                    B::BitXor => "^",
                    B::Shl => "<<",
                    B::Shr => ">>",
                });
                self.expr(lhs)?;
                self.expr(rhs)?;
                self.rt("binary")
            }
            E::AndThen { lhs, rhs, .. } | E::OrElse { lhs, rhs, .. } => {
                self.expr(lhs)?;
                self.emit(&[65, 2, 70]);
                self.emit(&[4, 127]);
                if matches!(e, E::AndThen { .. }) {
                    self.expr(rhs)?;
                    self.code.push(5);
                    self.num(1)
                } else {
                    self.num(2);
                    self.code.push(5);
                    self.expr(rhs)?
                }
                self.code.push(11)
            }
            E::Match {
                scrutinee, arms, ..
            } => {
                self.expr(scrutinee)?;
                self.arms(arms)?
            }
            E::MapLit { items, .. } => {
                self.rt("dict");
                for p in items {
                    self.expr(&p.key)?;
                    self.expr(&p.val)?;
                    self.rt("put")
                }
            }
            E::StructLit {
                struct_sym, fields, ..
            } => {
                self.sym(*struct_sym)?;
                self.num(fields.len());
                self.rt("row");
                for (k, v) in fields {
                    self.key(k);
                    self.expr(v)?;
                    self.rt("member")
                }
            }
            E::ArrayLit { elems, .. } => {
                self.seq(elems)?;
                self.rt("array");
            }
            E::Index { obj, idx, .. } => {
                self.expr(obj)?;
                self.expr(idx)?;
                self.rt("at")
            }
            E::Field { obj, name, .. } => self.field(obj, name, false)?,
            E::Range { lo, hi, .. } => {
                self.expr(lo)?;
                self.expr(hi)?;
                self.rt("range")
            }
            E::Slice { obj, lo, hi, .. } => {
                self.expr(obj)?;
                self.expr(lo)?;
                self.expr(hi)?;
                self.rt("slice")
            }
            E::BuiltinRef { .. } => return Err("不支持将内建函数作为值".into()),
        };
        Ok(())
    }
    fn assign(&mut self, s: &HirAssign) -> Res<()> {
        let local = match s.target.as_ref() {
            E::LocalRef { name, .. } => {
                self.key(name);
                true
            }
            E::Field { obj, name, .. } => {
                self.expr(obj)?;
                self.key(name);
                self.rt("text");
                false
            }
            E::Index { obj, idx, .. } => {
                self.expr(obj)?;
                self.expr(idx)?;
                false
            }
            _ => return Err("不支持此赋值目标".into()),
        };
        if s.op != A::Assign {
            let k = self.save();
            let obj = (!local).then(|| self.save());
            if let Some(o) = obj {
                self.get(o)
            }
            self.get(k);
            self.key(match s.op {
                A::AddAssign => "+=",
                A::SubAssign => "-",
                A::MulAssign => "*",
                A::DivAssign => "/",
                A::Assign => unreachable!(),
            });
            if let Some(o) = obj {
                self.get(o)
            }
            self.get(k);
            self.rt(if local { "get" } else { "at" })
        }
        self.expr(&s.rhs)?;
        if s.op != A::Assign {
            self.rt("binary")
        }
        self.rt(if local { "assign" } else { "put" });
        Ok(())
    }
    fn loop_head(&mut self) {
        self.rt("mark");
        let base = self.save();
        self.emit(&[2, 64, 3, 64]);
        self.get(base);
        self.rt("reclaim");
        self.code.push(26);
    }

    // 仅对只读行投影。取址、遮蔽、字段写入或未知调用均保留普通迭代。
    fn pure(&self, e: &E, row: &str, fields: &mut Vec<String>) -> bool {
        match e {
            E::Lit(_) => true,
            E::LocalRef { name, .. } => name != row,
            E::Binary { lhs, rhs, .. }
            | E::AndThen { lhs, rhs, .. }
            | E::OrElse { lhs, rhs, .. } => {
                self.pure(lhs, row, fields) && self.pure(rhs, row, fields)
            }
            E::Unary { op, expr, .. } => *op != UnaryOp::Ref && self.pure(expr, row, fields),
            E::Field { obj, name, .. }
                if matches!(&**obj, E::LocalRef{name,..} if name == row)
                    && matches!(
                        type_of(obj).map(|id| self.a.types.data(id)),
                        Some(T::Struct(_))
                    )
                    && matches!(type_of(e).map(|id| self.a.types.data(id)), Some(T::Int)) =>
            {
                if !fields.contains(name) {
                    fields.push(name.clone())
                }
                true
            }
            E::Match {
                scrutinee, arms, ..
            } => {
                self.pure(scrutinee, row, fields)
                    && arms.iter().all(|a| {
                        matches!(a.pat, HirPat::Lit { .. } | HirPat::Wild)
                            && self.pure(&a.body, row, fields)
                    })
            }
            E::Ctor { args, .. } => args.len() == 1 && self.pure(&args[0], row, fields),
            E::Call {
                builtin: Some(key),
                args,
                ..
            } if key == "err" => args.len() == 1 && self.pure(&args[0], row, fields),
            _ => false,
        }
    }
    fn safe_rows(&self, body: &[S], row: &str, fields: &mut Vec<String>) -> bool {
        body.iter().all(|s| match s {
            S::If {
                cond, then, els, ..
            } => {
                self.pure(cond, row, fields)
                    && self.safe_rows(then, row, fields)
                    && self.safe_rows(els, row, fields)
            }
            S::Assign(a) => {
                matches!(&*a.target, E::LocalRef { .. })
                    && matches!(
                        type_of(&a.target).map(|id| self.a.types.data(id)),
                        Some(T::Int)
                    )
                    && self.pure(&a.rhs, row, fields)
            }
            S::Let(l) => l.name != row && self.pure(&l.init, row, fields),
            S::Return { val: Some(v), .. } => self.pure(v, row, fields),
            S::Break { .. } | S::Continue { .. } => true,
            _ => false,
        })
    }
    fn project(&mut self, iter: &E, row: &str, body: &[S]) -> Res<bool> {
        let mut fields = vec![];
        if !matches!(
            type_of(iter).map(|id| self.a.types.data(id)),
            Some(T::Slice(_))
        ) || !self.safe_rows(body, row, &mut fields)
            || fields.is_empty()
        {
            return Ok(false);
        }
        self.key(&fields.join(","));
        self.rt("project");
        let ptr = self.save();
        self.get(ptr);
        self.get(ptr);
        self.emit(&[40, 2, 0, 106]);
        let limit = self.save();
        self.loop_head();
        self.get(ptr);
        self.get(limit);
        self.emit(&[70, 13, 1]);
        for (n, name) in fields.into_iter().enumerate() {
            self.get(ptr);
            self.emit(&[40, 2]);
            index(&mut self.code, (n + 1) * 4);
            let local = self.save();
            self.row_fields.insert(name, local);
        }
        self.get(ptr);
        self.num(self.row_fields.len() * 4);
        self.emit(&[106, 33]);
        index(&mut self.code, ptr);
        self.num(0);
        self.rt("scope");
        self.code.push(26);
        self.block(body, 0)?;
        self.row_fields.clear();
        self.num(0);
        self.rt("unscope");
        self.emit(&[26, 12, 0, 11, 11]);
        Ok(true)
    }
    fn block(&mut self, stmts: &[S], d: usize) -> Res<()> {
        for s in stmts {
            match s {
                S::Let(l) => {
                    self.key(&l.name);
                    self.expr(&l.init)?;
                    self.rt("define")
                }
                S::Eval { expr, .. } => self.expr(expr)?,
                S::Assign(a) => self.assign(a)?,
                S::Return { val, .. } => {
                    if let Some(v) = val {
                        self.expr(v)?
                    } else {
                        self.num(0)
                    }
                    self.code.push(15);
                    continue;
                }
                S::If {
                    cond, then, els, ..
                } => {
                    self.expr(cond)?;
                    self.emit(&[65, 2, 70]);
                    self.rt("scope");
                    self.emit(&[4, 64]);
                    self.block(then, d + 1)?;
                    self.code.push(5);
                    self.block(els, d + 1)?;
                    self.code.push(11);
                    self.num(0);
                    self.rt("unscope");
                    self.code.push(26);
                    continue;
                }
                S::While { cond, body, .. } => {
                    self.loop_head();
                    self.expr(cond)?;
                    self.emit(&[65, 2, 70]);
                    self.emit(&[69, 13, 1]);
                    self.num(0);
                    self.rt("scope");
                    self.code.push(26);
                    self.block(body, 0)?;
                    self.num(0);
                    self.rt("unscope");
                    self.code.push(26);
                    self.emit(&[12, 0, 11, 11]);
                    continue;
                }
                S::ForIn {
                    variable,
                    iter,
                    body,
                    ..
                } => {
                    self.expr(iter)?;
                    if self.project(iter, variable, body)? {
                        continue;
                    }
                    let mut guarded = false;
                    if let [S::Assign(a)] = body.as_slice()
                        && a.op == A::AddAssign
                        && let (E::LocalRef { name: dst, .. }, E::LocalRef { name: src, .. }) =
                            (a.target.as_ref(), a.rhs.as_ref())
                        && src == variable
                        && dst != variable
                    {
                        let input = self.save();
                        self.get(input);
                        self.key(dst);
                        self.rt("sum");
                        self.emit(&[69, 4, 64]);
                        self.get(input);
                        guarded = true;
                    }
                    self.rt("iter");
                    let it = self.save();
                    self.loop_head();
                    self.get(it);
                    self.rt("advance");
                    self.emit(&[69, 13, 1]);
                    self.num(0);
                    self.rt("scope");
                    self.code.push(26);
                    self.key(variable);
                    self.get(it);
                    self.rt("current");
                    self.rt("define");
                    self.code.push(26);
                    self.block(body, 0)?;
                    self.num(0);
                    self.rt("unscope");
                    self.code.push(26);
                    self.emit(&[12, 0, 11, 11]);
                    if guarded {
                        self.code.push(11);
                    }
                    continue;
                }
                S::Break { .. } | S::Continue { .. } => {
                    for _ in 0..=d {
                        self.num(0);
                        self.rt("unscope");
                        self.code.push(26);
                    }
                    self.code.push(12);
                    index(
                        &mut self.code,
                        d + usize::from(matches!(s, S::Break { .. })),
                    );
                    continue;
                }
                S::Spawn { func, args, .. } => {
                    self.sym(*func)?;
                    self.rt("get");
                    self.seq(args)?;
                    self.rt("spawn")
                }
                S::FnStmt { func, .. } => self.declare(func)?,
            }
            self.code.push(26)
        }
        Ok(())
    }
    fn finish(&mut self) {
        let mut b = vec![1];
        index(&mut b, self.locals);
        b.push(127);
        b.append(&mut self.code);
        b.extend([65, 0, 11]);
        self.bodies.push(b)
    }
    fn function(
        &mut self,
        recv: Option<&HirParam>,
        params: &[HirParam],
        body: &[S],
        host: Option<String>,
    ) -> Res<()> {
        let outer = std::mem::take(&mut self.code);
        let saved = std::mem::take(&mut self.locals);
        for (i, p) in recv.into_iter().chain(params).enumerate() {
            self.key(&p.name);
            self.num(i);
            self.rt("param");
            self.code.push(26)
        }
        if let Some(key) = host {
            self.key(&key);
            self.num(params.len());
            self.rt("host");
            self.code.push(15);
        } else {
            self.block(body, 0)?;
        }
        self.finish();
        self.code = outer;
        self.locals = saved;
        self.num(self.bodies.len() - 1);
        self.rt("closure");
        Ok(())
    }
    fn declare(&mut self, f: &HirFn) -> Res<()> {
        if let Some(r) = &f.recv {
            let T::Struct(def) = self.a.types.data(r.type_id.ok_or("缺少接收者类型")?)
            else {
                return Err("无效方法接收者".into());
            };
            self.key(&format!(
                "{}.{}",
                self.a.types.struct_def(*def).name,
                f.name
            ))
        } else {
            self.key(&f.name)
        }
        let host = f.is_extern.then(|| format!("{}.{}", f.extern_host, f.name));
        self.function(f.recv.as_ref(), &f.params, &f.body, host)?;
        self.rt("define");
        Ok(())
    }
}
pub(super) fn generate(prog: &HirProg, a: &Analysis) -> Res<Vec<u8>> {
    let mut module = vec![0, 97, 115, 109, 1, 0, 0, 0];
    let mut types = vec![7];
    for i in 0..4u8 {
        types.extend([96, i]);
        types.extend(std::iter::repeat_n(127, i as usize));
        types.extend([1, 127])
    }
    types.extend([
        96, 1, I32, 1, I64, 96, 1, I64, 1, I32, 96, 3, I32, I32, I32, 1, I64,
    ]);
    section(&mut module, 1, &types);
    let count = ABI.split_whitespace().count();
    let mut imports = vec![];
    index(&mut imports, count + 2);
    let mut ids = HashMap::new();
    for (i, item) in ABI.split_whitespace().enumerate() {
        ids.insert(&item[1..], i as u8);
        blob(&mut imports, b"lang");
        blob(&mut imports, &item.as_bytes()[1..]);
        imports.extend([0, item.as_bytes()[0] - b'0'])
    }
    blob(&mut imports, b"lang");
    blob(&mut imports, b"memory");
    imports.extend([2, 0, 1]);
    blob(&mut imports, b"lang");
    blob(&mut imports, b"pool");
    imports.extend([3, 127, 0]);
    section(&mut module, 2, &imports);
    let mut p = Program {
        a,
        imports: ids,
        offsets: HashMap::new(),
        data: vec![],
        bodies: vec![],
        code: vec![],
        locals: 0,
        row_fields: HashMap::new(),
    };
    p.rt("reset");
    p.code.push(26);
    for f in &prog.fns {
        p.declare(f)?;
        p.code.push(26)
    }
    for g in &prog.globals {
        p.key(&g.name);
        p.expr(&g.init)?;
        p.rt("define");
        p.code.push(26)
    }
    p.key("main");
    p.rt("get");
    p.rt("enter0");
    p.invoke();
    p.code.push(26);
    p.finish();
    if p.data.len() > 65536 {
        return Err("Wasm 常量区超过 64 KiB".into());
    }
    let n = p.bodies.len();
    let mut funcs = vec![];
    index(&mut funcs, n);
    funcs.extend(std::iter::repeat_n(0, n));
    section(&mut module, 3, &funcs);
    let mut table = vec![1, 112, 0];
    index(&mut table, n);
    section(&mut module, 4, &table);
    let mut exp = vec![1];
    blob(&mut exp, b"main");
    exp.push(0);
    index(&mut exp, count + n - 1);
    section(&mut module, 7, &exp);
    let mut elem = vec![1, 0, 65, 0, 11];
    index(&mut elem, n);
    let mut bodies = vec![];
    index(&mut bodies, n);
    for (i, b) in p.bodies.iter().enumerate() {
        index(&mut elem, count + i);
        blob(&mut bodies, b)
    }
    section(&mut module, 9, &elem);
    section(&mut module, 10, &bodies);
    let mut data = vec![1, 0, 35, 0, 11];
    blob(&mut data, &p.data);
    section(&mut module, 11, &data);
    Ok(module)
}
