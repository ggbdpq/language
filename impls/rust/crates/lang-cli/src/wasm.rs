//! 从本地带类型的 HIR 生成独立函数库或可执行模块，在降低到无类型操作数栈前计算字段布局。
use lang_core::TypeId;
use lang_hir::{
    AssignOp as A, BinaryOp as B, HirExpr as E, HirFn, HirPat, HirProg, HirStmt as S, LitKind,
    UnaryOp, type_of,
};
use lang_semantic::Analysis;
use lang_types::TypeData as T;
use std::collections::HashMap;

const I32: u8 = 0x7f;
const I64: u8 = 0x7e;
type Res<T> = Result<T, String>;

fn index(buf: &mut Vec<u8>, mut n: usize) {
    while n >= 128 {
        buf.push((n as u8) | 128);
        n >>= 7;
    }
    buf.push(n as u8);
}
fn blob(buf: &mut Vec<u8>, payload: &[u8]) {
    index(buf, payload.len());
    buf.extend(payload);
}
fn section(buf: &mut Vec<u8>, id: u8, bytes: &[u8]) {
    buf.push(id);
    blob(buf, bytes);
}
fn fields(a: &Analysis, id: Option<TypeId>) -> Res<Vec<String>> {
    let mut t = a.types.data(id.ok_or("缺少记录类型")?);
    if let T::Slice(elem) = t {
        t = a.types.data(*elem);
    }
    if let T::Struct(def) = t {
        let fields = &a.types.struct_def(*def).fields;
        if !fields.is_empty() && fields.iter().all(|f| matches!(a.types.data(f.ty), T::Int)) {
            return Ok(fields.iter().map(|f| f.name.clone()).collect());
        }
    }
    Err(format!("需要仅含 int 字段的结构体，得到 {t:?}"))
}
fn val(a: &Analysis, id: Option<TypeId>) -> Res<u8> {
    match a.types.data(id.ok_or("缺少 Wasm 值类型")?) {
        T::Int => Ok(I64),
        T::Bool => Ok(I32),
        _ => {
            fields(a, id)?;
            Ok(I32)
        }
    }
}

