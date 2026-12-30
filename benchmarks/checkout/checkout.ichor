fn min(a: i64, b: i64) -> i64 {
    if a < b { a } else { b }
}

pub fn checkout(goods: i64, coupon: i64, tier: i64) -> i64 {
    if goods == 0 { return 0 }
    let discount = if tier == 1 { min(goods / 10, 3000) } else { 0 }
    let net = goods - discount
    let shipping = if net >= 9900 { 0 } else { 600 }
    net - min(coupon, net) + shipping
}
