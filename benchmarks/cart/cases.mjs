// 金额均为分。商品为 [单价, 数量, 库存]，券为 [种类, 门槛, 优惠值]。
const goods = [[4000, 2, 2], [2000, 1, 5]]
const rate = [1, 0, 1250]
const cash = [2, 9000, 800]
const one = price => [[price, 1, 1]]

export const cases = [
    ['先打折，满减门槛落空', goods, [rate, cash], 9350],
    ['先满减，再打折', goods, [cash, rate], 8650],
    ['门槛刚好满足', goods, [rate, [2, 8750, 800]], 8550],
    ['折扣向下取整', one(999), [rate], 1475],
    ['折扣封顶', one(50000), [rate], 47000],
    ['满减不抵运费', goods, [[2, 0, 12000]], 600],
    ['两张券抵完商品仍收运费', goods, [[1, 0, 10000], [2, 0, 10000]], 600],
    ['券后差一分包邮', goods, [[2, 0, 101]], 10499],
    ['券后恰好包邮', goods, [[2, 0, 100]], 9900],
    ['无券', goods, [], 10000],
    ['空车', [], [], -1],
    ['非法单价', one(0), [], -2],
    ['超出单价范围', one(1000001), [], -2],
    ['数量为零', [[200, 0, 3]], [], -2],
    ['数量超过上限', [[1, 1000, 1000]], [], -2],
    ['第二行缺货，先于坏券报错', [[1, 1, 1], [100, 2, 1]], [[9, 0, 1]], -3],
    ['非法券种', goods, [[3, 0, 1000]], -4],
    ['负门槛', goods, [[2, -1, 1]], -4],
    ['零面值', goods, [[2, 0, 0]], -4],
    ['超额比例', goods, [[1, 0, 10001]], -4],
    ['未达门槛也不允许重复', goods, [[1, 20000, 1], rate], -5],
    ['重复满减', goods, [cash, cash], -5],
    // 第五项指定同一商品行的重复次数。
    ['千行最大金额和折扣封顶', [[1000000, 999, 999]], [[1, 0, 10000]], 998999997000, 1000],
    ['超出行数上限', one(1), [], -1, 1001],
]

// 每轮只改一行，结算后恢复。每 53 单有一笔库存不足。
export const sizes = [4, 32, 128]
export const coupons = [[1, 1000, 1250], [2, 5000, 800]]
// 三种长度都与 9、53 互质。逐单核对完整周期，计时每组跑相同单量。
export const orderCount = (n, check) => check ? n * 9 * 53 : 200000

// 按行计算总价增量作独立参照，不复用被测实现的循环或错误传播逻辑。
export function* expected(n, count) {
    const prices = Array.from({ length: n }, (_, i) => (i * 73 + 129) % 700 + 20)
    const base = prices.reduce((sum, price, i) => sum + price * (1 + i % 4), 0)
    for (let order = 0; order < count; order++) {
        if (order % 53 === 0) {
            yield -3
            continue
        }
        const idx = order % n
        const gross = base + prices[idx] * (order % 9 - idx % 4)
        const discounted = gross < 1000 ? gross : gross - Math.min(3000, Math.floor(gross / 8))
        const net = discounted < 5000 ? discounted : discounted - 800
        yield net + (net < 9900 ? 600 : 0)
    }
}