struct Function<'a> {
    a: &'a Analysis,
    prog: &'a HirProg,
    data: &'a mut Vec<u8>,
    result: bool,
    params: usize,
    locals: Vec<u8>,
    slots: HashMap<String, usize>,
    code: Vec<u8>,
}
impl Function<'_> {
    fn temp(&mut self, t: u8) -> usize {
        let slot = self.params + self.locals.len();
        self.locals.push(t);
        slot
    }
    fn slot(&self, name: &str) -> Res<usize> {
        self.slots
            .get(name)
            .copied()
            .ok_or_else(|| format!("未知局部变量 {name}"))
    }
    fn op(&mut self, byte: u8, i: usize) {
        self.code.push(byte);
        index(&mut self.code, i);
    }
    fn constant(&mut self, byte: u8, mut n: i64) {
        self.code.push(byte);
        while !(-64..64).contains(&n) {
            self.code.push((n as u8) | 128);
            n >>= 7;
        }
        self.code.push((n as u8) & 127);
    }
    // 同一局部记录的 x < lo || x > hi 可以用无符号减法比较，前缀仍短路。
    fn outside(&mut self, left: &E, right: &E) -> Res<bool> {
        fn bound(e: &E, test: B) -> Option<(&E, &str, &str, i64)> {
            let E::Binary { op, lhs, rhs, .. } = e else {
                return None;
            };
            let E::Field { obj, name, .. } = lhs.as_ref() else {
                return None;
            };
            let E::LocalRef { name: local, .. } = obj.as_ref() else {
                return None;
            };
            let E::Lit(lit) = rhs.as_ref() else {
                return None;
            };
            (*op == test && matches!(lit.kind, LitKind::Int)).then_some((lhs, local, name, lit.i64))
        }
        let (prefix, low) = match left {
            E::OrElse { lhs, rhs, .. } => (Some(lhs), rhs.as_ref()),
            _ => (None, left),
        };
        let (Some((x, a, f, lo)), Some((_, b, g, hi))) = (bound(low, B::Lt), bound(right, B::Gt))
        else {
            return Ok(false);
        };
        if a != b || f != g || lo < 0 || hi < lo {
            return Ok(false);
        }
        if let Some(p) = prefix {
            self.expr(p)?;
            self.code.extend([4, I32, 0x41, 1, 5]);
        }
        self.expr(x)?;
        self.constant(0x42, lo);
        self.code.push(0x7d);
        self.constant(0x42, hi - lo);
        self.code.push(0x56);
        if prefix.is_some() {
            self.code.push(11)
        }
        Ok(true)
    }

    fn expr(&mut self, e: &E) -> Res<()> {
        match e {
            E::Lit(l) => match l.kind {
                LitKind::Int => self.constant(0x42, l.i64),
                LitKind::Bool => self.constant(0x41, l.b as i64),
                _ => return Err("不支持此常量".into()),
            },
            E::LocalRef { name, .. } => self.op(0x20, self.slot(name)?),
            E::Field { obj, name, .. } => {
                let offset = fields(self.a, type_of(obj))?
                    .iter()
                    .position(|x| x == name)
                    .ok_or("未知字段")?;
                self.expr(obj)?;
                self.code.extend([0x29, 3]);
                index(&mut self.code, offset * 8);
            }
            E::Unary { op, expr, .. } => {
                if *op == UnaryOp::Neg {
                    self.constant(0x42, 0);
                }
                self.expr(expr)?;
                self.code.push(match op {
                    UnaryOp::Neg => 0x7d,
                    UnaryOp::Not => 0x45,
                    _ => return Err("不支持引用".into()),
                });
            }
            E::Binary { op, lhs, rhs, .. } => {
                self.expr(lhs)?;
                self.expr(rhs)?;
                self.code.push(match op {
                    B::Eq
                        if matches!(
                            type_of(lhs).map(|id| self.a.types.data(id)),
                            Some(T::Bool)
                        ) =>
                    {
                        0x46
                    }
                    B::Ne
                        if matches!(
                            type_of(lhs).map(|id| self.a.types.data(id)),
                            Some(T::Bool)
                        ) =>
                    {
                        0x47
                    }
                    B::Eq => 0x51,
                    B::Ne => 0x52,
                    B::Lt => 0x53,
                    B::Gt => 0x55,
                    B::Le => 0x57,
                    B::Ge => 0x59,
                    B::Add => 0x7c,
                    B::Sub => 0x7d,
                    B::Mul => 0x7e,
                    B::Div => 0x7f,
                    B::Rem => 0x81,
                    B::BitAnd => 0x83,
                    B::BitOr => 0x84,
                    B::BitXor => 0x85,
                    _ => return Err("不支持移位".into()),
                });
            }
            E::AndThen { lhs, rhs, .. } | E::OrElse { lhs, rhs, .. } => {
                if matches!(e, E::OrElse { .. }) && self.outside(lhs, rhs)? {
                    return Ok(());
                }
                self.expr(lhs)?;
                self.code.extend([4, I32]);
                if matches!(e, E::AndThen { .. }) {
                    self.expr(rhs)?;
                    self.code.extend([5, 0x41, 0]);
                } else {
                    self.code.extend([0x41, 1, 5]);
                    self.expr(rhs)?;
                }
                self.code.push(11);
            }
            E::Call {
                builtin: Some(name),
                args,
                ..
            } if name == "len" && args.len() == 1 => {
                if !matches!(
                    type_of(&args[0]).map(|id| self.a.types.data(id)),
                    Some(T::Slice(_))
                ) {
                    return Err("len 需要数组".into());
                }
                self.expr(&args[0])?;
                self.code.extend([0x28, 2, 0, 0xad]);
            }
            E::Call {
                func: Some(id),
                args,
                ..
            } => {
                let name = &self.a.symbols.get(*id).name;
                let i = self
                    .prog
                    .fns
                    .iter()
                    .position(|f| f.name == *name)
                    .ok_or("仅支持模块内函数")?;
                for arg in args {
                    self.expr(arg)?;
                }
                self.op(0x10, i);
            }
            E::Ctor {
                ctor_sym: Some(id),
                args,
                ..
            } if self.result && args.len() == 1 => match self.a.symbols.get(*id).name.as_str() {
                "Ok" => {
                    self.expr(&args[0])?;
                    self.constant(0x41, 0);
                }
                "Err" => {
                    let E::Call {
                        builtin: Some(name),
                        args,
                        ..
                    } = &args[0]
                    else {
                        return Err("需要 err 调用".into());
                    };
                    let [E::Lit(l)] = args.as_slice() else {
                        return Err("需要错误字符串常量".into());
                    };
                    if name != "err" || l.kind != LitKind::Str {
                        return Err("需要错误字符串常量".into());
                    }
                    self.constant(0x42, 0);
                    self.constant(0x41, 8 + self.data.len() as i64);
                    self.data.extend((l.s.len() as u32).to_le_bytes());
                    self.data.extend(l.s.as_bytes());
                }
                _ => return Err("不支持此构造器".into()),
            },
            E::Try { expr, .. } if self.result => {
                self.expr(expr)?;
                let status = self.temp(I32);
                self.op(0x22, status);
                self.code.extend([4, 0x40, 0x42, 0]);
                self.op(0x20, status);
                self.code.extend([15, 11]);
            }
            E::Match {
                scrutinee, arms, ..
            } if arms.len() == 2 => {
                let HirPat::Lit { lit } = &arms[0].pat else {
                    return Err("需要布尔模式".into());
                };
                if lit.kind != LitKind::Bool || !matches!(arms[1].pat, HirPat::Wild) {
                    return Err("需要布尔和通配模式".into());
                }
                self.expr(scrutinee)?;
                if !lit.b {
                    self.code.push(0x45);
                }
                self.code.extend([4, val(self.a, type_of(e))?]);
                self.expr(&arms[0].body)?;
                self.code.push(5);
                self.expr(&arms[1].body)?;
                self.code.push(11);
            }
            _ => return Err(format!("Wasm 不支持表达式 {:?}", std::mem::discriminant(e))),
        }
        Ok(())
    }
    fn block(&mut self, list: &[S], depth: usize) -> Res<()> {
        let saved = self.slots.clone();
        for s in list {
            match s {
                S::Let(l) => {
                    self.expr(&l.init)?;
                    let t = val(self.a, type_of(&l.init).or(l.meta.type_id))?;
                    let id = self.temp(t);
                    self.slots.insert(l.name.clone(), id);
                    self.op(0x21, id);
                }
                S::Assign(s) => {
                    let E::LocalRef { name, .. } = s.target.as_ref() else {
                        return Err("仅支持局部赋值".into());
                    };
                    let id = self.slot(name)?;
                    if s.op != A::Assign {
                        self.op(0x20, id);
                    }
                    self.expr(&s.rhs)?;
                    match s.op {
                        A::Assign => {}
                        A::AddAssign => self.code.push(0x7c),
                        A::SubAssign => self.code.push(0x7d),
                        A::MulAssign => self.code.push(0x7e),
                        A::DivAssign => self.code.push(0x7f),
                    }
                    self.op(0x21, id);
                }
                S::Return { val, .. } => {
                    if let Some(x) = val {
                        self.expr(x)?;
                    }
                    self.code.push(15);
                }
                S::If {
                    cond, then, els, ..
                } => {
                    self.expr(cond)?;
                    self.code.extend([4, 0x40]);
                    self.block(then, depth + 1)?;
                    self.code.push(5);
                    self.block(els, depth + 1)?;
                    self.code.push(11);
                }
                S::ForIn {
                    variable,
                    iter,
                    body,
                    ..
                } => {
                    let stride = fields(self.a, type_of(iter))?.len() * 8;
                    let row = self.temp(I32);
                    let left = self.temp(I32);
                    self.expr(iter)?;
                    self.op(0x22, row);
                    self.code.extend([0x28, 2, 0]);
                    self.op(0x21, left);
                    self.op(0x20, row);
                    self.code.extend([0x41, 8, 0x6a]);
                    self.op(0x21, row);
                    self.code.extend([2, 0x40]);
                    self.op(0x20, left);
                    self.code.extend([0x45, 13, 0, 3, 0x40, 2, 0x40]);
                    let outer = self.slots.clone();
                    self.slots.insert(variable.clone(), row);
                    self.block(body, 0)?;
                    self.slots = outer;
                    self.code.push(11);
                    self.op(0x20, row);
                    self.constant(0x41, stride as i64);
                    self.code.push(0x6a);
                    self.op(0x21, row);
                    self.op(0x20, left);
                    self.code.extend([0x41, 1, 0x6b]);
                    self.op(0x22, left);
                    self.code.extend([13, 0, 11, 11]);
                }
                S::Continue { .. } => self.op(12, depth),
                S::Break { .. } => self.op(12, depth + 2),
                _ => return Err("不支持此 Wasm 语句".into()),
            }
        }
        self.slots = saved;
        Ok(())
    }
    fn finish(mut self, f: &HirFn) -> Res<Vec<u8>> {
        for (i, param) in f.params.iter().enumerate() {
            if matches!(param.type_id.map(|id| self.a.types.data(id)), Some(T::Bool)) {
                self.op(0x20, i);
                self.code.extend([0x45, 0x45]);
                self.op(0x21, i);
            }
        }
        self.block(&f.body, 0)?;
        if f.ret.is_some() {
            self.code.push(0);
        }
        self.code.push(11);
        let mut b = vec![];
        index(&mut b, self.locals.len());
        for t in self.locals {
            b.extend([1, t]);
        }
        b.extend(self.code);
        Ok(b)
    }
}

