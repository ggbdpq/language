;; 只有应用显式提供 dispatch 才链接。返回字符串由运行时的交换区接收。
(import "dispatch" (func $dispatch (param "request" string) (result string)))
(core module $alloc
  (import "lang" "host_buffer" (func $buf (param i32) (result i32)))
  (func (export "realloc") (param i32 i32 i32 i32) (result i32)
    local.get 3 call $buf))
(core instance $a (instantiate $alloc (with "lang" (instance $lang))))
(alias core export $a "realloc" (core func $realloc))
(core func $call (canon lower (func $dispatch) (memory $mem) (realloc $realloc)))
(core module $gate
  (import "lang" "memory" (memory 1))
  (import "lang" "pool" (global $pool i32))
  (import "lang" "host_request" (func $request (param i32 i32) (result i32)))
  (import "lang" "host_size" (func $size (result i32)))
  (import "lang" "host_result" (func $result (result i32)))
  (import "api" "call" (func $call (param i32 i32 i32)))
  (func (export "host") (param i32 i32) (result i32) (local $saved i64)
    ;; 临时借用常量区前 8 字节作为返回描述符，恢复后再让用户程序继续。
    global.get $pool i64.load local.set $saved
    local.get 0 local.get 1 call $request call $size global.get $pool call $call
    global.get $pool local.get $saved i64.store
    call $result))
(core instance $gateway (instantiate $gate (with "lang" (instance $lang))
    (with "api" (instance (export "call" (func $call))))))
