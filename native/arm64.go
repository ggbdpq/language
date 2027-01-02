// 自举核心规范化 IR 的独立 Darwin ARM64 后端。只接受已识别的指令，
// 不调用汇编器或 ld。运行时使用自举阶段产出的本机目标文件。
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/binary"
	"fmt"
	"lang-go/armfront"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func require(ok bool, message string) {
	if !ok {
		fmt.Fprintln(os.Stderr, "arm64:", message)
		os.Exit(1)
	}
}
func check(err error) {
	if err != nil {
		require(false, err.Error())
	}
}

var le = binary.LittleEndian

const page = 16384
const base = 1 << 32

func align(n, a int) int { return (n + a - 1) & -a }

type image struct {
	buf     []byte
	labels  map[string]int
	refs    map[int]string
	slots   map[string]int
	fn      string
	frame   int
	globals []string
	library string
	boxed   bool
	last    string
}

func (m *image) emit(w uint32) { m.buf = le.AppendUint32(m.buf, w) }
func (m *image) label(name string) {
	_, exists := m.labels[name]
	require(!exists, "duplicate label "+name)
	m.labels[name] = len(m.buf)
}
func (m *image) branch(op uint32, name string) {
	m.refs[len(m.buf)] = name
	m.emit(op)
}
func (m *image) slot(name string) uint32 {
	v, ok := m.slots[name]
	if !ok {
		require(strings.HasPrefix(name, "%") && len(m.slots) < 4096, "invalid or excessive frame slots")
		v = len(m.slots)
		m.slots[name] = v
	}
	return uint32(v) << 10
}
func (m *image) store(name string, r uint32) {
	if strings.HasPrefix(name, "_g") {
		m.branch(0x10000009, name)
		m.emit(0xf9000120 | r)
		m.last = ""
		return
	}
	m.emit(0xf90003e0 | m.slot(name) | r)
	m.last = ""
	if r == 0 {
		m.last = name
	}
}
func (m *image) load(s string, r uint32) {
	// x0 保留上一条指令的结果，仅在同一基本块内复用。
	last := m.last
	if r == 0 {
		m.last = ""
	}
	if strings.HasPrefix(s, "_s") {
		m.branch(0x10000000|r, s)
		return
	}
	if strings.HasPrefix(s, "_g") {
		m.branch(0x10000009, s)
		m.emit(0xf9400120 | r)
		return
	}
	if strings.HasPrefix(s, "%") {
		if s == last && r == 0 {
			return
		}
		_, ok := m.slots[s]
		require(ok, "unknown register "+s)
		m.emit(0xf94003e0 | m.slot(s) | r)
		return
	}
	v, e := strconv.ParseInt(s, 10, 64)
	check(e)
	m.emit(0xd2800000 | uint32(uint16(v))<<5 | r)
	for i := 1; i < 4; i++ {
		u := uint32(uint16(v >> (16 * i)))
		if u != 0 {
			m.emit(0xf2800000 | uint32(i)<<21 | u<<5 | r)
		}
	}
}

var arithmetic = map[string]uint32{
	"add": 0x8b010000, "sub": 0xcb010000, "mul": 0x9b017c00,
	"and": 0x8a010000, "or": 0xaa010000, "xor": 0xca010000,
	"shl": 0x9ac12000, "ashr": 0x9ac12800, "sdiv": 0x9ac10c00,
}
var predicates = map[string]uint32{"eq": 0, "ne": 1, "slt": 11, "sgt": 12, "sle": 13, "sge": 10}
var split = strings.NewReplacer(",", " ", "(", " ", ")", " ", "@", "_")

