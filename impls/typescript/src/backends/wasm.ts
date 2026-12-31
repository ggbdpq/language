// 由本地 Core IR 直接编码。复合值接口与错误地址见 specs/wasm.md。
import type { IrExpr, IrFn, IrLocal, IrProg, IrStmt } from "../ir/model.js";
import { executable } from "./wasm-program.js";
import type { Type } from "../types/model.js";

const I32 = 0x7f, I64 = 0x7e;
export const ops: Record<string, number> = {
  "+": 0x7c, "-": 0x7d, "*": 0x7e, "/": 0x7f, "%": 0x81, "&": 0x83, "|": 0x84, "^": 0x85,
  "==": 0x51, "!=": 0x52, "<": 0x53, ">": 0x55, "<=": 0x57, ">=": 0x59,
};

export function leb(n: number | bigint, signed = false): number[] {
  let v = BigInt(n);
  if (!signed && v < 0n) throw Error("无效的 Wasm 索引");
  const out: number[] = [];
  while (v < (signed ? -64n : 0n) || v >= (signed ? 64n : 128n)) {
    out.push(128 | Number(v & 127n));
    v >>= 7n;
  }
  out.push(Number(v & 127n));
  return out;
}
export function blob(bytes: number[]): number[] { return [...leb(bytes.length), ...bytes]; }

export function compileWasm(prog: IrProg): Uint8Array {
  try {
    return library(prog);
  } catch (error) {
    if (!prog.main) throw error;
    return executable(prog);
  }
}

