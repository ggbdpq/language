"""为两个空 core module 填入实际模块，保留后续的适配器和组件类型。"""


def link(template: bytes, first: bytes, second: bytes) -> bytes:
    # WAT 的内联 core module 不接受 binary 文本。按组件段号替换两个空模块。
    modules = [second, first]
    out = bytearray(template[:8])
    i = 8
    while i < len(template):
        tag = template[i]
        i += 1
        n = shift = 0
        while True:
            x = template[i]
            i += 1
            n |= (x & 127) << shift
            if x < 128:
                break
            shift += 7
        part = modules.pop() if tag == 1 and modules else template[i : i + n]
        i += n
        out.append(tag)
        size = len(part)
        while size >= 128:
            out.append(128 | (size & 127))
            size >>= 7
        out.append(size)
        out.extend(part)
    if modules:
        raise ValueError("缺少核心模块")
    return bytes(out)