// 每个 SSA 值有自己的帧槽。参数使用 x0..x7；宽除法的两个操作数
// 均来自 i64 符号扩展，SDIV 的溢出行为等于宽除法后截断。
func (m *image) instruction(line string) {
	t := strings.Fields(split.Replace(address.ReplaceAllString(line, "$1")))
	if strings.HasSuffix(line, ":") {
		m.last = ""
		m.label(m.fn + "%" + strings.TrimSuffix(line, ":"))
		return
	}
	dst := ""
	if len(t) > 2 && t[1] == "=" {
		dst = t[0]
		t = t[2:]
	}
	require(len(t) > 0, line)
	switch t[0] {
	case "alloca":
		m.slot(dst)
		return
	case "store":
		require(len(t) == 5, line)
		m.load(t[2], 0)
		m.store(t[4], 0)
		return
	case "load":
		require(len(t) == 4, line)
		m.load(t[3], 0)
	case "icmp":
		require(len(t) == 5, line)
		cond, ok := predicates[t[1]]
		require(ok, line)
		m.load(t[3], 0)
		m.load(t[4], 1)
		m.emit(0xeb01001f)
		m.emit(0x9a9f07e0 | ((cond ^ 1) << 12))
	case "zext", "sext", "trunc":
		require(len(t) == 5, line)
		m.load(t[2], 0)
	case "br":
		if len(t) == 3 {
			m.branch(0x14000000, m.fn+t[2])
			return
		}
		require(len(t) == 7, line)
		m.load(t[2], 0)
		m.emit(0xb4000040)
		m.branch(0x14000000, m.fn+t[4])
		m.branch(0x14000000, m.fn+t[6])
		return
	case "call":
		require(len(t) >= 3 && len(t)%2 == 1 && len(t) <= 19, line)
		require(strings.HasPrefix(t[2], "_lg_") || strings.HasPrefix(t[2], "_rt_") || strings.HasPrefix(t[2], "_array_"), line)
		for i := 3; i < len(t); i += 2 {
			require(t[i] == "i64", line)
			m.load(t[i+1], uint32((i-3)/2))
		}
		m.last = ""
		m.branch(0x94000000, t[2])
		if dst == "" {
			return
		}
	case "ret":
		if len(t) == 3 {
			m.load(t[2], 0)
		} else {
			require(line == "ret void", line)
		}
		m.emit(0x910003bf)
		m.emit(0xa8c17bfd)
		m.emit(0xd65f03c0)
		return
	default:
		require(len(t) == 4, line)
		op, ok := arithmetic[t[0]]
		require(ok || t[0] == "srem", line)
		m.load(t[2], 0)
		m.load(t[3], 1)
		if t[0] == "srem" {
			m.emit(0x9ac10c02)
			m.emit(0x9b018040)
		} else {
			m.emit(op)
		}
	}
	m.store(dst, 0)
}

var address = regexp.MustCompile(`ptrtoint \(ptr (@s[0-9]+) to i64\)`)
var literal = regexp.MustCompile(`^@(s[0-9]+) = private constant \[([0-9]+) x i8\] c"(.*)"$`)
var escapeByte = regexp.MustCompile(`\\[0-9A-Fa-f]{2}`)

func (m *image) compile(ir []byte) {
	s := bufio.NewScanner(bytes.NewReader(ir))
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if m.fn == "" {
			if parts := literal.FindStringSubmatch(line); parts != nil {
				raw := escapeByte.ReplaceAllStringFunc(parts[3], func(s string) string {
					v, e := strconv.ParseUint(s[1:], 16, 8)
					check(e)
					return string([]byte{byte(v)})
				})
				require(strconv.Itoa(len(raw)) == parts[2] && strings.HasSuffix(raw, "\x00"), "invalid constant")
				m.label("_" + parts[1])
				m.buf = append(m.buf, raw...)
				for len(m.buf)%4 != 0 {
					m.buf = append(m.buf, 0)
				}
				continue
			}
			if strings.HasPrefix(line, "@g") && strings.HasSuffix(line, " = internal global i64 0") {
				m.globals = append(m.globals, "_"+strings.Fields(line)[0][1:])
				continue
			}
			m.last = ""
			if !strings.HasPrefix(line, "define i64 @lg_") && line != "define void @rt_init() {" {
				continue
			}
			t := strings.Fields(split.Replace(line))
			require(len(t) >= 4 && len(t) <= 20 && len(t)%2 == 0, line)
			m.fn = t[2]
			m.label(m.fn)
			m.slots = map[string]int{}
			m.emit(0xa9bf7bfd)
			m.emit(0x910003fd)
			m.frame = len(m.buf)
			m.emit(0)
			m.emit(0)
			for i := 3; i < len(t)-1; i += 2 {
				require(t[i] == "i64", line)
				m.store(t[i+1], uint32((i-3)/2))
			}
		} else if line == "}" {
			// LDR/STR 的 12 位偏移以 8 字节为单位；SUB 的立即数则按页和字节拆开。
			size := uint32(align(len(m.slots)*8, 16))
			le.PutUint32(m.buf[m.frame:], 0xd14003ff|(size>>12)<<10)
			le.PutUint32(m.buf[m.frame+4:], 0xd10003ff|(size&4095)<<10)
			m.fn = ""
		} else {
			m.instruction(line)
		}
	}
	check(s.Err())
	require(m.fn == "" && m.labels["_lg_main"] != 0 && m.labels["_rt_init"] != 0, "incomplete module")
}

