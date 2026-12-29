struct Item {
    price: i64,
    qty: i64,
    stock: i64,
}

struct Coupon {
    kind: i64,
    minimum: i64,
    value: i64,
}

fn subtotal(items: Vec[Item]) -> i64 throws i64 {
    if items.len() == 0 || items.len() > 1000 { throw 1 }
    var sum = 0
    for i in 0..items.len() {
        let item = items[i]
        if item.price < 1 || item.price > 1000000 || item.qty < 1 || item.qty > 999 {
            throw 2
        }
        if item.qty > item.stock { throw 3 }
        sum += item.price * item.qty
    }
    sum
}

fn checkout(items: Vec[Item], coupons: Vec[Coupon]) -> i64 throws i64 {
    var net = subtotal(items)?
    var seen = 0
    for i in 0..coupons.len() {
        let c = coupons[i]
        let rate = c.kind == 1
        if (!rate && c.kind != 2) || c.minimum < 0 || c.value < 1 || (rate && c.value > 10000) {
            throw 4
        }
        if (seen & c.kind) != 0 { throw 5 }
        seen = seen | c.kind
        if net < c.minimum { continue }
        if rate {
            let cut = net * c.value / 10000
            net -= if cut > 3000 { 3000 } else { cut }
        } else {
            net -= if c.value > net { net } else { c.value }
        }
    }
    let shipping = if net >= 9900 { 0 } else { 600 }
    net + shipping
}
