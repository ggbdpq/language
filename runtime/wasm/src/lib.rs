//! 每个程序实例独享值区和调用帧。分支、循环、函数体和间接调用由用户模块执行。
use serde_json::Value as Json;
use std::{
    borrow::Cow,
    cell::RefCell,
    collections::{BTreeMap, HashMap, VecDeque},
    rc::Rc,
};
type Id = u32;
// 五套生成器按字符串内容去重，常量区偏移就是模块内的局部符号编号。
type Env = BTreeMap<Id, Id>;
type Pairs = Vec<(Id, Id)>;
const TAG: Id = 1 << 31;
const BIAS: i64 = 1 << 30;

#[derive(Clone, PartialEq, Eq, Hash)]
enum Key {
    N(i64),
    B(bool),
    S(String),
}
type Index = HashMap<Key, usize>;

// 由用户模块的活动数据段初始化。不得在运行中切换实例共享此内存。
#[unsafe(no_mangle)]
pub static mut pool: [u8; 65536] = [0; 65536];

fn name(offset: &Id) -> &str {
    let ptr = &raw const pool; // SAFETY: 运行期间常量区只读，后续切片检查边界。
    let data = unsafe { &*ptr };
    let i = *offset as usize;
    let n = u32::from_le_bytes(data[i..i + 4].try_into().unwrap()) as usize;
    str::from_utf8(&data[i + 4..i + 4 + n]).unwrap()
}

#[derive(Clone, PartialEq)]
enum V {
    Void,
    Int(i64),
    Float(f64),
    Bool(bool),
    Str(String),
    FieldName(Id),
    List(Vec<Id>),
    Floats(Vec<f64>),
    FloatIter(Vec<f64>, usize),
    Map(Pairs, Option<Box<Index>>),
    Rec(Rc<str>, Pairs),
    Enum(String, Vec<Id>),
    Fn(Id, Env),
    Ref(Id),
    Chan(VecDeque<Id>),
    Iter(Vec<Id>, usize),
    Cursor(i64, i64),
    Range(i64, i64),
}
use V::*;

impl V {
    // 只访问句柄。函数表编号、迭代位置、范围端点和哈希索引都不是值槽号。
    fn trace(&mut self, visit: &mut impl FnMut(&mut Id)) {
        match self {
            List(a) | Enum(_, a) | Iter(a, _) => a.iter_mut().for_each(visit),
            Map(p, _) | Rec(_, p) => {
                for (k, v) in p {
                    visit(k);
                    visit(v);
                }
            }
            Fn(_, env) => env.values_mut().for_each(visit),
            Ref(x) => visit(x),
            Chan(q) => q.iter_mut().for_each(visit),
            _ => {}
        }
    }
}

enum Args {
    Inline(Id, Id),
    List(Id),
}

// 帧和块只记录起点，退出时截断。闭包独立持有捕获的 cell，无需复制整张表。
struct Frame {
    callee: Id,
    base: usize,
    scope_base: usize,
    args: Args,
}

#[derive(Default)]
struct Store {
    vals: Vec<V>,
    next_gc: usize,
    last_base: Id,
    field_slots: [usize; 32],
    projected: Vec<Id>,
    globals: Env,
    methods: BTreeMap<String, BTreeMap<String, Id>>,
    bindings: Pairs,
    scopes: Vec<usize>,
    stack: Vec<Frame>,
    out: String,
    exchange: Vec<u8>,
}
// trap 会直接离开 Wasm 栈，错误读取不能再次借用发生 trap 的值区。
thread_local! {
    static ERROR: RefCell<String> = const { RefCell::new(String::new()) };
    static STATE: RefCell<Store> = RefCell::new(Store::default());
}

// 小整数的句柄连续排列。每次检查四个标签，解码后拓宽到 i64 再相加。
fn sum_ints(mut a: &[Id]) -> Option<i64> {
    #[cfg(not(target_arch = "wasm32"))]
    let mut total = 0i64;
    #[cfg(target_arch = "wasm32")]
    let mut total = {
        use core::arch::wasm32::*;
        // SAFETY: SIMD128 是程序运行时的目标特性。每次读取前检查完整的 16 字节。
        unsafe {
            let mut acc = i64x2_splat(0);
            while a.len() >= 4 {
                let v = v128_load(a.as_ptr().cast());
                if i32x4_bitmask(v) != 15 {
                    return None;
                }
                let n = i32x4_sub(v, i32x4_splat((TAG | BIAS as Id) as i32));
                acc = i64x2_add(acc, i64x2_extend_low_i32x4(n));
                acc = i64x2_add(acc, i64x2_extend_high_i32x4(n));
                a = &a[4..];
            }
            i64x2_extract_lane::<0>(acc).wrapping_add(i64x2_extract_lane::<1>(acc))
        }
    };
    for &id in a {
        if id < TAG {
            return None;
        }
        total = total.wrapping_add(i64::from(id - TAG) - BIAS);
    }
    Some(total)
}