function library(prog: IrProg): Uint8Array {
  if (prog.globals.length || !prog.fns.length) throw Error("需要无全局变量的顶层函数");
  const funcs = new Map(prog.fns.map((fn, i) => [fn.name, i]));
  const data: number[] = [], types: number[] = [], exports: number[] = [], bodies: number[] = [];
  let memory = false;
  function fields(type: Type) {
    const t = type.kind === "slice" ? type.elem : type;
    const s = prog.structs.find(r => r.name === t?.sym?.name);
    if (t?.kind !== "struct" || !s?.fields.length || s.fields.some(f => f.typ.kind !== "int"))
      throw Error("需要仅含 int 字段的结构体");
    return s.fields;
  }
  function valtype(t: Type) {
    if (t.kind === "int") return I64;
    if (t.kind === "bool") return I32;
    fields(t);
    memory = true;
    return I32;
  }

  function body(fn: IrFn, result: boolean): number[] {
    const code: number[] = [], locals: number[] = [];
    const slots = new Map(fn.params.map((p, i) => [p, i]));
    const temp = (type: number) => fn.params.length + locals.push(type) - 1;
    function slot(local: IrLocal) {
      const i = slots.get(local);
      if (i === undefined) throw Error("找不到局部变量 " + local.name);
      return i;
    }
    function op(b: number, n: number | bigint) {
      code.push(b, ...leb(n, b === 0x41 || b === 0x42));
    }
    function binary(symbol: string) {
      const byte = ops[symbol];
      if (byte === undefined) throw Error("不支持运算 " + symbol);
      code.push(byte);
    }
    // 只合并同一局部记录的连续上下界检查，保留前缀的短路语义。
    function outside(left: IrExpr, right: IrExpr): boolean {
      const chain = left.kind === "binary" && left.op === "||" ? left : undefined;
      const low = chain?.r ?? left;
      if (low.kind !== "binary" || low.op !== "<" || right.kind !== "binary" || right.op !== ">" ||
          low.l.kind !== "field" || right.l.kind !== "field" || low.l.name !== right.l.name ||
          low.l.obj.kind !== "local_get" || right.l.obj.kind !== "local_get" || low.l.obj.local !== right.l.obj.local ||
          low.r.kind !== "const" || low.r.constKind !== "int" || right.r.kind !== "const" || right.r.constKind !== "int" ||
          low.r.i64 < 0n || low.r.i64 > right.r.i64) return false;
      if (chain) {
        expr(chain.l);
        code.push(4, I32, 0x41, 1, 5);
      }
      expr(low.l);
      op(0x42, low.r.i64);
      code.push(0x7d);
      op(0x42, right.r.i64 - low.r.i64);
      code.push(0x56);
      if (chain) code.push(11);
      return true;
    }
    function expr(e: IrExpr): void {
      switch (e.kind) {
        case "const":
          if (e.constKind === "int") return op(0x42, e.i64);
          if (e.constKind === "bool") return op(0x41, Number(e.b));
          break;
        case "local_get": return op(0x20, slot(e.local));
        case "field": {
          const i = fields(e.obj.typ).findIndex(f => f.name === e.name);
          if (i < 0) throw Error("未知字段 " + e.name);
          expr(e.obj);
          code.push(0x29, 3, ...leb(i * 8));
          return;
        }
        case "unary":
          if (e.op !== "!" && e.op !== "-") break;
          if (e.op === "-") op(0x42, 0);
          expr(e.x);
          code.push(e.op === "!" ? 0x45 : 0x7d);
          return;
        case "binary":
          if (e.op === "||" && outside(e.l, e.r)) return;
          expr(e.l);
          if (e.op === "&&" || e.op === "||") {
            code.push(4, I32);
            if (e.op === "&&") expr(e.r); else op(0x41, 1);
            code.push(5);
            if (e.op === "||") expr(e.r); else op(0x41, 0);
            code.push(11);
          } else {
            expr(e.r);
            if (e.l.typ.kind === "bool" && (e.op === "==" || e.op === "!="))
              code.push(e.op === "==" ? 0x46 : 0x47);
            else binary(e.op);
          }
          return;
        case "call": {
          if (e.builtin === "len" && e.args[0]?.typ.kind === "slice") {
            expr(e.args[0]);
            code.push(0x28, 2, 0, 0xad);
            return;
          }
          const id = e.fn && funcs.get(e.fn.name);
          if (id === undefined) break;
          e.args.forEach(expr);
          return op(0x10, id);
        }
        case "ctor": {
          if (!result) break;
          const arg = e.args[0];
          if (e.sym.name === "Ok" && arg) {
            expr(arg);
            return op(0x41, 0);
          }
          if (e.sym.name !== "Err" || arg?.kind !== "call" || arg.builtin !== "err") break;
          const msg = arg.args[0];
          if (msg?.kind !== "const" || msg.constKind !== "str") break;
          const bytes = Buffer.from(msg.s);
          const len = Buffer.alloc(4);
          len.writeUInt32LE(bytes.length);
          op(0x42, 0);
          op(0x41, 8 + data.length);
          data.push(...len, ...bytes);
          return;
        }
        case "try": {
          if (!result || e.x.typ.kind !== "result") break;
          expr(e.x);
          const err = temp(I32);
          op(0x22, err);
          code.push(4, 0x40, 0x42, 0);
          op(0x20, err);
          code.push(15, 11);
          return;
        }
        case "match": {
          const [a, b] = e.arms;
          if (e.arms.length !== 2 || a?.pat.kind !== "lit_pat" || a.pat.val.kind !== "const" ||
              a.pat.val.constKind !== "bool" || b?.pat.kind !== "wild_pat") break;
          expr(e.scrut);
          if (!a.pat.val.b) code.push(0x45);
          code.push(4, valtype(e.typ));
          expr(a.body);
          code.push(5);
          expr(b.body);
          code.push(11);
          return;
        }
      }
      throw Error("不支持表达式 " + e.kind);
    }

    function block(stmts: readonly IrStmt[], depth = -1) {
      for (const s of stmts) {
        switch (s.kind) {
          case "let":
            expr(s.init);
            slots.set(s.local, temp(valtype(s.local.typ)));
            op(0x21, slot(s.local));
            break;
          case "assign":
            if (s.target.kind !== "local_get") throw Error("需要局部赋值目标");
            if (s.op !== "=") expr(s.target);
            expr(s.val);
            if (s.op !== "=") binary(s.op.slice(0, -1));
            op(0x21, slot(s.target.local));
            break;
          case "return":
            if (s.val) expr(s.val);
            code.push(15);
            break;
          case "if":
            expr(s.cond);
            code.push(4, 0x40);
            block(s.then, depth + 1);
            code.push(5);
            block(s.els, depth + 1);
            code.push(11);
            break;
          case "for_in": {
            if (s.iter.typ.kind !== "slice") throw Error("需要结构体数组");
            const row = temp(I32), left = temp(I32);
            slots.set(s.variable, row);
            expr(s.iter);
            op(0x22, row);
            code.push(0x28, 2, 0);
            op(0x21, left);
            op(0x20, row);
            code.push(0x41, 8, 0x6a);
            op(0x21, row);
            code.push(2, 0x40);
            op(0x20, left);
            code.push(0x45, 13, 0, 3, 0x40, 2, 0x40);
            block(s.body, 0);
            code.push(11);
            op(0x20, row);
            op(0x41, fields(s.iter.typ).length * 8);
            code.push(0x6a);
            op(0x21, row);
            op(0x20, left);
            code.push(0x41, 1, 0x6b);
            op(0x22, left);
            code.push(13, 0, 11, 11);
            break;
          }
          case "break": case "continue":
            if (depth < 0) throw Error("循环外跳转");
            op(12, depth + (s.kind === "break" ? 2 : 0));
            break;
          default: throw Error("不支持语句 " + s.kind);
        }
      }
    }
    fn.params.forEach((p, i) => {
      if (p.typ.kind === "bool") {
        op(0x20, i);
        code.push(0x45, 0x45);
        op(0x21, i);
      }
    });
    block(fn.body);
    if (fn.ret) code.push(0);
    return [...leb(locals.length), ...locals.flatMap(t => [1, t]), ...code, 11];
  }

  for (const [i, fn] of prog.fns.entries()) {
    if (fn.recv || fn.typeParams.length || fn.extern) throw Error("需要非泛型的顶层函数");
    const result = fn.ret?.kind === "result" && fn.ret.params[0]?.kind === "int" && fn.ret.ret?.kind === "error";
    if (result) memory = true;
    types.push(0x60, ...blob(fn.params.map(p => valtype(p.typ))));
    types.push(...(result ? [2, I64, I32] : fn.ret ? [1, valtype(fn.ret)] : [0]));
    exports.push(...blob([...Buffer.from(fn.name)]), 0, ...leb(i));
    bodies.push(...blob(body(fn, result)));
  }
  if (data.length > 65528 || (memory && funcs.has("memory"))) throw Error("常量越界或 memory 导出冲突");
  const count = leb(prog.fns.length);
  const mod = [0, 97, 115, 109, 1, 0, 0, 0];
  const section = (id: number, payload: number[]) => mod.push(id, ...blob(payload));
  section(1, [...count, ...types]);
  section(3, [...count, ...prog.fns.flatMap((_, i) => leb(i))]);
  if (memory) {
    section(5, [1, 0, 2]);
    exports.push(...blob([...Buffer.from("memory")]), 2, 0);
  }
  section(7, [...leb(prog.fns.length + Number(memory)), ...exports]);
  section(10, [...count, ...bodies]);
  if (data.length) section(11, [1, 0, 0x41, 8, 11, ...blob(data)]);
  return Uint8Array.from(mod);
}
