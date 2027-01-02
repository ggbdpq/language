// Darwin arm64，无分支整数输出子集。只识别自举核心发射的完整指令行。
// 非空初始化、未知指令、寄存器或超出容量一律退回 LLVM。
#include <mach-o/loader.h>
#include <mach-o/nlist.h>
#include <mach-o/reloc.h>
#include <mach-o/arm64/reloc.h>
#include <stdint.h>
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

enum { LIMIT = 4096 };
static uint32_t code[5 * LIMIT + 8];
static struct relocation_info refs[LIMIT];
static uint64_t regs[LIMIT];
static unsigned used, count, next = 1;

static int operand(const char *s, uint64_t *value) {
    int reg = !strncmp(s, "%r", 2);
    if (reg) s += 2;
    char *end;
    errno = 0;
    long long v = strtoll(s, &end, 10);
    if (errno || end == s || *end || (reg && (v <= 0 || v >= next))) return 0;
    *value = reg ? regs[v] : (uint64_t)v;
    return 1;
}

static int instruction(const char *line) {
    char a[32], b[32], op[24];
    uint64_t x, y;
    unsigned idx;
    int end = 0;
    if (sscanf(line, "%%r%u = %23s i64 %31[^,], %31s%n", &idx, op, a, b, &end) == 4) {
        if (line[end] || idx != next || next >= LIMIT || !operand(a,&x) || !operand(b,&y)) return 0;
        if (!strcmp(op,"add")) x += y;
        else if (!strcmp(op,"sub")) x -= y;
        else if (!strcmp(op,"mul")) x *= y;
        else if (!strcmp(op,"and")) x &= y;
        else if (!strcmp(op,"or")) x |= y;
        else if (!strcmp(op,"xor")) x ^= y;
        else return 0;
        regs[next++] = x;
        return 1;
    }
    if (sscanf(line,"call void @%23[^(](i64 %31[^)])%n",op,a,&end) != 2 ||
        !end || line[end] || count == LIMIT || !operand(a,&x)) return 0;
    int symbol = !strcmp(op,"rt_char") ? 2 : !strcmp(op,"rt_print_int") ? 3 : 0;
    if (!symbol) return 0;
    // MOVZ/MOVK 构造 x0；BL 使用外部符号重定位。
    for (unsigned i = 0; i < 4; ++i)
        code[used++] = (i ? 0xf2800000u : 0xd2800000u) | (i << 21) | ((x >> (16*i) & 65535) << 5);
    refs[count++] = (struct relocation_info){(int)(used*4),symbol,1,2,1,ARM64_RELOC_BRANCH26};
    code[used++] = 0x94000000;
    return 1;
}

static int object(void) {
    static const char names[] = "\0_lg_main\0_rt_init\0_rt_char\0_rt_print_int";
    struct nlist_64 syms[] = {
        {{1},N_SECT|N_EXT,1,0,0}, {{10},N_SECT|N_EXT,1,0,4*(used-1)},
        {{19},N_UNDF|N_EXT,0,0,0}, {{28},N_UNDF|N_EXT,0,0,0}
    };
    struct {
        struct mach_header_64 h;
        struct segment_command_64 seg;
        struct section_64 text;
        struct build_version_command build;
        struct symtab_command sym;
        struct dysymtab_command dysym;
    } header = {0};
    uint32_t size = used*4, reloc = (sizeof header + size + 7) & ~7u;
    uint32_t offset = reloc + count*sizeof refs[0];
    header.h = (struct mach_header_64){MH_MAGIC_64,CPU_TYPE_ARM64,CPU_SUBTYPE_ARM64_ALL,MH_OBJECT,
        4,sizeof header - sizeof header.h,MH_SUBSECTIONS_VIA_SYMBOLS,0};
    header.seg = (struct segment_command_64){LC_SEGMENT_64,sizeof header.seg+sizeof header.text,
        "",0,size,sizeof header,size,7,7,1,0};
    header.text = (struct section_64){"__text","__TEXT",0,size,sizeof header,2,reloc,count,
        S_REGULAR|S_ATTR_PURE_INSTRUCTIONS|S_ATTR_SOME_INSTRUCTIONS,0,0,0};
    header.build = (struct build_version_command){LC_BUILD_VERSION,sizeof header.build,PLATFORM_MACOS,11<<16,0,0};
    header.sym = (struct symtab_command){LC_SYMTAB,sizeof header.sym,offset,4,offset+sizeof syms,sizeof names};
    header.dysym = (struct dysymtab_command){.cmd=LC_DYSYMTAB,.cmdsize=sizeof header.dysym,
        .iextdefsym=0,.nextdefsym=2,.iundefsym=2,.nundefsym=2};
    fwrite(&header,sizeof header,1,stdout);
    fwrite(code,1,reloc-sizeof header,stdout);
    while (count) fwrite(&refs[--count],sizeof refs[0],1,stdout);
    fwrite(syms,sizeof syms,1,stdout);
    fwrite(names,sizeof names,1,stdout);
    return fflush(stdout) || ferror(stdout);
}

int main(void) {
    char *line = NULL;
    size_t cap = 0;
    int init = 0, mainfn = 0;
    // 保存帧指针和链接寄存器，调用后还原。
    code[used++] = 0xa9bf7bfd;
    code[used++] = 0x910003fd;
    while (getline(&line,&cap,stdin) >= 0) {
        line[strcspn(line,"\n")] = 0;
        if (!strcmp(line,"define void @rt_init() {")) {
            if (getline(&line,&cap,stdin)<0 || strcmp(line,"ret void\n")) return 2;
            init = 1;
        } else if (!strcmp(line,"define i64 @lg_main() {")) mainfn = 1;
        else if (mainfn) {
            if (!strcmp(line,"%mark = call i64 @rt_mark()") || !strcmp(line,"call void @rt_drop(i64 %mark)")) continue;
            if (!strcmp(line,"ret i64 0")) {
                if (!init || getline(&line,&cap,stdin)<0 || strcmp(line,"}\n")) return 2;
                code[used++] = 0xd2800000;
                code[used++] = 0xa8c17bfd;
                code[used++] = 0xd65f03c0;
                code[used++] = 0xd65f03c0; // rt_init
                free(line);
                return object();
            }
            if (!instruction(line)) return 2;
        }
    }
    return 2;
}
