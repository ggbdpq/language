import { cases, coupons, expected, orderCount, sizes } from '../cases.mjs'
import { writeFileSync } from 'node:fs'

const batch = 512
const runs = 128
const groups = sizes.map(n => {
    const items = Array.from({length: n}, (_, i) => [(i * 73 + 129) % 700 + 20, 1 + i % 4, 12])
    const answers = Array.from(expected(n, orderCount(n, true)))
    const total = answers.reduce((a, b) => a + b, 0)
    let timed = 0
    for (const due of expected(n, batch * runs)) if (due >= 0) timed += due
    return { n, items, coupons, answers, total, timed }
})
const samples = cases.map(([name, items, coupons, due, repeat]) =>
    [name, repeat ? Array(repeat).fill(items[0]) : items, coupons, due])
const errors = ['CART_SIZE', 'BAD_ITEM', 'NO_STOCK', 'BAD_COUPON', 'DUPLICATE']
writeFileSync(process.argv[2], JSON.stringify({ samples, groups, errors, batch, runs }))