impl Store {
    // 高位为 1 的句柄直接存放 31 位有符号整数。大整数保留 i64 槽位。
    fn newval(&mut self, v: V) -> Id {
        match v {
            Int(n) if (-BIAS..BIAS).contains(&n) => return TAG | (n + BIAS) as Id,
            Bool(b) => return 1 + b as Id,
            _ => {}
        }
        let i = self.vals.len() as Id;
        self.vals.push(v);
        i
    }
    // 循环头不再使用上轮块内临时值。循环前的句柄不动，只转移可达的新值。
    // 通过转发表保留别名和环，按存活量调整下一次扫描间隔。
    fn reclaim(&mut self, base: Id) {
        // 内层回收不能持续推迟外层回收，否则跨订单的临时对象会成为旧前缀。
        if self.vals.len() < base as usize + 512
            || (self.vals.len() < self.next_gc && base >= self.last_base)
        {
            return;
        }
        self.last_base = base;
        let mut tail = self.vals.split_off(base as usize);
        let mut forward = vec![0; tail.len()];
        let mut scan = 0;
        let mut live = Vec::new();
        while scan < self.vals.len() {
            self.vals[scan].trace(&mut |id| {
                if *id < base || *id >= TAG {
                    return;
                }
                let pos = (*id - base) as usize;
                if forward[pos] == 0 {
                    forward[pos] = base + live.len() as Id;
                    live.push(pos);
                }
                *id = forward[pos];
            });
            scan += 1;
            while self.vals.len() - (base as usize) < live.len() {
                let pos = live[self.vals.len() - base as usize];
                self.vals.push(std::mem::replace(&mut tail[pos], Void));
            }
        }
        self.next_gc = self.vals.len() + 512.max(self.vals.len() / 2);
    }
    fn scalar(&self, i: Id) -> Cow<'_, V> {
        if i >= TAG {
            Cow::Owned(Int(i64::from(i - TAG) - BIAS))
        } else {
            Cow::Borrowed(self.val(i))
        }
    }
    fn val(&self, i: Id) -> &V {
        &self.vals[i as usize]
    }
    fn deref(&self, i: Id) -> Id {
        if i < TAG
            && let Ref(j) = self.val(i)
        {
            *j
        } else {
            i
        }
    }
    fn num(&self, i: Id) -> i64 {
        if i >= TAG {
            return i64::from(i - TAG) - BIAS;
        }
        if let Int(n) = self.val(i) {
            *n
        } else {
            panic!("expected int")
        }
    }
    fn items(&self, i: Id) -> &[Id] {
        match self.val(i) {
            List(v) | Enum(_, v) => v,
            _ => panic!("expected list"),
        }
    }
    fn copy(&mut self, i: Id) -> Id {
        if i >= TAG {
            return i;
        }
        let v = match self.val(i) {
            Rec(t, p) => {
                let (t, p) = (t.clone(), p.clone());
                Rec(t, p.into_iter().map(|(k, v)| (k, self.copy(v))).collect())
            }
            Enum(t, p) => {
                let (t, p) = (t.clone(), p.clone());
                Enum(t, p.into_iter().map(|v| self.copy(v)).collect())
            }
            _ => return i,
        };
        self.newval(v)
    }
    fn show(&self, i: Id, quote: bool) -> String {
        if i >= TAG {
            return self.num(i).to_string();
        }
        let join = |a: &[Id]| {
            a.iter()
                .map(|&x| self.show(x, true))
                .collect::<Vec<_>>()
                .join(", ")
        };
        match self.val(i) {
            Void => String::new(),
            Int(x) => x.to_string(),
            Float(x) => x.to_string(),
            Bool(x) => x.to_string(),
            FieldName(p) => name(p).to_owned(),
            Str(x) => {
                if quote {
                    serde_json::to_string(x).unwrap()
                } else {
                    x.clone()
                }
            }
            List(a) => format!("[{}]", join(a)),
            Floats(a) => format!(
                "[{}]",
                a.iter().map(f64::to_string).collect::<Vec<_>>().join(", ")
            ),
            Enum(t, a) => {
                if a.is_empty() {
                    t.clone()
                } else {
                    format!("{}({})", t, join(a))
                }
            }
            Map(p, _) | Rec(_, p) => {
                let tag = if let Rec(t, _) = self.val(i) {
                    t.as_ref()
                } else {
                    ""
                };
                let body = p
                    .iter()
                    .map(|&(k, v)| {
                        format!("{}: {}", self.show(k, tag.is_empty()), self.show(v, true))
                    })
                    .collect::<Vec<_>>()
                    .join(", ");
                format!("{tag}{{{body}}}")
            }
            Ref(x) => self.show(*x, quote),
            Range(l, h) => format!("{l}..{h}"),
            _ => panic!("cannot print value"),
        }
    }
    // JSON 与 println 不共用浮点格式；整数始终按 i64 原值输出。
    fn json_number(&self, n: f64) -> String {
        if !n.is_finite() {
            self.fail("non-finite JSON number");
        }
        if n == 0.0 {
            "0".into()
        } else if n.abs() >= 1e21 {
            format!("{n:e}").replace('e', "e+")
        } else if n.abs() < 1e-6 {
            format!("{n:e}")
        } else {
            n.to_string()
        }
    }
    fn json_value(&self, i: Id) -> String {
        match &*self.scalar(i) {
            Int(v) => v.to_string(),
            Bool(v) => v.to_string(),
            Float(v) => self.json_number(*v),
            Str(v) => serde_json::to_string(v).unwrap(),
            Floats(a) => {
                let items: Vec<_> = a.iter().map(|&x| self.json_number(x)).collect();
                format!("[{}]", items.join(","))
            }
            List(v) => {
                let items: Vec<_> = v.iter().map(|&x| self.json_value(x)).collect();
                format!("[{}]", items.join(","))
            }
            Map(p, _) | Rec(_, p) => {
                let mut entries = BTreeMap::new();
                for &(k, v) in p {
                    let key = match &*self.scalar(k) {
                        Str(s) => s.clone(),
                        FieldName(p) => name(p).to_owned(),
                        Int(_) => self.fail("JSON 对象键须为 string，得到 int"),
                        Bool(_) => self.fail("JSON 对象键须为 string，得到 bool"),
                        _ => self.fail("JSON 对象键须为 string"),
                    };
                    entries.insert(key, v);
                }
                let items: Vec<_> = entries
                    .into_iter()
                    .map(|(k, v)| {
                        format!(
                            "{}:{}",
                            serde_json::to_string(&k).unwrap(),
                            self.json_value(v)
                        )
                    })
                    .collect();
                format!("{{{}}}", items.join(","))
            }
            Enum(t, _) if t == "None" => "null".into(),
            _ => self.fail("unsupported JSON value"),
        }
    }
    fn decode(&mut self, j: Json) -> Id {
        let v = match j {
            Json::Null => Enum("None".into(), vec![]),
            Json::Number(n) => n
                .as_i64()
                .map(Int)
                .unwrap_or_else(|| Float(n.as_f64().unwrap())),
            Json::Bool(b) => Bool(b),
            Json::String(s) => Str(s),
            Json::Array(a) => List(a.into_iter().map(|v| self.decode(v)).collect()),
            Json::Object(o) => {
                let id = self.newval(Map(vec![], None));
                for (k, v) in o {
                    let key = self.newval(Str(k));
                    let value = self.decode(v);
                    self.put_item(id, key, value);
                }
                return id;
            }
        };
        self.newval(v)
    }
    fn fail(&self, message: &str) -> ! {
        ERROR.with_borrow_mut(|e| message.clone_into(e));
        panic!("language error")
    }
    fn equal(&self, l: Id, r: Id) -> bool {
        if l >= TAG || r >= TAG {
            return l == r;
        }
        match (self.val(l), self.val(r)) {
            (FieldName(p), Str(t)) | (Str(t), FieldName(p)) => name(p) == t,
            (Enum(t, a), Enum(u, b)) => {
                t == u && a.len() == b.len() && a.iter().zip(b).all(|(&a, &b)| self.equal(a, b))
            }
            _ => self.val(l) == self.val(r),
        }
    }
    // 只对语言数组做连续存储，参数、枚举载荷等内部列表仍用句柄。
    fn pack_floats(&mut self, i: Id) -> Id {
        if let List(a) = self.val(i)
            && !a.is_empty()
            && let Some(v) = self.float_values(a)
        {
            self.vals[i as usize] = Floats(v);
        }
        i
    }
    fn float_values(&self, a: &[Id]) -> Option<Vec<f64>> {
        a.iter()
            .map(|&id| match self.vals.get(id as usize) {
                Some(Float(x)) => Some(*x),
                _ => None,
            })
            .collect()
    }
    fn float_array(&self, id: Id) -> Vec<f64> {
        match self.val(id) {
            Floats(a) => a.clone(),
            List(a) => self.float_values(a).expect("expected floats"),
            _ => panic!("bad array"),
        }
    }
    fn int_bin(&mut self, a: i64, b: i64, op: &str) -> Id {
        let result = match op {
            "+" | "+=" => Int(a.wrapping_add(b)),
            "-" => Int(a.wrapping_sub(b)),
            "*" => Int(a.wrapping_mul(b)),
            "/" | "%" if b == 0 => self.fail("整数除零"),
            "/" => Int(a.wrapping_div(b)),
            "%" => Int(a.wrapping_rem(b)),
            "&" => Int(a & b),
            "|" => Int(a | b),
            "^" => Int(a ^ b),
            "<<" | ">>" if !(0..64).contains(&b) => self.fail("invalid shift"),
            "<<" => Int(a << b),
            ">>" => Int(a >> b),

            "==" => Bool(a == b),
            "!=" => Bool(a != b),
            "<" => Bool(a < b),
            ">" => Bool(a > b),
            "<=" => Bool(a <= b),
            ">=" => Bool(a >= b),
            _ => panic!("bad integer operation"),
        };
        self.newval(result)
    }
    fn bin(&mut self, l: Id, r: Id, op: &str) -> Id {
        // 两个立即数直接计算，避免进入复合值分支和构造临时 V。
        if l & r >= TAG {
            let decode = |i: Id| i64::from(i - TAG) - BIAS;
            return self.int_bin(decode(l), decode(r), op);
        }
        if matches!(op, "+" | "+=")
            && l < TAG
            && r < TAG
            && (matches!(self.val(l), Floats(_)) || matches!(self.val(r), Floats(_)))
        {
            let right = self.float_array(r);
            if op == "+="
                && let Floats(a) = &mut self.vals[l as usize]
            {
                a.extend(right);
                return l;
            }
            let mut a = self.float_array(l);
            a.extend(right);
            if op == "+=" {
                self.vals[l as usize] = Floats(a);
                return l;
            }
            return self.newval(Floats(a));
        }
        if op == "+="
            && r < TAG
            && let List(right) = self.val(r)
        {
            let right = right
                .clone()
                .into_iter()
                .map(|v| self.copy(v))
                .collect::<Vec<_>>();
            if let List(a) = &mut self.vals[l as usize] {
                a.extend(right);
                return l;
            }
        }
        let op = if op == "+=" { "+" } else { op };
        macro_rules! cmp {
            ($a:expr,$b:expr) => {
                Bool(match op {
                    "<" => $a < $b,
                    ">" => $a > $b,
                    "<=" => $a <= $b,
                    ">=" => $a >= $b,
                    _ => panic!("bad comparison"),
                })
            };
        }
        let result = match (&*self.scalar(l), &*self.scalar(r)) {
            _ if op == "==" => Bool(self.equal(l, r)),
            _ if op == "!=" => Bool(!self.equal(l, r)),
            (&Int(a), &Int(b)) => return self.int_bin(a, b, op),
            (&Float(a), &Float(b)) => match op {
                "+" => Float(a + b),
                "-" => Float(a - b),
                "*" => Float(a * b),
                "/" => Float(a / b),
                _ => cmp!(a, b),
            },
            (Str(a), Str(b)) => {
                if op == "+" {
                    Str(a.clone() + b)
                } else {
                    cmp!(a, b)
                }
            }
            (List(a), List(b)) if op == "+" => List([a.as_slice(), b.as_slice()].concat()),
            _ => panic!("bad operands"),
        };
        self.newval(result)
    }
    fn captures(&self, frame: &Frame) -> &Env {
        let Fn(_, vars) = self.val(frame.callee) else {
            unreachable!()
        };
        vars
    }
    fn capture(&self) -> Env {
        let Some(frame) = self.stack.last() else {
            return Env::new();
        };
        let mut env = self.captures(frame).clone();
        env.extend(self.bindings[frame.base..].iter().copied());
        env
    }
    fn lookup(&self, key: Id) -> Id {
        if let Some(frame) = self.stack.last() {
            // 只搜索当前帧。倒序保留同名变量的词法遮蔽。
            if let Some(&(_, id)) = self.bindings[frame.base..]
                .iter()
                .rev()
                .find(|(k, _)| *k == key)
            {
                return id;
            }
            if let Some(&id) = self.captures(frame).get(&key) {
                return id;
            }
        }
        self.globals[&key]
    }
    fn bind_owned(&mut self, key: Id, x: Id) -> Id {
        let cell = self.newval(Ref(x));
        if self.stack.is_empty() {
            self.globals.insert(key, cell);
            if let Some((tag, method)) = name(&key).rsplit_once('.') {
                self.methods
                    .entry(tag.to_owned())
                    .or_default()
                    .insert(method.to_owned(), cell);
            }
        } else {
            self.bindings.push((key, cell));
        }
        x
    }
    fn read(&self, key: Id) -> Id {
        self.deref(self.lookup(key))
    }
    fn argument(&self, i: Id) -> Id {
        match self.stack.last().unwrap().args {
            Args::Inline(x, y) => [x, y][i as usize],
            Args::List(a) => self.items(a)[i as usize],
        }
    }
    fn enter_call(&mut self, callee: Id, args: Args) -> Id {
        let Fn(index, _) = *self.val(callee) else {
            panic!("not a function")
        };
        self.stack.push(Frame {
            callee,
            base: self.bindings.len(),
            scope_base: self.scopes.len(),
            args,
        });
        index
    }
    // 声明位置是提示。不同类型的同名字段、旧模块和内建 error 仍须核对键。
    fn field_pos(&self, fields: &Pairs, p: Id, pos: usize) -> usize {
        let matches_key = |&(k, _): &(Id, Id)| match self.val(k) {
            FieldName(id) => *id == p,
            Str(t) => t == name(&p),
            _ => false,
        };
        if fields.get(pos).is_some_and(matches_key) {
            return pos;
        }
        fields.iter().position(matches_key).expect("missing field")
    }
    fn slot_value(&self, obj: Id, p: Id, pos: Id) -> Id {
        let Rec(_, fields) = self.val(self.deref(obj)) else {
            panic!("bad receiver")
        };
        fields[self.field_pos(fields, p, pos as usize)].1
    }
    fn method_id(&self, p: Id, receiver: Id) -> Id {
        let Rec(tag, _) = self.val(self.deref(receiver)) else {
            panic!("bad receiver")
        };
        self.deref(self.methods[tag.as_ref()][name(&p)])
    }
    fn key(&self, k: Id) -> Key {
        match &*self.scalar(k) {
            Int(n) => Key::N(*n),
            Bool(b) => Key::B(*b),
            Str(s) => Key::S(s.clone()),
            _ => panic!("invalid map key"),
        }
    }
    fn position(&self, pairs: &Pairs, index: Option<&Index>, k: Id) -> Option<usize> {
        match index {
            Some(idx) => idx.get(&self.key(k)).copied(),
            None => pairs.iter().position(|(key, _)| self.equal(*key, k)),
        }
    }
    fn get_item(&mut self, i: Id, k: Id) -> Id {
        match self.val(self.deref(i)) {
            List(a) => a[self.num(k) as usize],
            Floats(a) => self.newval(Float(a[self.num(k) as usize])),
            Str(s) => self.newval(Str(s
                .chars()
                .nth(self.num(k) as usize)
                .unwrap()
                .to_string())),
            Map(m, index) => m[self.position(m, index.as_deref(), k).expect("missing key")].1,
            Rec(_, m) => m[self.position(m, None, k).expect("missing field")].1,
            _ => panic!("not indexable"),
        }
    }
    fn put_item(&mut self, i: Id, k: Id, v: Id) -> Id {
        let obj = self.deref(i);
        if matches!(self.val(obj), Floats(_)) {
            let idx = self.num(k) as usize;
            let Float(x) = *self.val(v) else {
                panic!("expected float")
            };
            let Floats(a) = &mut self.vals[obj as usize] else {
                unreachable!()
            };
            a[idx] = x;
            return i;
        }
        let value = self.copy(v);
        let pos = match self.val(obj) {
            List(_) => Some(self.num(k) as usize),
            Map(m, index) => self.position(m, index.as_deref(), k),
            Rec(_, m) => self.position(m, None, k),
            _ => panic!("not assignable"),
        };
        if let Some(p) = pos {
            match &mut self.vals[obj as usize] {
                List(a) => a[p] = value,
                Map(m, _) | Rec(_, m) => m[p].1 = value,
                _ => unreachable!(),
            }
        } else {
            // 有序数组保存键值，索引只保存位置。小表避免额外分配。
            let mut indexed = None;
            if let Map(m, idx) = self.val(obj)
                && m.len() >= 16
            {
                let mut first = None;
                if idx.is_none() {
                    first = Some(Box::new(
                        m.iter()
                            .enumerate()
                            .map(|(i, (key, _))| (self.key(*key), i))
                            .collect::<Index>(),
                    ));
                }
                indexed = Some((first, self.key(k)));
            }
            match &mut self.vals[obj as usize] {
                Map(m, idx) => {
                    if let Some((first, key)) = indexed {
                        if first.is_some() {
                            *idx = first;
                        }
                        idx.as_mut().unwrap().insert(key, m.len());
                    }
                    m.push((k, value));
                }
                Rec(_, m) => m.push((k, value)),
                _ => unreachable!(),
            }
        }
        i
    }

    fn builtin_call(&mut self, key: &str, a: &[Id]) -> Id {
        let x = a.first().copied().unwrap_or(0);
        let v = match key {
            "print" | "println" => {
                let s = a
                    .iter()
                    .map(|&x| self.show(x, false))
                    .collect::<Vec<_>>()
                    .join(" ");
                self.out.push_str(&s);
                if key == "println" {
                    self.out.push('\n')
                }
                return 0;
            }
            "str" => Str(self.show(x, false)),
            "char" => Str(char::from_u32(self.num(x) as u32).unwrap().to_string()),
            "int" => Int(match &*self.scalar(x) {
                Float(f) => *f as i64,
                Int(n) => *n,
                Str(t) => t.parse().unwrap(),
                _ => panic!("bad int"),
            }),
            "float" => Float(match &*self.scalar(x) {
                Int(n) => *n as f64,
                Float(f) => *f,
                Str(t) => t.parse().unwrap(),
                _ => panic!("bad float"),
            }),
            "len" => Int(match &*self.scalar(x) {
                Range(l, h) => h.saturating_sub(*l).max(0),
                List(a) => a.len() as i64,
                Floats(a) => a.len() as i64,
                Map(m, _) => m.len() as i64,
                Str(t) => t.chars().count() as i64,
                _ => panic!("bad len"),
            }),
            "keys" | "values" | "has" => {
                let Map(m, index) = self.val(x) else {
                    panic!("bad map")
                };
                if key == "has" {
                    Bool(self.position(m, index.as_deref(), a[1]).is_some())
                } else {
                    List(
                        m.iter()
                            .map(|p| if key == "keys" { p.0 } else { p.1 })
                            .collect(),
                    )
                }
            }
            "push" => {
                let v = self.copy(a[1]);
                let f = match self.vals.get(v as usize) {
                    Some(Float(n)) => Some(*n),
                    _ => None,
                };
                match &mut self.vals[x as usize] {
                    Floats(data) => data.push(f.expect("expected float")),
                    List(data) if data.is_empty() && f.is_some() => {
                        self.vals[x as usize] = Floats(vec![f.unwrap()]);
                    }
                    List(data) => data.push(v),
                    _ => panic!("bad push"),
                }
                return 0;
            }
            "isNone" => Bool(matches!(&*self.scalar(x),Enum(tag,_) if tag=="None")),
            "err" => Rec("error".into(), vec![(self.newval(Str("msg".into())), x)]),
            "jsonParse" => {
                return self.decode(
                    serde_json::from_str(&self.show(x, false))
                        .unwrap_or_else(|_| self.fail("invalid JSON")),
                );
            }
            "jsonStringify" => Str(self
                .json_value(x)
                .replace('<', "\\u003c")
                .replace('>', "\\u003e")
                .replace('&', "\\u0026")
                .replace('\u{2028}', "\\u2028")
                .replace('\u{2029}', "\\u2029")),
            "makeChan" => Chan(VecDeque::new()),
            "send" => {
                if matches!(self.val(x), Chan(ch) if ch.len() >= 1024) {
                    self.fail("channel 缓冲已满（1024）");
                }
                let n = self.copy(a[1]);
                let Chan(ch) = &mut self.vals[x as usize] else {
                    panic!("bad send")
                };
                ch.push_back(n);
                return 0;
            }
            "recv" => {
                let Chan(ch) = &mut self.vals[x as usize] else {
                    panic!("bad recv")
                };
                if let Some(m) = ch.pop_front() {
                    Enum("Ok".into(), vec![m])
                } else {
                    let k = self.newval(Str("msg".into()));
                    let msg = self.newval(Str("channel 空".into()));
                    let e = self.newval(Rec("error".into(), vec![(k, msg)]));
                    Enum("Err".into(), vec![e])
                }
            }
            _ => self.fail(&format!("missing capability: {key}")),
        };
        self.newval(v)
    }
}

