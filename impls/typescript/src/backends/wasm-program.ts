// 编译可执行 Core IR，Wasm 控制流与函数表直接驱动值运行时。
import type { IrExpr, IrStmt, IrProg, IrPat, IrLocal } from "../ir/model.js";
import { leb, blob, ops } from "./wasm.js";
const abi =
  "0reset 0list 0dict 1reference 1float 1text 1get 1arg 1closure 1leave 1iter 1advance 1current 1failed 1scope 1unscope 2define 2assign 2append 2at 2field 2variant 2tag 2payload 2range 2unary 2builtin 2enter 2method 3put 3binary 3slice 0mark 1reclaim 1array 2sum 2param 1snapshot 1enter0 2enter1 3enter2 2method1 3method2 1builtin0 2builtin1 3builtin2 1variant0 2variant1 3variant2 4unbox_int 5box_int 6int_slot 2row 3member 3slot 2project 2host 2spawn 1pending 0resume".split(
    " ",
  );
const ids = new Map(abi.map((a, i) => [a.slice(1), i]));

export function executable(prog: IrProg): Uint8Array {
  const data: number[] = [],
    bodies: number[][] = [];
  const names = new Map<string, number>();
  let c: number[] = [],
    locals = 0;
  const num = (x: number) => {
    c.push(65, ...leb(x, true));
  };
  const key = (s: string) => {
    if (!names.has(s)) {
      const b = Buffer.from(s),
        size = Buffer.alloc(4);
      size.writeUInt32LE(b.length);
      names.set(s, data.length);
      if (data.length + b.length + 4 > 65536)
        throw Error("Wasm 常量区超过 64 KiB");
      data.push(...size, ...b);
    }
    num(names.get(s)!);
  };
  const rt = (name: string) => {
    const i = ids.get(name);
    if (i === undefined) throw Error("缺少运行时方法 " + name);
    c.push(16, i);
  };
  const save = () => {
    c.push(33, ...leb(locals));
    return locals++;
  };
  const get = (i: number) => {
    c.push(32, ...leb(i));
  };
  const invoke = () => {
    c.push(17, 0, 0);
    rt("leave");
  };
  function seq(items: readonly IrExpr[]) {
    rt("list");
    for (const item of items) {
      expr(item);
      rt("append");
    }
  }
  function callArgs(kind: string, args: readonly IrExpr[]) {
    if (args.length > 2) {
      seq(args);
      rt(kind);
      return;
    }
    args.forEach((arg, i) => {
      expr(arg);
      if (i + 1 < args.length) rt("snapshot");
    });
    rt(kind + args.length);
  }
  function bind(p: IrPat, n: number) {
    if (p.kind === "bind_pat") {
      key(p.name);
      get(n);
      rt("define");
      c.push(26);
    } else if (p.kind === "ctor_pat")
      p.subs.forEach((sub, i) => {
        get(n);
        num(i);
        rt("payload");
        bind(sub, save());
      });
  }
  const slots = new Map(prog.structs.map(s => [s.name, new Map(s.fields.map((f, i) => [f.name, i]))]));
  const rowFields = new Map<string, number>();
  function field(e: Extract<IrExpr, { kind: "field" }>, raw = false) {
    const slot = rowFields.get(e.name);
    if (slot !== undefined) {
      get(slot);
      if (raw) rt("unbox_int");
      return;
    }
    expr(e.obj);
    key(e.name);
    const t = e.obj.typ;
    const pos = t.kind === "struct" && t.sym ? slots.get(t.sym.name)?.get(e.name) : undefined;
    if (pos === undefined) {
      rt("field");
      if (raw) rt("unbox_int");
    } else {
      num(pos);
      rt(raw ? "int_slot" : "slot");
    }
  }
  function intOp(e: Extract<IrExpr, { kind: "binary" }>) {
    return e.l.typ.kind === "int" && e.r.typ.kind === "int" && e.op !== "/" && e.op !== "%"
      ? ops[e.op] : undefined;
  }
  // 连续的整数运算留在 i64 操作数栈，除、余和移位仍使用原有检查。
  function integer(e: IrExpr) {
    if (e.kind === "const" && e.constKind === "int") {
      c.push(66, ...leb(e.i64, true));
    } else if (e.kind === "binary" && intOp(e)) {
      integer(e.l);
      integer(e.r);
      c.push(ops[e.op]!);
    } else if (e.kind === "field") {
      field(e, true);
    } else {
      expr(e);
      rt("unbox_int");
    }
  }
  function expr(e: IrExpr | undefined): void {
    if (!e) {
      num(0);
      return;
    }
    switch (e.kind) {
      case "const":
        if (e.constKind === "bool") {
          num(1 + Number(e.b));
        } else if (e.constKind === "int") {
          if (e.i64 >= -1073741824n && e.i64 < 1073741824n) num(Number(e.i64) - 1073741824);
          else {
            integer(e);
            rt("box_int");
          }
        } else if (e.constKind === "str") {
          key(e.s);
          rt("text");
        } else {
          key(String(e.f64));
          rt(e.constKind);
        }
        break;
      case "local_get":
        key(e.local.name);
        rt("get");
        break;
      case "fn_get":
        key(e.name);
        rt("get");
        break;
      case "fn_lit":
        fn(e.params, e.body);
        break;
      case "ctor":
        key(e.sym!.name);
        callArgs("variant", e.args);
        break;
      case "call":
        if (e.builtin) {
          key(e.builtin);
          if (e.builtin !== "recv") {
            callArgs("builtin", e.args);
            break;
          }
          expr(e.args[0]!);
          const ch = save();
          c.push(3, 64);
          get(ch);
          rt("pending");
          c.push(4, 64);
          rt("resume");
          invoke();
          c.push(26, 12, 1, 11, 11);
          get(ch);
          rt("builtin1");
        } else if (e.method) {
          key(e.method.name);
          callArgs("method", [e.recv!, ...e.args]);
          invoke();
        } else {
          if (e.callee) expr(e.callee);
          else {
            key(e.fn!.name);
            rt("get");
          }
          callArgs("enter", e.args);
          invoke();
        }
        break;
      case "try": {
        expr(e.x);
        const n = save();
        get(n);
        rt("failed");
        c.push(4, 64);
        get(n);
        c.push(15, 11);
        get(n);
        num(0);
        rt("payload");
        break;
      }
      case "unary":
        if (e.op === "&" && e.x.kind === "local_get") {
          key(e.x.local.name);
          rt("reference");
          break;
        }
        key(e.op);
        expr(e.x);
        rt("unary");
        break;
      case "binary":
        if (intOp(e)) {
          integer(e);
          if (ops[e.op]! < 0x60) c.push(65, 1, 106);
          else rt("box_int");
        } else if (e.op === "&&" || e.op === "||") {
          expr(e.l);
          c.push(65, 2, 70);
          c.push(4, 127);
          if (e.op === "&&") {
            expr(e.r);
            c.push(5);
            num(1);
          } else {
            num(2);
            c.push(5);
            expr(e.r);
          }
          c.push(11);
        } else {
          key(e.op);
          expr(e.l);
          expr(e.r);
          rt("binary");
        }
        break;
      case "match": {
        expr(e.scrut);
        const n = save();
        for (const { pat, body } of e.arms) {
          if (pat.kind === "lit_pat") {
            key("==");
            get(n);
            expr(pat.val);
            rt("binary");
            c.push(65, 2, 70);
          } else if (pat.kind === "ctor_pat") {
            get(n);
            key(pat.sym!.name);
            rt("tag");
          } else num(1);
          c.push(4, 127);
          num(0);
          rt("scope");
          c.push(26);
          bind(pat, n);
          expr(body);
          rt("unscope");
          c.push(5);
        }
        c.push(0);
        for (const _ of e.arms) c.push(11);
        break;
      }
      case "slice_lit":
        seq(e.elems);
        rt("array");
        break;
      case "map_lit":
        rt("dict");
        e.keys.forEach((k, i) => {
          expr(k);
          expr(e.vals[i]);
          rt("put");
        });
        break;
      case "struct_lit":
        key(e.struct!.name);
        num(e.fields.length);
        rt("row");
        for (const f of e.fields) {
          key(f.name);
          expr(f.val);
          rt("member");
        }
        break;
      case "index":
        expr(e.obj);
        expr(e.idx);
        rt("at");
        break;
      case "field":
        field(e);
        break;
      case "range":
        expr(e.lo);
        expr(e.hi);
        rt("range");
        break;
      case "slice":
        expr(e.obj);
        expr(e.lo);
        expr(e.hi);
        rt("slice");
        break;
      default:
        throw Error("Wasm 不支持表达式 " + e.kind);
    }
  }
  function loopHead() {
    rt("mark");
    const base = save();
    c.push(2, 64, 3, 64);
    get(base);
    rt("reclaim");
    c.push(26);
  }

  // 仅对只读行投影。未知调用、取址、遮蔽以及字段写入均保留普通迭代。
  function project(loop: Extract<IrStmt, { kind: "for_in" }>): boolean {
    const fields = new Set<string>();
    function pure(e?: IrExpr): boolean {
      switch (e?.kind) {
        case "const": return true;
        case "local_get": return e.local.name !== loop.variable.name;
        case "field":
          if (e.obj.kind !== "local_get" || e.obj.local.name !== loop.variable.name ||
              e.obj.typ.kind !== "struct" || e.typ.kind !== "int") return false;
          fields.add(e.name);
          return true;
        case "binary": return pure(e.l) && pure(e.r);
        case "unary": return e.op !== "&" && pure(e.x);
        case "match": return pure(e.scrut) && e.arms.every(a =>
          (a.pat.kind === "lit_pat" || a.pat.kind === "wild_pat") && pure(a.body));
        case "call": return e.builtin === "err" && e.args.length === 1 && pure(e.args[0]);
        case "ctor": return e.args.length === 1 && pure(e.args[0]);
        default: return false;
      }
    }
    function safe(s: IrStmt): boolean {
      switch (s.kind) {
        case "if": return pure(s.cond) && s.then.every(safe) && s.els.every(safe);
        case "assign": return s.target.kind === "local_get" && s.target.typ.kind === "int" && pure(s.val);
        case "let": return s.local.name !== loop.variable.name && pure(s.init);
        case "return": return pure(s.val);
        case "break": case "continue": return true;
        default: return false;
      }
    }
    if (loop.iterKind !== "slice" || !loop.body.every(safe) || !fields.size) return false;
    key([...fields].join(","));
    rt("project");
    const ptr = save();
    get(ptr);
    get(ptr);
    c.push(40, 2, 0, 106);
    const limit = save();
    loopHead();
    get(ptr);
    get(limit);
    c.push(70, 13, 1);
    for (const name of fields) {
      get(ptr);
      c.push(40, 2, ...leb((rowFields.size + 1) * 4));
      rowFields.set(name, save());
    }
    get(ptr);
    num(fields.size * 4);
    c.push(106, 33, ...leb(ptr));
    num(0);
    rt("scope");
    c.push(26);
    block(loop.body, 0);
    rowFields.clear();
    num(0);
    rt("unscope");
    c.push(26, 12, 0, 11, 11);
    return true;
  }
  function block(stmts: readonly IrStmt[], depth = -1) {
    for (const s of stmts) {
      switch (s.kind) {
        case "let":
          key(s.local.name);
          expr(s.init);
          rt("define");
          break;
        case "eval":
          expr(s.x);
          break;
        case "return":
          expr(s.val);
          c.push(15);
          continue;
        case "assign": {
          const t = s.target;
          if (t.kind === "local_get") key(t.local.name);
          else if (t.kind === "field") {
            expr(t.obj);
            key(t.name);
            rt("text");
          } else if (t.kind === "index") {
            expr(t.obj);
            expr(t.idx);
          } else throw Error("无效赋值目标");
          if (s.op !== "=") {
            const k = save(),
              obj = t.kind === "local_get" ? undefined : save();
            if (obj !== undefined) get(obj);
            get(k);
            key(s.op === "+=" ? s.op : s.op.slice(0, -1));
            if (obj !== undefined) get(obj);
            get(k);
            rt(obj === undefined ? "get" : "at");
          }
          expr(s.val);
          if (s.op !== "=") rt("binary");
          rt(t.kind === "local_get" ? "assign" : "put");
          break;
        }
        case "if":
          expr(s.cond);
          c.push(65, 2, 70);
          rt("scope");
          c.push(4, 64);
          block(s.then, depth + 1);
          c.push(5);
          block(s.els, depth + 1);
          c.push(11);
          num(0);
          rt("unscope");
          c.push(26);
          continue;
        case "while":
          loopHead();
          expr(s.cond);
          c.push(65, 2, 70);
          c.push(69, 13, 1);
          num(0);
          rt("scope");
          c.push(26);
          block(s.body, 0);
          num(0);
          rt("unscope");
          c.push(26);
          c.push(12, 0, 11, 11);
          continue;
        case "for_in": {
          expr(s.iter);
          if (project(s)) continue;
          const a = s.body.length === 1 ? s.body[0] : undefined;
          const accum = a?.kind === "assign" && a.op === "+=" &&
            a.target.kind === "local_get" && a.val.kind === "local_get" &&
            a.val.local.name === s.variable.name && a.target.local.name !== s.variable.name
            ? a.target.local.name : undefined;
          if (accum !== undefined) {
            const source = save();
            get(source);
            key(accum);
            rt("sum");
            c.push(69, 4, 64);
            get(source);
          }
          rt("iter");
          const it = save();
          loopHead();
          get(it);
          rt("advance");
          c.push(69, 13, 1);
          num(0);
          rt("scope");
          c.push(26);
          key(s.variable.name);
          get(it);
          rt("current");
          rt("define");
          c.push(26);
          block(s.body, 0);
          num(0);
          rt("unscope");
          c.push(26);
          c.push(12, 0, 11, 11);
          if (accum !== undefined) c.push(11);
          continue;
        }
        case "break":
        case "continue":
          for (let i = 0; i <= depth; i++) {
            num(0);
            rt("unscope");
            c.push(26);
          }
          c.push(12, ...leb(depth + Number(s.kind === "break")));
          continue;
        case "spawn":
          key(s.fn!.name);
          rt("get");
          seq(s.args);
          rt("spawn");
          break;
        case "fn_def":
          key(s.fn.name);
          fn(s.fn.params, s.fn.body);
          rt("define");
          break;
      }
      c.push(26);
    }
  }
  function finish() {
    bodies.push(blob([1, ...leb(locals), 127, ...c, 65, 0, 11]));
  }
  function fn(params: readonly IrLocal[], stmts: readonly IrStmt[], host?: string) {
    const outer = c,
      saved = locals;
    c = [];
    locals = 0;
    params.forEach((v, i) => {
      key(v.name);
      num(i);
      rt("param");
      c.push(26);
    });
    if (host) {
      key(host);
      num(params.length);
      rt("host");
      c.push(15);
    } else block(stmts);
    finish();
    c = outer;
    locals = saved;
    num(bodies.length - 1);
    rt("closure");
  }
  rt("reset");
  c.push(26);
  for (const f of prog.fns) {
    key(f.recv ? f.recv.typ.sym!.name + "." + f.name : f.name);
    fn(f.recv ? [f.recv, ...f.params] : f.params, f.body, f.extern ? f.externHost + "." + f.name : undefined);
    rt("define");
    c.push(26);
  }
  block(prog.globals);
  key("main");
  rt("get");
  rt("enter0");
  invoke();
  c.push(26);
  finish();
  const n = bodies.length;
  const mod = [0, 97, 115, 109, 1, 0, 0, 0];
  const section = (id: number, b: number[]) => {
    mod.push(id, ...blob(b));
  };
  const imp = (name: string, ...kind: number[]) => [
    ...blob([...Buffer.from("lang")]),
    ...blob([...Buffer.from(name)]),
    ...kind,
  ];
  section(1, [
    7,
    ...[0, 1, 2, 3].flatMap((i) => [96, i, ...Array(i).fill(127), 1, 127]),
    96, 1, 127, 1, 126, 96, 1, 126, 1, 127, 96, 3, 127, 127, 127, 1, 126,
  ]);
  section(2, [
    ...leb(abi.length + 2),
    ...abi.flatMap((a) => imp(a.slice(1), 0, Number(a[0]))),
    ...imp("memory", 2, 0, 1),
    ...imp("pool", 3, 127, 0),
  ]);
  section(3, [...leb(n), ...Array(n).fill(0)]);
  section(4, [1, 112, 0, ...leb(n)]);
  section(7, [
    1,
    ...blob([...Buffer.from("main")]),
    0,
    ...leb(abi.length + n - 1),
  ]);
  section(9, [
    1,
    0,
    65,
    0,
    11,
    ...leb(n),
    ...bodies.flatMap((_, i) => leb(abi.length + i)),
  ]);
  section(10, [...leb(n), ...bodies.flat()]);
  section(11, [1, 0, 35, 0, 11, ...blob(data)]);
  return Uint8Array.from(mod);
}