// 本机 runtime.o 只需要分支、页地址和 GOT 重定位；对其他类型拒绝链接。
func (m *image) link(f *macho.File) {
	require(f.Cpu == macho.CpuArm64 && f.Type == macho.TypeObj && f.Symtab != nil, "invalid runtime")
	pos := map[string]int{}
	for _, sec := range f.Sections {
		if sec.Seg != "__TEXT" {
			continue
		}
		pos[sec.Name] = align(len(m.buf), 1<<sec.Align)
		m.buf = append(m.buf, make([]byte, pos[sec.Name]-len(m.buf))...)
		data, e := sec.Data()
		check(e)
		m.buf = append(m.buf, data...)
	}
	m.buf = append(m.buf, make([]byte, align(len(m.buf), 8)-len(m.buf))...)
	var imports []string
	for _, s := range f.Symtab.Syms {
		if s.Sect == 0 && m.labels[s.Name] == 0 {
			imports = append(imports, s.Name)
		}
	}
	seen := map[string]bool{}
	for _, v := range m.refs {
		if strings.HasPrefix(v, "_lg_v_") && m.labels[v] == 0 && !seen[v] {
			imports = append(imports, v)
			seen[v] = true
			m.boxed = true
		}
	}
	sort.Strings(imports)
	data := align(len(m.buf)+8*len(imports), page)
	require(data < 1<<20, "text too large")
	got := map[string]int{}
	for i, name := range imports {
		got[name] = data + 8*i
		m.label(name)
		m.emit(0x58000010 | uint32((got[name]-len(m.buf))/4)<<5)
		m.emit(0xd61f0200)
	}
	for i, name := range m.globals {
		m.labels[name] = data + 8*(len(imports)+i)
	}
	pos["__bss"] = data + align(8*(len(imports)+len(m.globals)), 16)
	for _, s := range f.Symtab.Syms {
		if s.Sect == 0 {
			continue
		}
		sec := f.Sections[s.Sect-1]
		if p, ok := pos[sec.Name]; ok {
			m.labels[s.Name] = p + int(s.Value-sec.Addr)
		}
	}
	for off, name := range m.refs {
		target, ok := m.labels[name]
		require(ok, "unresolved "+name)
		if op := le.Uint32(m.buf[off:]); op&0x9f000000 == 0x10000000 {
			delta := target - off
			require(delta >= -(1<<20) && delta < 1<<20, "address out of range")
			le.PutUint32(m.buf[off:], op|(uint32(delta)&3)<<29|(uint32(delta>>2)&0x7ffff)<<5)
			continue
		}
		le.PutUint32(m.buf[off:], le.Uint32(m.buf[off:])|uint32((target-off)/4)&0x3ffffff)
	}
	text := f.Section("__text")
	require(text != nil && m.labels["_main"] != 0, "missing runtime text")
	add := 0
	for _, r := range text.Relocs {
		if r.Type == 10 {
			add = int(int32(r.Value<<8) >> 8)
			continue
		}
		require(r.Extern && r.Len == 2 && int(r.Value) < len(f.Symtab.Syms), "invalid relocation")
		off := pos["__text"] + int(r.Addr)
		name := f.Symtab.Syms[r.Value].Name
		v, ok := m.labels[name]
		require(ok, "missing "+name)
		if r.Type == 5 || r.Type == 6 {
			v, ok = got[name]
			require(ok, "invalid GOT")
		}
		v += add
		add = 0
		w := le.Uint32(m.buf[off:])
		switch r.Type {
		case 2:
			w = w&0xfc000000 | uint32((v-off)/4)&0x3ffffff
		case 3, 5:
			delta := uint32((v >> 12) - (off >> 12))
			w = w&0x9f00001f | (delta&3)<<29 | ((delta>>2)&0x7ffff)<<5
		case 4, 6:
			shift := uint32(0)
			if w&0x3b000000 == 0x39000000 {
				shift = w >> 30
			}
			require(v&((1<<shift)-1) == 0, "unaligned offset")
			w = w&0xffc003ff | uint32((v&4095)>>shift)<<10
		default:
			require(false, fmt.Sprint("unsupported relocation ", r.Type))
		}
		le.PutUint32(m.buf[off:], w)
	}
	require(f.Section("__bss") != nil && pos["__bss"]+int(f.Section("__bss").Size) <= data+page, "runtime data overflow")
	m.header(data, imports)
}

