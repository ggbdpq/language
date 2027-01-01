"""跨实现调用链回归。"""
import json
import tempfile
from pathlib import Path
from verify import CLI, run, same

cases = [
    ('fn leaf() { println(42) }', 'leaf()', ['IO']),
    ('fn leaf() { println(42) }', 'go leaf()', ['IO', 'SPAWN']),
    ('fn leaf() {}', 'leaf()', ['PURE']),
    ('extern "go" { fn leaf() }', 'leaf()', ['FFI']),
    ('fn leaf() { if false { wrap() } println(42) }', 'leaf()', ['IO']),
]

if __name__ == '__main__':
    with tempfile.TemporaryDirectory() as tmp:
        for leaf, call, expected in cases:
            src = f'{leaf}\nfn wrap() {{ {call} }}\nfn main() {{ wrap() }}\n'
            Path(tmp, 'main.lang-go').write_text(src, encoding='utf-8')
            for host, cli in CLI.items():
                rows = json.loads(run([*cli, 'inspect', 'effects', '--json'], tmp))['effects']
                effects = {r['name']: r['effects'] for r in rows}
                for name in ('main', 'wrap'):
                    same(effects[name], expected, (host, name, src))
            print(call, expected, '5/5')