mod program;
pub fn generate(prog: &HirProg, a: &Analysis) -> Res<Vec<u8>> {
    match library(prog, a) {
        Err(_) if prog.main.is_some() => program::generate(prog, a),
        result => result,
    }
}

fn library(prog: &HirProg, a: &Analysis) -> Res<Vec<u8>> {
    if !prog.globals.is_empty() || prog.fns.is_empty() {
        return Err("需要无全局变量的顶层函数".into());
    }
    let mut types = vec![];
    index(&mut types, prog.fns.len());
    let mut ids = types.clone();
    let mut bodies = ids.clone();
    let mut data = vec![];
    let mut exports = vec![];
    let mut memory = false;
    for (i, f) in prog.fns.iter().enumerate() {
        if f.recv.is_some() || !f.type_params.is_empty() || f.is_extern {
            return Err("需要非泛型顶层函数".into());
        }
        index(&mut ids, i);
        types.push(0x60);
        index(&mut types, f.params.len());
        for p in &f.params {
            types.push(val(a, p.type_id)?);
            memory |= matches!(
                p.type_id.map(|id| a.types.data(id)),
                Some(T::Slice(_) | T::Struct(_))
            );
        }
        let mut result = false;
        match f.ret.map(|t| a.types.data(t)) {
            Some(T::Result { ok, err })
                if matches!(a.types.data(*ok), T::Int)
                    && matches!(a.types.data(*err), T::Error) =>
            {
                result = true;
                memory = true;
                types.extend([2, I64, I32]);
            }
            None => types.push(0),
            _ => types.extend([1, val(a, f.ret)?]),
        }
        blob(&mut exports, f.name.as_bytes());
        exports.push(0);
        index(&mut exports, i);
        let fun = Function {
            a,
            prog,
            data: &mut data,
            result,
            params: f.params.len(),
            locals: vec![],
            slots: f
                .params
                .iter()
                .enumerate()
                .map(|(j, p)| (p.name.clone(), j))
                .collect(),
            code: vec![],
        };
        blob(
            &mut bodies,
            &fun.finish(f).map_err(|e| format!("{}: {e}", f.name))?,
        );
    }
    if data.len() > 65528 || (memory && prog.fns.iter().any(|f| f.name == "memory")) {
        return Err("常量越界或 memory 导出冲突".into());
    }
    let mut m = b"\0asm\x01\0\0\0".to_vec();
    section(&mut m, 1, &types);
    section(&mut m, 3, &ids);
    let mut table = vec![];
    index(&mut table, prog.fns.len() + usize::from(memory));
    table.extend(exports);
    if memory {
        section(&mut m, 5, &[1, 0, 2]);
        blob(&mut table, b"memory");
        table.extend([2, 0]);
    }
    section(&mut m, 7, &table);
    section(&mut m, 10, &bodies);
    if !data.is_empty() {
        let mut seg = vec![1, 0, 0x41, 8, 11];
        blob(&mut seg, &data);
        section(&mut m, 11, &seg);
    }
    Ok(m)
}
