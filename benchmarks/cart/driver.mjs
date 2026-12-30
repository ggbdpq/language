import { cases, coupons, sizes, orderCount } from './cases.mjs'

const fields = { Item: ['price', 'qty', 'stock'], Coupon: ['kind', 'minimum', 'value'] }
const adapter = `
fn amount(items: [Item], coupons: [Coupon]): int {
    return match checkout(items, coupons) {
        Ok(due) => due
        Err(e) => match e.msg {
            "CART_SIZE" => -1
            "BAD_ITEM" => -2
            "NO_STOCK" => -3
            "BAD_COUPON" => -4
            "DUPLICATE" => -5
            _ => -99
        }
    }
}
`
const catcher = `
fn amount(items: Vec[Item], coupons: Vec[Coupon]) -> i64 {
    checkout(items, coupons) catch e { -e }
}
`

// 从同一份行数据构造三种原生容器。驱动不计入业务代码长度。
export function driver(file, check) {
    const lang = file.endsWith('.lang-go')
    const grace = file.endsWith('.grace')
    const ichor = file.endsWith('.ichor')
    const init = Object.entries(fields).map(([type, keys]) => {
        const name = type.toLowerCase() + 's'
        if (ichor) return keys.map(k => `var ${k} = Vec.new()`).join('\n')
        return lang ? `var ${name}: [${type}] = []` : `var ${name} = Vec[${type}].new()`
    }).join('\n')
    function push(type, values) {
        const keys = fields[type]
        if (ichor) return keys.map((k, i) => `${k}.push(${values[i]})`).join('\n')
        const name = type.toLowerCase() + 's'
        const row = `${type} { ${keys.map((k, i) => k + ': ' + values[i]).join(', ')} }`
        return lang ? `push(${name}, ${row})` : `${name}.push(${row})`
    }
    const pair = ichor ? `let items = Items { price: price, qty: qty, stock: stock }
let coupons = Coupons { kind: kind, minimum: minimum, value: value }` : ''
    const call = (ichor ? 'checkout' : 'amount') + '(items, coupons)'
    const functions = []
    function add(name, rows, discounts, repeat = 0) {
        const batch = typeof rows === 'number'
        const n = batch ? rows : repeat || rows.length
        const slot = ichor ? 'qty[idx]' : 'items[idx].qty'
        const item = batch ? ['(i * 73 + 129) % 700 + 20', '1 + i % 4', 12] : rows[0]
        const fill = batch || repeat
            ? `for i in 0..${n} {\n    ${push('Item', item).replaceAll('\n', '\n    ')}\n}`
            : rows.map(row => push('Item', row)).join('\n')
        const loop = `var sum = 0
for order in 0..${orderCount(n, check)} {
    let idx = order % ${n}
    ${slot} = if order % 53 == 0 { 13 } else { 1 + order % 9 }
    let due = ${call}
    ${slot} = 1 + idx % 4
    ${check ? 'println(due)' : ''}
    sum += due
}
println(sum)`
        const body = [init, fill, ...discounts.map(row => push('Coupon', row)), pair,
            batch ? loop : `println(${call})`,
            grace ? `assert items.len() == ${n}\nassert coupons.len() == ${discounts.length}` : '',
            lang ? '' : '0'].filter(Boolean).join('\n').replaceAll('\n', '\n    ')
        functions.push(`fn ${name}()${lang ? '' : ' -> i64'} {\n    ${body}\n}`)
        return `    ${name}()`
    }
    const calls = check ? cases.map(([, rows, discounts, , repeat], i) =>
        add('sample' + i, rows, discounts, repeat)) : []
    for (const n of sizes) calls.push(add('batch' + n, n, coupons))
    const main = lang ? 'fn main()' : 'pub fn main() -> i64'
    return (lang ? adapter : grace ? catcher : '\n') + functions.join('\n\n') +
        `\n\n${main} {\n${calls.join('\n')}\n${lang ? '' : '    0\n'}}\n`
}
