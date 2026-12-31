(component
  (core module $runtime)
  (core module $app)
  (core instance $lang (instantiate $runtime))
  (core instance $program (instantiate $app (with "lang" (instance $lang))))
  (alias core export $lang "memory" (core memory $mem))
  ;; 每次执行独占实例。main 返回后可用常量区头部传递 stdout 的地址和长度。
  (core module $adapter
    (import "lang" "memory" (memory 1))
    (import "lang" "pool" (global $pool i32))
    (import "lang" "stdout_ptr" (func $ptr (result i32)))
    (import "lang" "stdout_len" (func $len (result i32)))
    (import "app" "main" (func $main (result i32)))
    (func (export "run") (result i32)
      call $main drop
      global.get $pool call $ptr i32.store
      global.get $pool call $len i32.store offset=4
      global.get $pool))
  (core instance $bridge (instantiate $adapter
    (with "lang" (instance $lang))
    (with "app" (instance $program))))
  (alias core export $bridge "run" (core func $run))
  (func (export "run") (result string) (canon lift (core func $run) (memory $mem))))