// 参数与结果均为 i32。只有运行时内部持有 Rust 对象，用户模块无法取得原生指针。
macro_rules! export {
    ($func:ident($($p:ident),*) |$s:ident| $body:expr) => {
        #[unsafe(no_mangle)] pub extern "C" fn $func($($p:Id),*)->Id{
           STATE.with_borrow_mut(|$s| $body)
        }
    }
}

export!(
    reset() | s | {
        *s = Store {
            vals: vec![Void, Bool(false), Bool(true), Chan(VecDeque::new())],
            next_gc: 512,
            ..Store::default()
        };
        0
    }
);
// 任务队列占固定根槽。参数列表在 spawn 时快照，循环回收按普通值图更新句柄。
const RUNNABLE: usize = 3;
export!(
    spawn(f, args) | s | {
        let Chan(queue) = &mut s.vals[RUNNABLE] else {
            unreachable!()
        };
        queue.extend([f, args]);
        0
    }
);
export!(
    pending(ch) | s | {
        let Chan(queue) = &s.vals[RUNNABLE] else {
            unreachable!()
        };
        Id::from(!queue.is_empty() && matches!(s.val(ch), Chan(q) if q.is_empty()))
    }
);
export!(
    resume() | s | {
        let Chan(queue) = &mut s.vals[RUNNABLE] else {
            unreachable!()
        };
        let f = queue.pop_front().unwrap();
        let args = queue.pop_front().unwrap();
        s.enter_call(f, Args::List(args))
    }
);

