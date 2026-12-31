package conformance

// verify.go：lang-go verify 的管线（v0.8）。
// parse → resolve → typecheck → hir → ir → effect → compile → execute → differential。
// effect 自 IR 推导（graph.Effects 唯一入口），实现序在 ir 之后；呈现名保持管线语义。
// 任一阶段失败即停——后续阶段不列（输出只含已完成与失败阶段）。

import (
	"bytes"
	"errors"
	"fmt"
	"lang-go/internal/gen"
	"lang-go/internal/genjs"
	"lang-go/internal/genwasm"
	"lang-go/internal/graph"
	"lang-go/internal/hir"
	"lang-go/internal/interp"
	"lang-go/internal/ir"
	"lang-go/internal/irinterp"
	"lang-go/internal/load"
	"lang-go/internal/pipeline"
	"lang-go/internal/syntax"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Stage 单阶段结果.
type Stage struct {
	Name    string `json:"stage"`
	OK      bool   `json:"ok"`
	Skipped bool   `json:"skipped,omitempty"`
	Note    string `json:"note,omitempty"`
}

// VerifyResult 全管线结果.
type VerifyResult struct {
	Success     bool    `json:"success"`
	Stages      []Stage `json:"stages"`
	StdoutBytes int     `json:"stdoutBytes,omitempty"` // differential 通过时：参与各路一致的 stdout 字节数
	ExitCode    int     `json:"exitCode,omitempty"`
}

// VerifyDir 对程序目录（目录即包）走全管线.
func VerifyDir(dir string) VerifyResult {
	return VerifyProgram(dir, false)
}

// VerifyProgram 保持四路默认值，显式选择 Wasm 时任一路缺失都不能报告五路通过。
func VerifyProgram(dir string, wasm bool) VerifyResult {
	res := VerifyResult{}
	// 1) parse：装载即解析（目录即包，含 import 展开）
	prog, _, err := load.Program(dir, false)
	if err != nil {
		return res.fail("parse", err.Error())
	}

	res.ok("parse", "")

	// 2+3) resolve / typecheck：前端一次跑完，按稳定码分段呈现
	// （E1xxx 词法 / E2xxx resolver → resolve；E3xxx 类型 / E4xxx 模式 → typecheck）
	diags, _ := pipeline.CheckStmts(prog)

	var resolveDiags, typeDiags []pipeline.Diagnostic

	for _, d := range diags {
		if strings.HasPrefix(d.Code, "E3") || strings.HasPrefix(d.Code, "E4") {
			typeDiags = append(typeDiags, d)
		} else {
			resolveDiags = append(resolveDiags, d)
		}
	}

	if len(resolveDiags) > 0 {
		return res.fail("resolve", pipeline.FormatDiags(resolveDiags))
	}

	res.ok("resolve", "")

	if len(typeDiags) > 0 {
		return res.fail("typecheck", pipeline.FormatDiags(typeDiags))
	}

	res.ok("typecheck", "")

	// 4) hir validate：构建成功 + 全树遍历可达（v0.8 为结构完整性检查，深度不变量随 v0.9 加固）
	a, aerr := pipeline.AnalyzeStmts(prog)
	if aerr != nil {
		return res.fail("hir", aerr.Error())
	}

	h := a.HIR
	nodes := 0

	hir.WalkProg(h, func(hir.Stmt) { nodes++ }, func(hir.Expr) { nodes++ }, nil)

	if nodes == 0 {
		return res.fail("hir", "遍历覆盖为 0（结构不完整）")
	}

	res.ok("hir", fmt.Sprintf("%d 节点", nodes))

	// 5) ir validate：lower 成功且非空
	ip := a.Prog
	if ip == nil {
		return res.fail("ir", "lower 产物为空")
	}

	res.ok("ir", "")

	// 6) effect：效果面可推导（自 IR；效果约束检查随效果系统落地）
	effects := graph.Effects(ip)
	res.ok("effect", fmt.Sprintf("%d 项", len(effects)))

	tmp, err := os.MkdirTemp("", "langgo-verify")
	if err != nil {
		return res.fail("compile", "临时目录: "+err.Error())
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	if err := compileTargets(tmp, ip, wasm); err != nil {
		return res.fail("compile", err.Error())
	}

	targets := "go+js"
	if wasm {
		targets += "+wasm"
	}

	res.ok("compile", targets+" 产物")

	return res.execute(tmp, prog, ip, wasm)
}

func (res *VerifyResult) fail(name, note string) VerifyResult {
	res.Stages = append(res.Stages, Stage{Name: name, Note: note})
	return *res
}

func (res *VerifyResult) ok(name, note string) {
	res.Stages = append(res.Stages, Stage{Name: name, OK: true, Note: note})
}

func compileTargets(tmp string, ip *ir.Prog, wasm bool) error {
	// 7) compile：→Go 产物可编译（宿主工具链）+ →JS 产物可生成
	goSrc, err := gen.Transpile(ip)
	if err != nil {
		return fmt.Errorf("→Go 转译: %w", err)
	}

	jsSrc, err := genjs.TranspileJS(ip)
	if err != nil {
		return fmt.Errorf("→JS 转译: %w", err)
	}

	if err := os.WriteFile(filepath.Join(tmp, "out.mjs"), []byte(jsSrc), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, "main.go"), []byte(goSrc), 0o644); err != nil {
		return err
	}

	if err := tool(tmp, 60*time.Second, "go", "build", "-o", "prog.exe", "main.go"); err != nil {
		return fmt.Errorf("go build: %w", err)
	}

	if wasm {
		if ip.Main == nil {
			return errors.New("wasm 缺少入口 main")
		}

		data, err := genwasm.Compile(ip, true)
		if err != nil {
			return fmt.Errorf("wasm: %w", err)
		}

		if err := os.WriteFile(filepath.Join(tmp, "main.wasm"), data, 0o600); err != nil {
			return err
		}
	}

	return nil
}

func runWasm(tmp string) (string, error) {
	runner := os.Getenv("LANG_WASM_RUNNER")
	if runner == "" {
		_, file, _, _ := runtime.Caller(0)
		runner = filepath.Join(filepath.Dir(file), "../../../../runtime/wasm/run.cjs")
	}

	return runVerified(tmp, true, "node", runner, "main.wasm")
}

// 默认四路保留原行为。五路模式要求所有外部进程退出码为 0 且 stderr 为空。
func runVerified(tmp string, strict bool, name string, args ...string) (string, error) {
	stdout, stderr, err := runCapture(tmp, name, args...)
	if err != nil {
		return "", err
	}

	if strict && stderr != "" {
		return "", errors.New(stderr)
	}

	return stdout, nil
}

func (res VerifyResult) execute(tmp string, prog []syntax.Stmt, ip *ir.Prog, wasm bool) VerifyResult {
	// 8) execute：AST、IR、Go、JS 和显式启用的 Wasm。
	var outInterp bytes.Buffer
	if err := interp.New(&outInterp).Run(prog); err != nil {
		return res.fail("execute", "解释器: "+err.Error())
	}

	var outIRI bytes.Buffer
	if err := irinterp.New(&outIRI).Run(ip); err != nil {
		return res.fail("execute", "IR 解释器: "+err.Error())
	}

	outGo, err := runVerified(tmp, wasm, filepath.Join(tmp, "prog.exe"))
	if err != nil {
		return res.fail("execute", "→Go: "+err.Error())
	}

	var outJS, note string

	if _, err := exec.LookPath("node"); err != nil {
		if wasm {
			return res.fail("execute", "Wasm 缺少 Node.js 宿主")
		}

		note = "宿主缺 node，JS 路不执行（差分降级为三方）"

		outJS = outGo
	} else {
		outJS, err = runVerified(tmp, wasm, "node", filepath.Join(tmp, "out.mjs"))
		if err != nil {
			return res.fail("execute", "→JS: "+err.Error())
		}
	}

	var outWasm string
	if wasm {
		outWasm, err = runWasm(tmp)
		if err != nil {
			return res.fail("execute", "Wasm: "+err.Error())
		}
	}

	res.ok("execute", note)

	return res.compare(outInterp.String(), outIRI.String(), outGo, outJS, outWasm, wasm)
}

func (res VerifyResult) compare(ast, iri, outGo, outJS, outWasm string, wasm bool) VerifyResult {
	// 9) differential：逐字节比对所选执行路的 stdout。
	if ast != iri || ast != outGo || ast != outJS {
		return res.fail("differential", fmt.Sprintf("不一致\n解释器: %q\nIR 解释器: %q\n→Go: %q\n→JS: %q",
			ast, iri, outGo, outJS))
	}

	if wasm && outWasm != ast {
		return res.fail("differential", fmt.Sprintf("Wasm 不一致: %q，期望 %q", outWasm, ast))
	}

	res.ok("differential", fmt.Sprintf("%d 字节一致", len(ast)))
	res.StdoutBytes = len(ast)
	res.ExitCode = 0

	res.Success = true

	return res
}