func (m *image) header(data int, imports []string) {
	// __PAGEZERO、__TEXT、__DATA、__LINKEDIT。GOT 由 dyld 在启动时绑定。
	link := data + page
	binds := []byte{0x11, 0x51, 0x72, 0}
	for _, name := range imports {
		ordinal := byte(0x11)
		if strings.HasPrefix(name, "_lg_v_") {
			ordinal = 0x12
		}
		binds = append(binds, ordinal, 0x40)
		binds = append(binds, name...)
		binds = append(binds, 0, 0x90)
	}
	binds = append(binds, 0)
	for len(binds)%8 != 0 {
		binds = append(binds, 0)
	}
	m.buf = append(m.buf, make([]byte, link-len(m.buf))...)
	m.buf = append(m.buf, binds...)
	str := len(m.buf)
	m.buf = append(m.buf, make([]byte, 8)...)
	h := make([]byte, 32)
	n := 0
	cmd := func(kind, size int) []byte {
		start := len(h)
		h = append(h, make([]byte, size)...)
		n++
		le.PutUint32(h[start:], uint32(kind))
		le.PutUint32(h[start+4:], uint32(size))
		return h[start:]
	}
	segment := func(name string, addr, sz, off, fs, prot int) {
		size := 72
		if name == "__TEXT" {
			size += 80
		}
		c := cmd(0x19, size)
		copy(c[8:], name)
		for i, v := range []int{addr, sz, off, fs} {
			le.PutUint64(c[24+8*i:], uint64(v))
		}
		le.PutUint32(c[56:], uint32(prot))
		le.PutUint32(c[60:], uint32(prot))
		if name == "__TEXT" {
			le.PutUint32(c[64:], 1)
			s := c[72:]
			copy(s, "__text")
			copy(s[16:], name)
			le.PutUint64(s[32:], base+4096)
			le.PutUint64(s[40:], uint64(data-4096))
			le.PutUint32(s[48:], 4096)
			le.PutUint32(s[52:], 2)
			le.PutUint32(s[64:], 0x80000400)
		}
	}
	segment("__PAGEZERO", 0, base, 0, 0, 0)
	segment("__TEXT", base, data, 0, data, 5)
	segment("__DATA", base+data, page, data, page, 3)
	// LC_CODE_SIGNATURE 及段长度必须在计算第一页摘要之前定稿。
	codeEnd := align(len(m.buf), 16)
	m.buf = append(m.buf, make([]byte, codeEnd-len(m.buf))...)
	sig := signatureHeader(codeEnd, data)
	linkSize := codeEnd + len(sig) - link
	segment("__LINKEDIT", base+link, align(linkSize, page), link, linkSize, 1)
	dy := cmd(0x80000022, 48)
	le.PutUint32(dy[16:], uint32(link))
	le.PutUint32(dy[20:], uint32(len(binds)))
	sym := cmd(2, 24)
	le.PutUint32(sym[8:], uint32(str))
	le.PutUint32(sym[16:], uint32(str))
	le.PutUint32(sym[20:], 8)
	cmd(0xb, 80)
	loader := cmd(0xe, 32)
	le.PutUint32(loader[8:], 12)
	copy(loader[12:], "/usr/lib/dyld")
	lib := cmd(0xc, 56)
	le.PutUint32(lib[8:], 24)
	copy(lib[24:], "/usr/lib/libSystem.B.dylib")
	if m.boxed {
		lib := cmd(0xc, align(25+len(m.library), 8))
		le.PutUint32(lib[8:], 24)
		copy(lib[24:], m.library)
	}
	ver := cmd(0x32, 24)
	le.PutUint32(ver[8:], 1)
	le.PutUint32(ver[12:], 11<<16)
	le.PutUint32(ver[16:], 11<<16)
	signature := cmd(0x1d, 16)
	le.PutUint32(signature[8:], uint32(codeEnd))
	le.PutUint32(signature[12:], uint32(len(sig)))
	entry := cmd(0x80000028, 24)
	le.PutUint64(entry[8:], uint64(m.labels["_main"]))
	for i, v := range []int{0xfeedfacf, 0x100000c, 0, 2, n, len(h) - 32, 0x200085, 0} {
		le.PutUint32(h[4*i:], uint32(v))
	}
	require(len(h) < 4096, "header overflow")
	copy(m.buf, h)
	hashes := sig[hashStart:]
	for off := 0; off < codeEnd; off += signPage {
		digest := sha256.Sum256(m.buf[off:min(off+signPage, codeEnd)])
		copy(hashes, digest[:])
		hashes = hashes[sha256.Size:]
	}
	m.buf = append(m.buf, sig...)
}

