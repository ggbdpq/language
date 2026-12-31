"""WASI 组件按次授权。资源由应用显式绑定，绝不把访客路径交给宿主打开。"""
import json
from pathlib import Path

import wasmtime as wt
from wasmtime import component

from component_link import link

HERE = Path(__file__).parent


def template(engine, runtime):
    # 只替换可信运行时的 host，保留其它 ABI 和原有无授权组件。
    exports = []
    for item in wt.Module(engine, runtime).exports:
        kind = {wt.FuncType: "func", wt.MemoryType: "memory", wt.GlobalType: "global"}.get(type(item.type))
        if kind is not None:
            source = "$gateway" if item.name == "host" else "$lang"
            exports.append(f'(export "{item.name}" ({kind} {source} "{item.name}"))')
    gateway = (HERE / "gateway.wat").read_text(encoding="utf-8")
    wat = (HERE / "command.wat").read_text(encoding="utf-8")
    program = '  (core instance $program (instantiate $app (with "lang" (instance $lang))))'
    if program not in wat:
        raise ValueError("缺少程序实例")
    bridge = gateway + "\n(core instance $granted " + "\n".join(exports) + ")"
    wat = wat.replace(program, bridge + "\n" + program.replace("$lang", "$granted"))
    return wt.wat2wasm(wat)


def execute(binary, *, reads=None, writes=None, urls=None, extern=None):
    def dispatch(_store, request):
        name, *args = json.loads(request)
        args = [int(x[0]) if isinstance(x, list) else x for x in args]
        resources = {"go.readFile": (reads, 1), "go.writeFile": (writes, 2), "go.httpGet": (urls, 1)}
        if name in resources:
            allowed, arity = resources[name]
            if len(args) != arity or not all(isinstance(x, str) for x in args):
                raise ValueError("invalid arguments: " + name)
            fn = (allowed or {}).get(args.pop(0))
        else:
            fn = (extern or {}).get(name)
        if fn is None:
            raise PermissionError("missing capability: " + name)
        result = fn(*args)
        if name == "go.writeFile":
            result = None
        if type(result) is int:
            result = [str(result)]
        elif result is not None and type(result) not in (bool, str, float):
            raise TypeError("unsupported extern result")
        return json.dumps(result, allow_nan=False)

    engine = wt.Engine()
    runtime = (HERE / "lang_rt.wasm").read_bytes()
    module = component.Component(engine, link(template(engine, runtime), runtime, binary))
    with component.Linker(engine) as linker, wt.Store(engine) as store:
        linker.add_wasip2()
        store.set_wasi(wt.WasiConfig())
        with linker.root() as root:
            root.add_func("dispatch", dispatch)
        run = linker.instantiate(store, module).get_func(store, "run")
        out = run(store)
        run.post_return(store)
        return out