// 默认拒绝。宿主只接触一次调用的副本，不把值句柄或文件描述符交给用户程序。
export!(host(p, _n) | s | s.fail(&format!("missing capability: {}", name(&p))));
export!(
    host_request(p, n) | s | {
        let mut data = vec![Json::from(name(&p))];
        for i in 0..n {
            let value = match &*s.scalar(s.argument(i)) {
                Int(x) => Json::Array(vec![Json::from(x.to_string())]),
                Float(x) if x.is_finite() => Json::from(*x),
                Bool(x) => Json::from(*x),
                Str(x) => Json::from(x.as_str()),
                _ => s.fail("unsupported extern argument"),
            };
            data.push(value);
        }
        s.exchange = serde_json::to_vec(&data).unwrap();
        s.exchange.as_ptr() as Id
    }
);
export!(host_size() | s | s.exchange.len() as Id);
export!(
    host_buffer(n) | s | {
        s.exchange.resize(n as usize, 0);
        s.exchange.as_mut_ptr() as Id
    }
);
export!(
    host_result() | s | {
        let v = match serde_json::from_slice::<Json>(&s.exchange) {
            Ok(Json::Null) => return 0,
            Ok(Json::Bool(b)) => Bool(b),
            Ok(Json::String(text)) => Str(text),
            Ok(Json::Number(n)) => Float(n.as_f64().unwrap()),
            Ok(Json::Array(a)) if a.len() == 1 => {
                let Some(v) = a[0].as_str().and_then(|x| x.parse::<i64>().ok()) else {
                    s.fail("extern integer out of range")
                };
                Int(v)
            }
            _ => s.fail("unsupported extern result"),
        };
        s.newval(v)
    }
);
export!(mark() | s | s.vals.len() as Id);
export!(
    reclaim(base) | s | {
        s.reclaim(base);
        0
    }
);
export!(list() | s | s.newval(List(vec![])));
export!(array(i) | s | s.pack_floats(i));