// 仅为本链接器新生成的主程序写入 Mach-O ad hoc CodeDirectory。
// 签名页为 4 KiB，与 ARM64 段对齐不同；SuperBlob 和目录字段均为大端。
const (
	signPage         = 4096
	signerID         = "lang.native\x00"
	directoryOffset  = 20
	identifierOffset = 88
	hashStart        = directoryOffset + identifierOffset + len(signerID)
)

func signatureHeader(codeEnd, textSize int) []byte {
	pages := (codeEnd + signPage - 1) / signPage
	blob := make([]byte, hashStart+pages*sha256.Size)
	be := binary.BigEndian
	// 单个主 CodeDirectory，版本 0x20400，ad hoc | linker-signed。
	for i, v := range []int{0xfade0cc0, len(blob), 1, 0, directoryOffset,
		0xfade0c02, len(blob) - directoryOffset, 0x20400, 0x20002,
		hashStart - directoryOffset, identifierOffset, 0, pages, codeEnd} {
		be.PutUint32(blob[i*4:], uint32(v))
	}
	dir := blob[directoryOffset:]
	dir[36], dir[37], dir[39] = sha256.Size, 2, 12
	be.PutUint64(dir[72:], uint64(textSize))
	be.PutUint64(dir[80:], 1)
	copy(dir[identifierOffset:], signerID)
	return blob
}

