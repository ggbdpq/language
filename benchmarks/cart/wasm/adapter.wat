;; 三类宿主共用的购物车调用驱动。只装配参数、变更一行数量并调用被测模块。
(module
  (import "guest" "memory" (memory 2))
  (import "guest" "checkout" (func $quote (param i32 i32) (result i64 i32)))
  ;; 第一页为只读常量。第二页起每次调用复用一块临时内存。
  (func (export "pages") (result i32) memory.size)
  (global $next (mut i32) (i32.const 65568))
  (func (export "reset") (param i32)
    i32.const 65568 global.set $next)
  (func (export "reset64") (param i64)
    i32.const 65568 global.set $next)
  (func (export "realloc") (param $old i32) (param i32 i32) (param $size i32) (result i32)
    ;; 只接受本组件的两个新列表，元组中每项是三个 s64。
    local.get $old if unreachable end
    local.get $size i32.const 24576 i32.gt_u if unreachable end
    global.get $next i32.const 8 i32.add
    global.get $next local.get $size i32.add i32.const 8 i32.add global.set $next)
  (func $header (param $ptr i32) (param $n i32) (result i32)
    local.get $n i32.eqz if i32.const 65552 return end
    local.get $ptr i32.const 8 i32.sub local.tee $ptr
    local.get $n i32.store
    local.get $ptr)
  ;; Canonical ABI result<s64, string>，判别位后 8 字节对齐。
  (func $save (param $price i64) (param $err i32) (param $out i32)
    local.get $out local.get $err i32.eqz i32.eqz i32.store8
    local.get $err
    if
      local.get $out local.get $err i32.const 4 i32.add i32.store offset=8
      local.get $out local.get $err i32.load i32.store offset=12
    else
      local.get $out local.get $price i64.store offset=8
    end)
  (func (export "checkout") (param i32 i32 i32 i32) (result i32)
    local.get 0 local.get 1 call $header
    local.get 2 local.get 3 call $header
    call $quote i32.const 65536 call $save
    i32.const 65536)
  ;; 每批最多 512 单，固定的输出区与两块输入区不重叠。
  (func $batch (export "batch") (param $items i32) (param $n i32)
        (param $coupons i32) (param $m i32) (param $start i32) (param $count i32) (result i32)
    (local $i i32) (local $row i32) (local $old i64) (local $order i32)
    local.get $n i32.eqz if unreachable end
    local.get $count i32.const 512 i32.gt_u if unreachable end
    local.get $items local.get $n call $header local.set $items
    local.get $coupons local.get $m call $header local.set $coupons
    block
      loop
        local.get $i local.get $count i32.ge_u br_if 1
        local.get $start local.get $i i32.add local.tee $order
        local.get $n i32.rem_u i32.const 24 i32.mul local.get $items i32.add
        local.tee $row i64.load offset=16 local.set $old
        local.get $row
        local.get $order i32.const 53 i32.rem_u
        if (result i64)
          local.get $order i32.const 9 i32.rem_u i32.const 1 i32.add i64.extend_i32_u
        else
          i64.const 13
        end
        i64.store offset=16
        local.get $items local.get $coupons call $quote
        i32.const 122880 local.get $i i32.const 16 i32.mul i32.add call $save
        local.get $row local.get $old i64.store offset=16
        local.get $i i32.const 1 i32.add local.set $i br 0
      end
    end
    i32.const 65536 i32.const 122880 i32.store
    i32.const 65536 local.get $count i32.store offset=4
    i32.const 65536)
  ;; 计时只把成功金额的总和传回宿主。逐单验证另行读取整个结果列表。
  (func $sum (param i32 i32 i32 i32 i32 i32) (result i64)
    (local $sum i64) (local $ptr i32)
    local.get 0 local.get 1 local.get 2 local.get 3 local.get 4 local.get 5 call $batch drop
    i32.const 122880 local.set $ptr
    block
      loop
        local.get 5 i32.eqz br_if 1
        local.get $ptr i32.load8_u i32.eqz
        if
          local.get $sum local.get $ptr i64.load offset=8 i64.add local.set $sum
        end
        local.get $ptr i32.const 16 i32.add local.set $ptr
        local.get 5 i32.const 1 i32.sub local.set 5 br 0
      end
    end
    local.get $sum)
  (func (export "measure") (param i32 i32 i32 i32 i32 i32) (param $runs i32) (result i64)
    (local $total i64)
    block
      loop
        local.get $runs i32.eqz br_if 1
        local.get $total
        local.get 0 local.get 1 local.get 2 local.get 3 local.get 4 local.get 5
        call $sum i64.add local.set $total
        local.get 5 local.get 4 i32.add local.set 4
        local.get $runs i32.const 1 i32.sub local.set $runs
        br 0
      end
    end
    local.get $total))