// 只有单条“累加器 += 迭代变量”才调用。失配返回 0，由原循环继续执行。
export!(
    sum(i, key) | s | {
        let cell = s.lookup(key);
        let start = s.deref(cell);
        let value = match (s.val(i), &*s.scalar(start)) {
            (List(a), Int(init)) => {
                let Some(total) = sum_ints(a) else { return 0 };
                Int(init.wrapping_add(total))
            }
            // 浮点严格按源顺序求和，不做重关联。
            (Floats(a), Float(init)) => Float(a.iter().fold(*init, |acc, x| acc + x)),
            _ => return 0,
        };
        let result = s.newval(value);
        s.vals[cell as usize] = Ref(result);
        1
    }
);
export!(dict() | s | s.newval(Map(vec![], None)));
export!(int(p) | s | s.newval(Int(name(&p).parse().unwrap())));
export!(float(p) | s | s.newval(Float(name(&p).parse().unwrap())));
export!(text(p) | s | s.newval(Str(name(&p).to_owned())));
export!(boolean(n) | s | s.newval(Bool(n != 0)));
export!(
    truth(x)
        | s
        | match s.val(x) {
            Bool(b) => *b as Id,
            _ => panic!("expected bool"),
        }
);
export!(reference(p) | s | s.lookup(p));
export!(get(p) | s | s.read(p));
export!(arg(i) | s | s.argument(i));
export!(closure(i) | s | s.newval(Fn(i, s.capture())));
export!(
    define(p, x) | s | {
        let x = s.copy(x);
        s.bind_owned(p, x)
    }
);
export!(param(p, i) | s | s.bind_owned(p, s.argument(i)));
export!(snapshot(x) | s | s.copy(x));
export!(
    assign(p, x) | s | {
        let k = s.lookup(p);
        let x = s.copy(x);
        s.vals[k as usize] = Ref(x);
        x
    }
);
export!(
    scope(x) | s | {
        s.scopes.push(s.bindings.len());
        x
    }
);
export!(
    unscope(x) | s | {
        s.bindings.truncate(s.scopes.pop().unwrap());
        x
    }
);
export!(
    append(i, x) | s | {
        let x = s.copy(x);
        let List(a) = &mut s.vals[i as usize] else {
            panic!("not a list")
        };
        a.push(x);
        i
    }
);
// 静态整数表达式内部使用 i64，仅在与通用值互通时装箱或解码。
#[unsafe(no_mangle)]
pub extern "C" fn unbox_int(i: Id) -> i64 {
    STATE.with_borrow(|s| s.num(i))
}
#[unsafe(no_mangle)]
pub extern "C" fn box_int(n: i64) -> Id {
    STATE.with_borrow_mut(|s| s.newval(Int(n)))
}
#[unsafe(no_mangle)]
pub extern "C" fn int_slot(i: Id, p: Id, pos: Id) -> i64 {
    STATE.with_borrow(|s| s.num(s.slot_value(i, p, pos)))
}
export!(slot(i, p, pos) | s | s.slot_value(i, p, pos));
// 结构体字面量已验证字段和顺序，直接构造并保留初始化顺序。
export!(
    row(p, n)
        | s
        | s.newval(Rec(
            name(&p).into(),
            Vec::with_capacity(n.min(65536) as usize)
        ))
);
export!(
    member(i, p, x) | s | {
        let key = s.newval(FieldName(p));
        let value = s.copy(x);
        let Rec(_, fields) = &mut s.vals[i as usize] else {
            panic!("bad record")
        };
        fields.push((key, value));
        i
    }
);
export!(at(i, k) | s | s.get_item(i, k));
export!(
    field(i, p) | s | {
        let Rec(_, fields) = s.val(s.deref(i)) else {
            panic!("bad receiver")
        };
        let slot = p as usize % s.field_slots.len();
        let pos = s.field_pos(fields, p, s.field_slots[slot]);
        let value = fields[pos].1;
        s.field_slots[slot] = pos;
        value
    }
);
export!(put(i, k, x) | s | s.put_item(i, k, x));
export!(
    record(p, m) | s | {
        let Map(fields, _) = s.val(m).clone() else {
            panic!("bad record")
        };
        s.newval(Rec(name(&p).into(), fields))
    }
);
export!(variant(p, a) | s | s.newval(Enum(name(&p).to_owned(), s.items(a).to_vec())));
export!(variant0(p) | s | s.newval(Enum(name(&p).to_owned(), vec![])));
export!(
    variant1(p, x) | s | {
        let x = s.copy(x);
        s.newval(Enum(name(&p).to_owned(), vec![x]))
    }
);
export!(
    variant2(p, x, y) | s | {
        let y = s.copy(y);
        s.newval(Enum(name(&p).to_owned(), vec![x, y]))
    }
);
export!(tag(i, p) | s | matches!(s.val(i),Enum(t,_) if t==name(&p)) as Id);
export!(payload(i, k) | s | s.items(i)[k as usize]);
export!(failed(i) | s | matches!(s.val(i),Enum(t,_) if t=="Err"||t=="None") as Id);
export!(binary(p, l, r) | s | s.bin(l, r, name(&p)));
export!(
    unary(p, x) | s | {
        let v = match (name(&p), &*s.scalar(x)) {
            ("!", Bool(b)) => Bool(!b),
            ("-", Int(n)) => Int(n.wrapping_neg()),
            ("-", Float(n)) => Float(-n),
            ("&", _) => Ref(x),
            _ => panic!("bad unary"),
        };
        s.newval(v)
    }
);
export!(range(l, h) | s | s.newval(Range(s.num(l), s.num(h))));
export!(
    slice(i, l, h) | s | {
        let lo = if l == 0 { 0 } else { s.num(l) as usize };
        let hi = if h == 0 {
            None
        } else {
            Some(s.num(h) as usize)
        };
        let v = match s.val(i) {
            List(a) => List(a[lo..hi.unwrap_or(a.len())].to_vec()),
            Floats(a) => Floats(a[lo..hi.unwrap_or(a.len())].to_vec()),
            Str(t) => {
                let chars: Vec<_> = t.chars().collect();
                Str(chars[lo..hi.unwrap_or(chars.len())].iter().collect())
            }
            _ => panic!("bad slice"),
        };
        s.newval(v)
    }
);
// 仅用于编译器证明无写入和别名调用的循环。按首次读取顺序紧排字段句柄，
// 投影循环不嵌套、不调用用户函数。句柄都早于循环 mark，循环中 GC 不会移动它们。
// 首字为后续数据的字节数，地址只在当前循环有效。下一次投影复用缓冲区。
export!(
    project(x, layout) | s | {
        let mut columns: Vec<_> = name(&layout)
            .split(',')
            .enumerate()
            .map(|(pos, key)| (key, pos, None))
            .collect();
        let mut data = std::mem::take(&mut s.projected);
        let rows = s.items(x);
        data.clear();
        data.reserve(1 + rows.len() * columns.len());
        data.push(0);
        for &row in rows {
            let Rec(_, fields) = s.val(row) else {
                panic!("expected record")
            };
            for (key, pos, cached) in &mut columns {
                let matches = |&(k, _): &(Id, Id)| match s.val(k) {
                    FieldName(p) => Some(*p) == *cached || name(p) == *key,
                    Str(t) => t == *key,
                    _ => false,
                };
                if !fields.get(*pos).is_some_and(matches) {
                    *pos = fields.iter().position(matches).expect("missing field");
                }
                let (k, v) = fields[*pos];
                if let FieldName(p) = s.val(k) {
                    *cached = Some(*p);
                }
                data.push(v);
            }
        }
        data[0] = ((data.len() - 1) * size_of::<Id>()) as Id;
        s.projected = data;
        s.projected.as_ptr() as Id
    }
);
export!(
    iter(x) | s | {
        let vs = match s.val(x).clone() {
            List(a) => a,
            Floats(a) => return s.newval(FloatIter(a, 0)),
            Map(m, _) => m.into_iter().map(|(k, _)| k).collect(),
            Str(t) => t.chars().map(|c| s.newval(Str(c.to_string()))).collect(),
            Range(l, h) => return s.newval(Cursor(l, h)),
            _ => panic!("bad iterator"),
        };
        s.newval(Iter(vs, 0))
    }
);
export!(
    advance(i) | s | {
        match &mut s.vals[i as usize] {
            Cursor(n, end) if *n < *end => {
                *n += 1;
                1
            }
            Cursor(_, _) => 0,
            FloatIter(a, p) => {
                *p += 1;
                (*p <= a.len()) as Id
            }
            Iter(a, p) => {
                *p += 1;
                (*p <= a.len()) as Id
            }
            _ => panic!("bad iterator"),
        }
    }
);
export!(
    current(i) | s | {
        match s.val(i) {
            Cursor(n, _) => s.newval(Int(n - 1)),
            Iter(a, p) => a[*p - 1],
            FloatIter(a, p) => s.newval(Float(a[*p - 1])),
            _ => panic!("bad iterator"),
        }
    }
);
export!(
    builtin(p, a) | s | {
        let args = s.items(a).to_vec();
        s.builtin_call(name(&p), &args)
    }
);
export!(builtin0(p) | s | s.builtin_call(name(&p), &[]));
export!(builtin1(p, x) | s | s.builtin_call(name(&p), &[x]));
export!(builtin2(p, x, y) | s | s.builtin_call(name(&p), &[x, y]));
export!(enter(f, a) | s | s.enter_call(f, Args::List(a)));
export!(
    method(p, a) | s | {
        let f = s.method_id(p, s.items(a)[0]);
        s.enter_call(f, Args::List(a))
    }
);
// 二参调用的第一个实参已由生成器在求值第二个之前快照。最后一个在此复制。
export!(enter0(f) | s | s.enter_call(f, Args::Inline(0, 0)));
export!(
    enter1(f, x) | s | {
        let x = s.copy(x);
        s.enter_call(f, Args::Inline(x, 0))
    }
);
export!(
    enter2(f, x, y) | s | {
        let y = s.copy(y);
        s.enter_call(f, Args::Inline(x, y))
    }
);
export!(
    method1(p, x) | s | {
        let f = s.method_id(p, x);
        let x = s.copy(x);
        s.enter_call(f, Args::Inline(x, 0))
    }
);
export!(
    method2(p, x, y) | s | {
        let f = s.method_id(p, x);
        let y = s.copy(y);
        s.enter_call(f, Args::Inline(x, y))
    }
);
export!(
    leave(x) | s | {
        let frame = s.stack.pop().unwrap();
        s.bindings.truncate(frame.base);
        s.scopes.truncate(frame.scope_base);
        x
    }
);
export!(stdout_ptr() | s | s.out.as_ptr() as Id);
export!(stdout_len() | s | s.out.len() as Id);
#[unsafe(no_mangle)]
pub extern "C" fn error_ptr() -> Id {
    ERROR.with_borrow(|e| e.as_ptr() as Id)
}
#[unsafe(no_mangle)]
pub extern "C" fn error_len() -> Id {
    ERROR.with_borrow(|e| e.len() as Id)
}
