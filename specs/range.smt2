; CTRL-FORIN-003. z3 specs/range.smt2
; 预期 unsat, unsat, unsat, sat。最后一个模型反驳“有符号差值总能表示区间长度”。
(set-logic QF_BV)
(declare-const lo (_ BitVec 64))
(declare-const hi (_ BitVec 64))
(declare-const i (_ BitVec 64))
(define-fun next () (_ BitVec 64) (bvadd i (_ bv1 64)))
(define-fun active () Bool (and (bvsle lo i) (bvslt i hi)))

; 非空区间的第一项是 lo，空区间没有第一项。
(push)
(assert (= i lo))
(assert (xor active (bvslt lo hi)))
(check-sat)
(pop)

; 若循环体继续，i+1 不回绕、不超过 hi，剩余距离作为无符号整数严格递减。
(push)
(assert active)
(assert (not (and (bvslt i next) (bvsle next hi)
                  (bvult (bvsub hi next) (bvsub hi i)))))
(check-sat)
(pop)

; 一步后退出当且仅当刚刚消费的是最后一项。
(push)
(assert active)
(assert (xor (not (bvslt next hi)) (= next hi)))
(check-sat)
(pop)

(assert (bvslt lo hi))
(assert (bvslt (bvsub hi lo) (_ bv0 64)))
(check-sat)
(get-value (lo hi))