// 固定安装目录与入口；禁止从程序目录选工具或替换运行时对象。
func frontend(dir string) []byte {
	home := filepath.Dir(filepath.Dir(dir))
	hash := sha256.New()
	for _, name := range []string{"compiler.lang-go", "runtime.c", "lower.py", "typed.py", "values.cpp", "direct.c", "arm64.go", "../impls/go/armfront/lower.go", "driver.mjs"} {
		data, err := os.ReadFile(filepath.Join(home, name))
		check(err)
		hash.Write(data)
	}
	stamp, err := os.ReadFile(filepath.Join(dir, "stamp"))
	check(err)
	require(string(stamp) == fmt.Sprintf("%x", hash.Sum(nil)), "bootstrap required")
	src := sources()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	run := func(input []byte, args ...string) ([]byte, string, error) {
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "compiler"), args...)
		cmd.Stdin = bytes.NewReader(input)
		var diagnostic bytes.Buffer
		cmd.Stderr = &diagnostic
		ir, e := cmd.Output()
		return ir, diagnostic.String(), e
	}
	ir, text, e := run(src)
	if e != nil && (!strings.HasPrefix(text, "native line ") || strings.Contains(text, "unproved:") || strings.Contains(text, "effect not allowed:")) {
		fmt.Fprint(os.Stderr, text)
		check(e)
	}
	if os.Getenv("LANG_GO_ARM64_STRICT") != "1" {
		if e != nil || bytes.Contains(ir, []byte(" = private constant ")) || bytes.Contains(ir, []byte(" = internal global ")) {
			return nil
		}
		return ir
	}
	// 契约由当前宿主的自举核心完成证明。普通语法也必须先过统一的语义检查。
	if bytes.Contains(ir, []byte("; contract-range ")) {
		return ir
	}
	check(os.Unsetenv("LANG_GO_NATIVE_HOME"))
	lower, err := armfront.Analyze()
	if err != nil {
		if text != "" {
			fmt.Fprint(os.Stderr, text)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if e == nil {
		return ir
	}
	ir, text, e = run(lower(), "--lowered")
	if e != nil {
		fmt.Fprint(os.Stderr, text)
		check(e)
	}
	return ir
}

// 按依赖顺序拼接证明输入；对目录和文件分别去重，拒绝链接及循环。
func sources() []byte {
	imports := regexp.MustCompile(`(?m)^[ \t]*import[ \t]+"\./([\w/-]+)"[ \t]*\r?$`)
	state := map[string]int{}
	var src bytes.Buffer
	var visit func(string)
	visit = func(path string) {
		require(state[path] != 1, "contract import cycle: "+path)
		if state[path] == 2 {
			return
		}
		state[path] = 1
		info, err := os.Lstat(path)
		check(err)
		if info.IsDir() {
			files, err := os.ReadDir(path)
			check(err)
			for _, file := range files {
				n := file.Name()
				if strings.HasSuffix(n, ".lang-go") && !strings.HasSuffix(n, "_test.lang-go") {
					visit(filepath.Join(path, n))
				}
			}
		} else {
			require(info.Mode().IsRegular(), "expected regular source file")
			data, err := os.ReadFile(path)
			check(err)
			require(bytes.IndexByte(data, 0) < 0, "NUL in source")
			for _, loc := range imports.FindAllSubmatchIndex(data, -1) {
				target := filepath.Dir(path)
				for _, part := range strings.Split(string(data[loc[2]:loc[3]]), "/") {
					require(part != "", "empty import component")
					target = filepath.Join(target, part)
					info, e := os.Lstat(target)
					require(os.IsNotExist(e) || e == nil && info.Mode()&os.ModeSymlink == 0, "contract import symlink")
				}
				if info, e := os.Lstat(target); e != nil || !info.IsDir() {
					target += ".lang-go"
				}
				visit(target)
				for i := loc[0]; i < loc[1]; i++ {
					data[i] = ' '
				}
			}
			src.Write(data)
			src.WriteByte('\n')
		}
		state[path] = 2
	}
	visit(".")
	return src.Bytes()
}
func publish(data []byte) error {
	if err := os.MkdirAll("out", 0750); err != nil {
		return err
	}
	info, err := os.Lstat("out")
	if err != nil || !info.IsDir() {
		return fmt.Errorf("expected output directory")
	}
	tmp, err := os.MkdirTemp("out", ".arm64-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dst := filepath.Join(tmp, "main")
	if err := os.WriteFile(dst, data, 0755); err != nil {
		return err
	}
	return os.Rename(dst, "out/main")
}

func main() {
	defer func() {
		if e := recover(); e != nil {
			require(false, fmt.Sprint(e))
		}
	}()
	require(len(os.Args) == 1, "unexpected arguments")
	exe, err := os.Executable()
	check(err)
	dir := filepath.Dir(exe)
	m := image{buf: make([]byte, 4096), labels: map[string]int{}, refs: map[int]string{}}
	ir := frontend(dir)
	if ir == nil {
		// 仅前端子集不支持时走现有后端，证明失败或链接失败不能回退。
		driver := filepath.Join(filepath.Dir(filepath.Dir(dir)), "driver.mjs")
		cmd := exec.Command("node", driver, filepath.Base(dir), "native")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			if cmd.ProcessState != nil {
				os.Exit(1)
			}
			check(err)
		}
		return
	}
	stamp, e := os.ReadFile(filepath.Join(dir, "stamp"))
	check(e)
	m.library = filepath.Join(filepath.Dir(dir), "values-"+string(stamp)+".dylib")
	m.compile(ir)
	r, err := macho.Open(filepath.Join(dir, "arm-runtime.o"))
	check(err)
	defer r.Close()
	m.link(r)
	check(publish(m.buf))
	fmt.Println("out/main")
}
