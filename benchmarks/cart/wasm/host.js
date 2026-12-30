// 同一段代码在 Node.js 和 Chromium 中运行。输入只含整数分，使用 i64 写入。
function runCart({ modules, adapter, fixtures }) {
    const { samples, groups, errors, batch, runs } = fixtures
    const bytes = base64 => Uint8Array.from(atob(base64), ch => ch.charCodeAt(0))
    const bridge = new WebAssembly.Module(bytes(adapter))
    const utf8 = new TextDecoder('utf-8', { fatal: true })
    const now = () => performance.now()
    function sample(n, fn) {
        const times = []
        for (let round = -1; round < 7; round++) {
            const start = now()
            for (let i = 0; i < n; i++) fn()
            if (round >= 0) times.push((now() - start) / n)
        }
        return times.sort((a, b) => a - b)[3]
    }
    const report = {}
    for (const [language, binary] of Object.entries(modules)) {
        const check = (got, want, label) => {
            if (got !== want) throw Error(language + ' ' + label + ': got ' + got + ', want ' + want)
        }
        const module = new WebAssembly.Module(bytes(binary))
        check(WebAssembly.Module.imports(module).length, 0, '核心模块导入')
        const instantiate = () => new WebAssembly.Instance(module).exports
        const initMs = sample(5, instantiate)
        const guest = instantiate()
        const { checkout, memory } = guest
        const driver = new WebAssembly.Instance(bridge, { guest }).exports
        const view = new DataView(memory.buffer)
        const initialBytes = view.byteLength
        const pack = (ptr, rows) => {
            if (ptr + 8 + 24 * rows.length > 122880) throw Error('输入超过临时区')
            view.setUint32(ptr, rows.length, true)
            let dst = ptr + 8
            for (const row of rows) {
                if (row.length !== 3) throw Error('错误的字段数量')
                for (const value of row) {
                    if (!Number.isSafeInteger(value)) throw Error('输入超出整数范围')
                    view.setBigInt64(dst, BigInt(value), true)
                    dst += 8
                }
            }
            return dst
        }
        const decode = ([value, error]) => {
            if (!error) {
                if (value < 0n || value > BigInt(Number.MAX_SAFE_INTEGER)) throw Error('非法成功金额 ' + value)
                return Number(value)
            }
            const len = view.getUint32(error, true)
            const msg = utf8.decode(new Uint8Array(memory.buffer, error + 4, len))
            const i = errors.indexOf(msg)
            if (i < 0) throw Error('未知错误 ' + msg)
            return -i - 1
        }
        const a = 65568
        function quote(items, coupons) {
            const b = pack(a, items)
            pack(b, coupons)
            return decode(checkout(a, b))
        }
        let count = 0
        for (const [name, items, coupons, due] of samples) {
            check(quote(items, coupons), due, name)
            count++
        }
        const [_, items, coupons, due] = samples[0]
        const copied = items.map(row => row.slice())
        const b = pack(a, copied)
        pack(b, coupons)
        copied[0][1] = 999
        check(decode(checkout(a, b)), due, '宿主改动不能影响已传入数据')
        view.setBigInt64(a + 16, 999n, true)
        check(items[0][1], 2, '模块改动不能影响原数组')
        check(decode(checkout(a, b)), -3, '缺货传播')
        check(quote(items, coupons), due, '失败后复用')

        for (const group of groups) {
            const { n, items, coupons, answers, total } = group
            const b = pack(a, items)
            pack(b, coupons)
            let sum = 0
            for (let i = 0; i < answers.length; i++) {
                const pos = a + 16 + (i % n) * 24
                view.setBigInt64(pos, BigInt(i % 53 === 0 ? 13 : 1 + i % 9), true)
                const got = decode(checkout(a, b))
                view.setBigInt64(pos, BigInt(items[i % n][1]), true)
                if (got !== answers[i]) {
                    const change = { n, order: i, row: i % n, qty: i % 53 === 0 ? 13 : 1 + i % 9 }
                    check(got, answers[i], 'fixtures.json ' + JSON.stringify(change))
                }
                sum += got
                count++
            }
            check(sum, total, n + ' 行总和')
            count++
        }
        check(count, 78255, '输出项数')
        const singleMs = sample(20000, () => check(quote(items, coupons), due, '单笔'))
        const batchMs = sample(1, () => {
            for (const { items, coupons, n, timed } of groups) {
                const b = pack(a, items)
                pack(b, coupons)
                check(driver.measure(a + 8, n, b + 8, coupons.length, 0, batch, runs),
                    BigInt(timed), '批量校验和')
            }
        })
        check(memory.buffer.byteLength, initialBytes, '临时内存稳定')
        report[language] = { count, initMs, singleMs, batchMs, pages: view.byteLength / 65536 }
    }
    return report
}
