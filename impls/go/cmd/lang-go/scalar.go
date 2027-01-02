package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const scalarNative = "native"

// 单文件核心直接使用自举编译器。仅语言子集不匹配时回到完整前端。
func scalarBuild(home, mode string) (bool, error) {
	if runtime.GOOS == "windows" {
		return false, nil
	}

	if mode == bootstrap {
		return false, nil
	}

	if mode == scalarNative && os.Getenv("LANG_GO_NO_CACHE") != "1" {
		if _, err := exec.LookPath("node"); err == nil {
			return false, nil
		}
	}

	input, err := scalarInput()
	if err != nil || input == nil {
		return err != nil, err
	}

	tool, err := scalarCompiler(home)
	if err != nil {
		return true, err
	}

	return emitScalar(tool, mode, input)
}

func scalarCompiler(home string) (string, error) {
	install := filepath.Join(home, "out", "go")
	hash := sha256.New()

	for _, part := range []string{"compiler.lang-go", "runtime.c", "lower.py", "typed.py", "values.cpp", "direct.c", "arm64.go", "../impls/go/armfront/lower.go", "driver.mjs"} {
		data, readErr := os.ReadFile(filepath.Join(home, part)) // #nosec G304 G703 -- fixed manifest inside validated home
		if readErr != nil {
			return "", readErr
		}

		hash.Write(data)
	}

	stamp, err := os.ReadFile(filepath.Join(install, "stamp")) // #nosec G304 G703 -- fixed stamp inside validated home
	if err != nil || string(stamp) != hex.EncodeToString(hash.Sum(nil)) {
		return "", fmt.Errorf("请先使用本套 CLI 执行 %s", bootstrap)
	}

	tool, err := filepath.EvalSymlinks(filepath.Join(install, "compiler"))
	if err != nil || filepath.Dir(tool) != install {
		return "", fmt.Errorf("无效的编译器目录 %s", install)
	}

	return tool, nil
}

func emitScalar(tool, mode string, input []byte) (bool, error) {
	install := filepath.Dir(tool)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, tool) // #nosec G204 G702 -- validated tool inside configured installation
	cmd.Stdin = bytes.NewReader(input)

	var reason bytes.Buffer

	cmd.Stderr = &reason

	ir, err := cmd.Output()
	if err != nil {
		if strings.HasPrefix(reason.String(), "native line ") && !strings.Contains(reason.String(), "unproved:") && !strings.Contains(reason.String(), "effect not allowed:") {
			return false, nil
		}

		return true, fmt.Errorf("%w: %s", err, reason.String())
	}

	if mode == "contracts" {
		fmt.Println("contracts: ok")
		return true, nil
	}

	return true, publishScalar(ctx, install, mode, ir)
}

func publishScalar(ctx context.Context, install, mode string, ir []byte) error {
	if err := os.MkdirAll("out", 0o750); err != nil {
		return err
	}

	info, err := os.Lstat("out")
	if err != nil || !info.IsDir() {
		return fmt.Errorf("expected output directory: %s", "out")
	}

	tmp, err := os.MkdirTemp("out", ".native-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	file := filepath.Join(tmp, "main.ll")
	if err := os.WriteFile(file, ir, 0o600); err != nil { // #nosec G703 -- fixed filename inside private temporary directory
		return err
	}

	dest := "out/main.ll"

	if mode == scalarNative {
		if !bytes.Contains(ir, []byte("define i64 @lg_main()")) {
			return fmt.Errorf("%s 需要 fn main()", mode)
		}

		binary := filepath.Join(tmp, "main")
		cmd := exec.CommandContext(ctx, "clang", "-O3", "-Wno-override-module", file, filepath.Join(install, "runtime.o"), "-o", binary) // #nosec G204 G702 -- fixed tool and private output

		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}

		file = binary
		dest = "out/main"
	}

	if err := os.Rename(file, dest); err != nil {
		return err
	}

	fmt.Println(dest)

	return nil
}

func scalarInput() ([]byte, error) {
	files, err := os.ReadDir(".")
	if err != nil {
		return nil, err
	}

	for _, file := range files {
		n := file.Name()
		if strings.HasSuffix(n, ".lang-go") && n != "main.lang-go" && !strings.HasSuffix(n, "_test.lang-go") {
			return nil, nil
		}
	}

	input, err := os.ReadFile("main.lang-go")
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}

		return nil, err
	}

	return input, nil
}

func runArm(home string) int {
	tool := filepath.Join(home, "out", "go", "arm64")

	resolved, err := filepath.EvalSymlinks(tool)
	if err != nil || resolved != tool {
		fmt.Fprintln(os.Stderr, "arm64: bootstrap required")
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, tool) // #nosec G204 G702 -- fixed executable in validated native installation
	cmd.Stdout = os.Stdout

	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState == nil {
			fmt.Fprintln(os.Stderr, err)
		}

		return 1
	}

	return 0
}
