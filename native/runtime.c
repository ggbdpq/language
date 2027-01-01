// 64 位宿主上的最小运行时。编译器和用户程序共享相同的标量、字符串与数组 ABI。
// 一次编译/执行一个 arena；不把 C 端地址暴露成源语言整数。
#include <errno.h>
#include <inttypes.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif

typedef int64_t Word;
_Static_assert(sizeof(void *) == sizeof(Word), "native requires a 64-bit host");
typedef struct Array { Word count, capacity, *data; struct Array *prev; } Array;
static Array *arrays;
typedef struct Block { struct Block *prev; size_t used, size; Word data[]; } Block;
static Block *heap;

static _Noreturn void fail(const char *message) {
    fprintf(stderr, "%s\n", message);
    exit(1);
}

static void *alloc_bytes(size_t n) {
    if (n > SIZE_MAX - sizeof(Block) - 8) fail("allocation overflow");
    n = (n + 7) & ~(size_t)7;
    if (!heap || n > heap->size - heap->used) {
        size_t size = n > 65536 ? n : 65536;
        Block *b = calloc(1, sizeof(Block) + size);
        if (!b) fail("out of memory");
        b->prev = heap;
        b->size = size;
        heap = b;
    }
    void *p = (char *)heap->data + heap->used;
    heap->used += n;
    return p;
}

Word rt_mark(void) { return (Word)arrays; }
void rt_drop(Word mark) {
    while (arrays != (Array *)mark) {
        Array *a = arrays;
        arrays = a->prev;
        free(a->data);
        free(a);
    }
}

static void release(void) {
    rt_drop(0);
    while (heap) {
        Block *b = heap;
        heap = b->prev;
        free(b);
    }
}

Word rt_new(void) {
    Array *a = calloc(1, sizeof(Array));
    if (!a) fail("out of memory");
    a->prev = arrays;
    arrays = a;
    return (Word)a;
}
Word rt_size(Word a) { return ((Array *)a)->count; }
void rt_push(Word a, Word v) {
    Array *buf = (Array *)a;
    if (buf->count == buf->capacity) {
        if ((uint64_t)buf->capacity > SIZE_MAX / sizeof(Word) / 2) fail("array overflow");
        buf->capacity = buf->capacity ? buf->capacity * 2 : 8;
        Word *data = realloc(buf->data, (size_t)buf->capacity * sizeof(Word));
        if (!data) fail("out of memory");
        buf->data = data;
    }
    buf->data[buf->count++] = v;
}
static Word *item(Word a, Word index) {
    if (index < 0 || index >= rt_size(a)) fail("index out of bounds");
    return ((Array *)a)->data + index;
}
Word rt_get(Word a, Word index) { return *item(a, index); }
void rt_set(Word a, Word index, Word v) { *item(a, index) = v; }
Word rt_len(Word s) { return (Word)strlen((char *)s); }
Word rt_cmp(Word a, Word b) { return strcmp((char *)a, (char *)b); }
static char bytes[256][2];
Word rt_char_at(Word s, Word i) {
    if (i < 0 || i >= rt_len(s)) fail("string index out of bounds");
    return (Word)bytes[((unsigned char *)s)[i]];
}
Word rt_cat(Word a, Word b) {
    size_t m = strlen((char *)a), n = strlen((char *)b);
    if (m >= SIZE_MAX - n) fail("string overflow");
    char *s = alloc_bytes(m + n + 1);
    memcpy(s, (char *)a, m);
    memcpy(s + m, (char *)b, n + 1);
    return (Word)s;
}
Word rt_int(Word s) {
    char *end;
    errno = 0;
    intmax_t n = strtoimax((char *)s, &end, 10);
    if (errno || end == (char *)s || *end) fail("invalid int");
    return n;
}
Word rt_str(Word n) {
    char *s = alloc_bytes(32);
    snprintf(s, 32, "%" PRId64, n);
    return (Word)s;
}
void rt_nonzero(Word v) { if (!v) fail("division by zero"); }
void rt_assert(Word v, Word reason) { if (!v) fail((char *)reason); }
void rt_char(Word v) { putchar((int)v); }
void rt_print_string(Word s) { fputs((char *)s, stdout); }
void rt_print_int(Word n) { printf("%" PRId64, n); }
void rt_print_bool(Word v) { fputs(v ? "true" : "false", stdout); }

extern void rt_init(void);
#ifdef LANG_COMPILER
extern Word lg_translate(Word source, Word lowered);
#else
extern Word lg_main(void);
#endif

#ifdef LANG_COMPILER
int main(int argc, char **argv) {
#else
int main(void) {
#endif
#ifdef _WIN32
    // 自举 IR 和用户程序均按字节比对，不让 CRT 把 LF 转成 CRLF。
    _setmode(_fileno(stdin), _O_BINARY);
    _setmode(_fileno(stdout), _O_BINARY);
#endif
    if (atexit(release)) fail("atexit failed");
    for (int i = 1; i < 256; ++i) bytes[i][0] = (char)i;
    rt_init();
#ifdef LANG_COMPILER
    Word source = rt_new();
    int c;
    while ((c = getchar()) != EOF) {
        if (!c) fail("NUL in source");
        rt_push(source, (Word)bytes[c]);
    }
    if (ferror(stdin)) fail("reading source failed");
    lg_translate(source, argc == 2 && !strcmp(argv[1], "--lowered"));
#else
    lg_main();
#endif
    return fflush(stdout) || ferror(stdout) ? 1 : 0;
}
