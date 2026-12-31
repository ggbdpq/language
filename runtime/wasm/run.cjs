const fs = require('node:fs')
const path = require('node:path')
const execute = require('./host.cjs')
try {
    const runtime = new WebAssembly.Module(fs.readFileSync(path.join(__dirname, 'lang_rt.wasm')))
    process.stdout.write(execute(fs.readFileSync(process.argv[2] || 0), runtime))
} catch (err) {
    console.error('Wasm: ' + err.message)
    process.exitCode = 1
}
