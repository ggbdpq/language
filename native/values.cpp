// 扩展值 ABI：负数表示小整数，正数为进程内槽号，0 表示 unit/迭代结束。
#include <algorithm>
#include <charconv>
#include <cmath>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <deque>
#include <utility>
#include <numeric>
#include <string>
#include <vector>
#include <memory>
#include <unordered_map>
#include <variant>

using W = int64_t;
using std::string;
using std::vector;
enum Kind { Unit, Int, Real, Bool, Text, List, Map, Record, Variant, Cell, Ref,
            Closure, Range, Iter, Channel, Rows };
using Key = std::variant<W, bool, string>;
using Index = std::unordered_map<Key, size_t>;
struct Value {
    Kind kind;
    W n = 0, end = 0;
    double real = 0;
    string text;
    vector<W> keys, items;
    std::shared_ptr<Index> index;
    explicit Value(Kind k, W value = 0) : kind(k), n(value) {}
};

// 负数编码有符号 63 位立即数，超出范围的整数仍保留完整 i64。
constexpr W bias = W(1) << 62;
static std::deque<Value> heap{Value(Unit), Value(Bool), Value(Bool, 1)};

// 严格 ARM64 经 GOT 只读堆顶；仅分配和压缩会改变槽数。
extern "C" { W lg_v_heap_top = W(heap.size()); }

[[noreturn]] static void fail(const string &s) {
    std::fprintf(stderr, "%s\n", s.c_str());
    std::exit(1);
}
static W make(Kind k, W n = 0) {
    if (k == Int && n >= -bias && n < bias) return n - bias;
    if (k == Bool) return n ? 2 : 1;
    heap.emplace_back(k, n);
    lg_v_heap_top = W(heap.size());
    return lg_v_heap_top - 1;
}
static Value &raw(W id) {
    if (id <= 0 || uint64_t(id) >= heap.size()) fail("invalid value");
    return heap[size_t(id)];
}
// 紧凑数组共享一份字段键表，items 按行存放值槽。通用接口需要独立
// 记录时原地展开一次，数组编号不变，所有别名同时看到相同的记录。
static void expandRows(Value &v) {
    vector<W> records;
    records.reserve(v.n);
    for (size_t i = 0; i < v.items.size(); i += v.keys.size()) {
        W row = make(Record);
        auto &r = raw(row);
        r.text = v.text;
        r.keys = v.keys;
        r.items.assign(v.items.begin() + i, v.items.begin() + i + v.keys.size());
        records.push_back(row);
    }
    v = Value(List);
    v.items = std::move(records);
}
static Value &val(W id) {
    auto &v = raw(id);
    if (v.kind == Rows) expandRows(v);
    return v;
}
static Value &as(W id, Kind k) {
    auto &v = k == List ? val(id) : raw(id);
    if (v.kind != k) fail("unexpected value type");
    return v;
}
static W number(W id) { return id < 0 ? id + bias : as(id, Int).n; }
static Kind kind(W id) { return id < 0 ? Int : raw(id).kind; }
static W at(W id, W index) {
    auto &v = val(id);
    if (v.kind == Variant && v.end && index == 0) return v.n;
    auto &a = v.items;
    if (index < 0 || uint64_t(index) >= a.size()) fail("index out of bounds");
    return a[size_t(index)];
}
static W text(string s) {
    W v = make(Text);
    val(v).text = std::move(s);
    return v;
}
static W real(double x) {
    W v = make(Real);
    val(v).real = x;
    return v;
}
static W variant(const string &tag, vector<W> payload = {}) {
    W v = make(Variant);
    val(v).text = tag;
    val(v).items = std::move(payload);
    return v;
}
static W copyValue(W id) {
    if (id <= 0 || raw(id).kind != Record) return id;
    W out = make(Record);
    val(out) = val(id);
    for (W &item : val(out).items) item = copyValue(item);
    return out;
}
static W deref(W id) {
    return kind(id) == Ref ? as(val(id).n, Cell).n : id;
}

static int hexDigit(char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    fail("invalid hex digit");
}
static string utf8(W cp) {
    if (cp < 0 || cp > 0x10ffff || (cp >= 0xd800 && cp <= 0xdfff)) fail("invalid code point");
    string result;
    if (cp < 128) return string(1, char(cp));
    int n = cp < 0x800 ? 1 : cp < 0x10000 ? 2 : 3;
    result += char((n == 1 ? 0xc0 : n == 2 ? 0xe0 : 0xf0) | (cp >> (6 * n)));
    while (n) result += char(0x80 | ((cp >> (6 * --n)) & 63));
    return result;
}
static size_t nextByte(const string &s, size_t start) {
    size_t end = start + 1;
    while (end < s.size() && (s[end] & 0xc0) == 0x80) ++end;
    return end;
}
static size_t offset(const string &s, W n) {
    if (n < 0) fail("negative index");
    size_t i = 0;
    while (n--) {
        if (i == s.size()) fail("string index out of bounds");
        i = nextByte(s, i);
    }
    return i;
}
static double parseReal(const string &s) {
    char *end = nullptr;
    double n = std::strtod(s.c_str(), &end);
    if (s.empty() || end != s.data() + s.size() || !std::isfinite(n)) fail("invalid float");
    return n;
}
static W parseInteger(const string &s) {
    W n = 0;
    auto r = std::from_chars(s.data(), s.data() + s.size(), n);
    if (r.ec != std::errc() || r.ptr != s.data() + s.size()) fail("invalid int");
    return n;
}
static bool equal(W a, W b) {
    if (a < 0 || b < 0) return a == b;
    auto &l = val(a), &r = val(b);
    if (l.kind != r.kind) return false;
    switch (l.kind) {
    case Int: case Bool: return l.n == r.n;
    case Real: return l.real == r.real;
    case Text: return l.text == r.text;
    case Variant:
        if (l.text != r.text) return false;
        if (l.end || r.end) {
            if ((!l.end && l.items.size() != 1) || (!r.end && r.items.size() != 1)) return false;
            return equal(at(a, 0), at(b, 0));
        }
        return std::equal(l.items.begin(), l.items.end(), r.items.begin(), r.items.end(), equal);
    default: fail("not comparable");
    }
}
static bool less(W a, W b) {
    if (kind(a) == Int) return number(a) < number(b);
    auto &l = val(a), &r = as(b, l.kind);
    if (l.kind == Text) return l.text < r.text;
    if (l.kind == Real) return l.real < r.real;
    fail("invalid comparison");
}
static Key mapKey(W id) {
    switch (kind(id)) {
    case Int: return number(id);
    case Text: return val(id).text;
    case Bool: return bool(val(id).n);
    default: fail("invalid map key");
    }
}
// 小映射和结构体直接扫描。索引只记录位置，迭代顺序由 keys 决定。
static size_t lookup(Value &v, W key) {
    if (v.kind == Map && v.keys.size() >= 16) {
        if (!v.index) {
            v.index = std::make_shared<Index>();
            for (size_t i = 0; i < v.keys.size(); ++i)
                v.index->emplace(mapKey(v.keys[i]), i);
        }
        auto it = v.index->find(mapKey(key));
        return it == v.index->end() ? v.keys.size() : it->second;
    }
    for (size_t i = 0; i < v.keys.size(); ++i)
        if (equal(v.keys[i], key)) return i;
    return v.keys.size();
}

extern "C" {
// 循环头是安全点。旧槽位（包括调用者的临时值和迭代器）不移动。
// 只复制被旧对象引用的新增值。先登记新编号，避免共享引用和环被重复复制。
W lg_v_mark() { return W(heap.size()); }
static std::deque<std::pair<W,W>> tasks;
W lg_v_spawn(W fn, W args) {
    tasks.emplace_back(fn, args);
    return 0;
}
W lg_v_pending(W args) {
    return !tasks.empty() && as(at(args, 0), Channel).items.empty();
}
W lg_v_target() { return tasks.front().first; }
W lg_v_resume() {
    W args = tasks.front().second;
    tasks.pop_front();
    return args;
}

static constexpr size_t gcWindow = 512;
W lg_v_release(W base, W root) {
    static size_t next = gcWindow;
    // 内层回收不能持续推迟外层回收。
    static W lastBase = 0;
    if (heap.size() < size_t(base) + gcWindow || (heap.size() < next && base >= lastBase)) return root;
    lastBase = base;
    vector<W> forwarded(heap.size() - size_t(base));
    std::deque<Value> live;
    auto visit = [&](W &id) {
        if (id < base) return;
        auto &dst = forwarded[size_t(id - base)];
        if (!dst) {
            dst = base + W(live.size());
            live.push_back(std::move(raw(id)));
        }
        id = dst;
    };
    auto scan = [&](Value &v) {
        if (v.kind == Cell || v.kind == Ref || (v.kind == Variant && v.end)) visit(v.n);
        for (auto &k : v.keys) visit(k);
        for (auto &x : v.items) visit(x);
    };
    visit(root);
    for (auto &task : tasks) visit(task.second);
    for (W i = 0; i < base; ++i) scan(heap[size_t(i)]);
    for (size_t i = 0; i < live.size(); ++i) scan(live[i]);
    heap.erase(heap.begin() + base, heap.end());
    for (auto &v : live) heap.emplace_back(std::move(v));
    lg_v_heap_top = W(heap.size());
    next = heap.size() + std::max(gcWindow, heap.size() / 2);
    return root;
}
W lg_v_reclaim(W base) {
    if (heap.size() < size_t(base) + gcWindow) return 0;
    return lg_v_release(base, 0);
}
W lg_v_number(W id) { return number(id); }
W lg_v_integer(W n) { return make(Int, n); }
W lg_v_boolean(W n) { return make(Bool, !!n); }
W lg_v_truth(W id) { return as(id, Bool).n; }
W lg_v_real(W ptr) { return real(parseReal(reinterpret_cast<const char *>(ptr))); }
W lg_v_text(W ptr) {
    const char *s = reinterpret_cast<const char *>(ptr);
    string result;
    for (; *s; s += 2) result += char(hexDigit(s[0]) * 16 + hexDigit(s[1]));
    return text(std::move(result));
}
W lg_v_copy(W id) { return copyValue(id); }
W lg_v_cell(W value) { return make(Cell, copyValue(value)); }
W lg_v_parameter(W value) { return make(Cell, value); }
W lg_v_read(W cell) { return as(cell, Cell).n; }
W lg_v_store(W cell, W value) { as(cell, Cell).n = copyValue(value); return 0; }
W lg_v_ref(W cell) { return make(Ref, cell); }
W lg_v_closure(W code, W env, W arity) {
    W id = make(Closure, code);
    val(id).items = {env};
    val(id).end = arity;
    return id;
}
W lg_v_code(W id, W arity) {
    Value &v = as(id, Closure);
    if (v.end != arity) fail("closure arity");
    return v.n;
}
W lg_v_env(W id) { return at(id, 0); }
// 严格路径 Result 单载荷内联到 n；用 end 区分载荷为 unit 与无载荷。
W lg_v_result(W name, W payload) {
    W id = make(Variant, payload);
    val(id).text = as(name, Text).text;
    val(id).end = 1;
    return id;
}
W lg_v_variant0(W name) { return variant(as(name, Text).text); }
W lg_v_variant1(W name, W x) { return variant(as(name, Text).text, {x}); }
W lg_v_variant2(W name, W x, W y) { return variant(as(name, Text).text, {x, y}); }
W lg_v_variant(W name, W args) {
    return variant(as(name, Text).text, as(args, List).items);
}
W lg_v_tag(W v, W name) { return as(v, Variant).text == as(name, Text).text; }
W lg_v_record(W name) {
    W id = make(Record);
    val(id).text = as(name, Text).text;
    return id;
}
W lg_v_list() { return make(List); }
W lg_v_map() { return make(Map); }
W lg_v_append(W id, W value) {
    as(id, List).items.push_back(copyValue(value));
    return 0;
}
static bool packRow(W id, const Value &layout, const W *fields) {
    auto &v = raw(id);
    if (v.kind == List && v.items.empty()) {
        v.kind = Rows;
        v.text = layout.text;
        v.keys = layout.keys;
    }
    if (v.kind != Rows || v.keys != layout.keys || v.text != layout.text) return false;
    // Rows.end 非零表示曾写入非立即整数。保守保留，避免扫描时提前解箱或触发错误。
    for (size_t i = 0; i < layout.keys.size(); ++i) v.end |= fields[i] >= 0;
    v.items.insert(v.items.end(), fields, fields + layout.keys.size());
    ++v.n;
    return true;
}
W lg_v_append_row(W id, W value) {
    if (value <= 0) return lg_v_append(id, value);
    auto &r = raw(value);
    if (r.kind == Record && !r.keys.empty() &&
        std::all_of(r.items.begin(), r.items.end(), [](W x) {
            return x && (kind(x) == Int || kind(x) == Bool);
        }) && packRow(id, r, r.items.data())) return 0;
    return lg_v_append(id, value);
}
W lg_v_pack(W id, W shape, W a, W b, W c, W d, W e, W f) {
    auto &layout = as(shape, Record);
    W fields[] = {a, b, c, d, e, f};
    size_t width = layout.keys.size();
    if (!width || width > 6) fail("invalid row width");
    if (!packRow(id, layout, fields)) {
        W row = copyValue(shape);
        val(row).items.assign(fields, fields + width);
        as(id, List).items.push_back(row);
    }
    return 0;
}
W lg_v_count(W id) {
    auto &v = raw(id);
    if (v.kind == Rows) return v.n;
    return W(as(id, List).items.size());
}
W lg_v_row_index(W id, W key) {
    W i = number(key);
    if (i < 0 || i >= lg_v_count(id)) fail("index out of bounds");
    return i;
}
W lg_v_at(W id, W index) { return at(id, index); }
W lg_v_set(W obj, W key, W value) {
    auto &v = val(deref(obj));
    W item = copyValue(value);
    if (v.kind == List) {
        W i = number(key);
        if (i < 0 || uint64_t(i) >= v.items.size()) fail("index out of bounds");
        v.items[size_t(i)] = item;
    } else if (v.kind == Map || v.kind == Record) {
        auto i = lookup(v, key);
        if (i == v.keys.size()) {
            if (v.index) v.index->emplace(mapKey(key), i);
            v.keys.push_back(key);
            v.items.push_back(item);
        } else v.items[i] = item;
    } else fail("not writable");
    return 0;
}
W lg_v_get(W obj, W key) {
    W id = deref(obj);
    auto &v = val(id);
    if (v.kind == List) return at(id, number(key));
    if (v.kind == Text) {
        size_t i = offset(v.text, number(key));
        if (i == v.text.size()) fail("string index out of bounds");
        return text(v.text.substr(i, nextByte(v.text, i) - i));
    }
    if (v.kind != Map && v.kind != Record) fail("not indexable");
    auto i = lookup(v, key);
    if (i == v.keys.size()) fail("missing key");
    return v.items[i];
}
W lg_v_field(W obj, W key, W slot) {
    auto &v = val(deref(obj));
    // 静态字段按声明序排列；动态边界仍须核对实际键。
    if (v.kind == Record && uint64_t(slot) < v.keys.size() && v.keys[slot] == key)
        return v.items[slot];
    return lg_v_get(obj, key);
}
// 不跨调用保留 vector 地址。追加可迁移底层存储，回收也可改写槽号。
static W *rowSlot(W id, W index, W key, W slot) {
    auto &v = raw(id);
    if (v.kind != Rows || uint64_t(slot) >= v.keys.size() || v.keys[slot] != key) return nullptr;
    if (uint64_t(index) >= uint64_t(v.n)) fail("index out of bounds");
    return &v.items[size_t(index) * v.keys.size() + slot];
}
W lg_v_row_field(W id, W index, W key, W slot) {
    if (auto *field = rowSlot(id, index, key, slot)) return *field;
    return lg_v_field(at(id, index), key, slot);
}
// 仅复制立即数槽，不保留 vector 地址。零槽使后续读取按原求值顺序检查。
W lg_v_snapshot(W id, W index, W shape, W *out) {
    const auto &v = raw(id);
    auto width = v.keys.size();
    if (v.kind != Rows || v.end || width < 2 || width > 4 || uint64_t(index) >= uint64_t(v.n) ||
        v.keys != as(shape, Record).keys || uint64_t(index) >= v.items.size() / width) {
        std::fill_n(out, 4, 0);
    } else {
        std::copy_n(v.items.data() + size_t(index) * width, width, out);
        std::fill(out + width, out + 4, 0);
    }
    return 0;
}
W lg_v_row_int(W id, W index, W key, W slot) {
    return number(lg_v_row_field(id, index, key, slot));
}
// Darwin ARM64 的双指针返回值在 x0/x1。仅供无调用、无分配的只读扫描区间使用。
struct ScanSpan { const W *first, *limit; };
ScanSpan lg_v_scan_begin(W id, W shape, W count, W width) {
    auto &v = raw(id);
    if (v.kind != Rows || v.end || count <= 0 || count != v.n || width <= 0 ||
        uint64_t(width) != v.keys.size() || v.keys != as(shape, Record).keys ||
        v.items.size() % width || v.items.size() / width != uint64_t(count)) return {};
    return {v.items.data(), v.items.data() + v.items.size()};
}
W lg_v_accumulate(W cell, W delta) {
    auto &dst = as(cell, Cell).n;
    dst = make(Int, W(uint64_t(number(dst)) + uint64_t(delta)));
    return 0;
}
W lg_v_row_set(W id, W index, W key, W slot, W value) {
    if (auto *field = rowSlot(id, index, key, slot)) {
        if (value >= 0) raw(id).end = 1;
        *field = copyValue(value);
        return 0;
    }
    return lg_v_set(at(id, index), key, value);
}
W lg_v_slice(W obj, W lo, W hi) {
    W a = number(lo), b = number(hi);
    if (a < 0 || a > b) fail("invalid slice");
    auto &v = val(deref(obj));
    if (v.kind == Text) {
        auto i = offset(v.text, a);
        return text(v.text.substr(i, offset(v.text, b) - i));
    }
    if (v.kind != List || uint64_t(b) > v.items.size()) fail("slice out of bounds");
    W result = make(List);
    for (; a < b; ++a) lg_v_append(result, v.items[a]);
    return result;
}
W lg_v_range(W lo, W hi) {
    W id = make(Range, number(lo));
    val(id).end = number(hi);
    return id;
}
W lg_v_iter(W obj) {
    W id = make(Iter);
    auto &src = val(obj);
    auto &it = val(id);
    if (src.kind == Range) it.n = src.n;
    else if (src.kind == Map || src.kind == List) it.end = W(src.items.size());
    else if (src.kind != Text) fail("not iterable");
    it.items = {obj};
    return id;
}
W lg_v_next(W id) {
    auto &it = as(id, Iter);
    auto &v = val(at(id, 0));
    if (v.kind == Range) return it.n < v.end ? make(Int, it.n++) : 0;
    if (v.kind == Text) {
        size_t start = size_t(it.n);
        if (start == v.text.size()) return 0;
        it.n = W(nextByte(v.text, start));
        return text(v.text.substr(start, it.n - start));
    }
    return it.n >= it.end ? 0 : (v.kind == Map ? v.keys : v.items)[it.n++];
}

W lg_v_not(W x) { return make(Bool, !as(x, Bool).n); }
W lg_v_neg(W x) {
    return kind(x) == Real ? real(-val(x).real) : make(Int, W(0ULL - uint64_t(number(x))));
}
W lg_v_eq(W a, W b) { return make(Bool, equal(a, b)); }
W lg_v_ne(W a, W b) { return make(Bool, !equal(a, b)); }
W lg_v_lt(W a, W b) { return make(Bool, less(a, b)); }
W lg_v_gt(W a, W b) { return make(Bool, less(b, a)); }
W lg_v_le(W a, W b) { return make(Bool, less(a, b) || equal(a, b)); }
W lg_v_ge(W a, W b) { return make(Bool, less(b, a) || equal(a, b)); }
W lg_v_add(W a, W b) {
    switch (kind(a)) {
    case Text: return text(val(a).text + as(b, Text).text);
    case Real: return real(val(a).real + as(b, Real).real);
    case Rows: case List: {
        W id = make(List);
        for (auto x : val(a).items) lg_v_append(id, x);
        for (auto x : as(b, List).items) lg_v_append(id, x);
        return id;
    }
    default: return make(Int, W(uint64_t(number(a)) + uint64_t(number(b))));
    }
}
W lg_v_extend(W a, W b) {
    if (kind(a) != List && kind(a) != Rows) return lg_v_add(a, b);
    auto &items = as(b, List).items;
    size_t n = items.size();
    for (size_t i = 0; i < n; ++i) lg_v_append(a, items[i]);
    return a;
}
W lg_v_sub(W a, W b) {
    if (kind(a) == Real) return real(val(a).real - as(b, Real).real);
    return make(Int, W(uint64_t(number(a)) - uint64_t(number(b))));
}
W lg_v_mul(W a, W b) {
    if (kind(a) == Real) return real(val(a).real * as(b, Real).real);
    return make(Int, W(uint64_t(number(a)) * uint64_t(number(b))));
}
W lg_v_div(W a, W b) {
    if (kind(a) == Real) return real(val(a).real / as(b, Real).real);
    W x = number(a), y = number(b);
    if (!y) fail("division by zero");
    return make(Int, x == INT64_MIN && y == -1 ? x : x / y);
}
W lg_v_rem(W a, W b) {
    W x = number(a), y = number(b);
    if (!y) fail("division by zero");
    return make(Int, y == -1 ? 0 : x % y);
}
W lg_v_and(W a, W b) { return make(Int, number(a) & number(b)); }
W lg_v_or(W a, W b) { return make(Int, number(a) | number(b)); }
W lg_v_xor(W a, W b) { return make(Int, number(a) ^ number(b)); }
W lg_v_shl(W a, W b) {
    W n = number(b);
    if (n < 0 || n > 63) fail("shift out of bounds");
    return make(Int, W(uint64_t(number(a)) << n));
}
W lg_v_shr(W a, W b) {
    W n = number(b);
    if (n < 0 || n > 63) fail("shift out of bounds");
    return make(Int, number(a) >> n);
}
} // extern "C"

static string quoteText(const string &s, bool json) {
    string out = "\"";
    for (unsigned char c : s) {
        switch (c) {
        case '"': out += "\\\""; break;
        case '\\': out += "\\\\"; break;
        case '\t': out += "\\t"; break;
        case '\r': out += "\\r"; break;
        case '\n': out += "\\n"; break;
        case '\b': out += "\\b"; break;
        case '\f': out += "\\f"; break;
        default:
            if (c < 32 || (json && (c == '<' || c == '>' || c == '&'))) {
                char buf[7];
                std::snprintf(buf, sizeof(buf), "\\u%04x", unsigned(c));
                out += buf;
            } else out += char(c);
        }
    }
    return out + '"';
}

static string decimal(double n, bool json) {
    if (n == 0) return "0";
    if (!std::isfinite(n) && json) fail("non-finite JSON number");
    double m = std::abs(n);
    bool fixed = json ? (m >= 1e-6 && m < 1e21) : (m >= 1e-4 && m < 1e6);
    char buf[128];
    auto result = std::to_chars(buf, buf + sizeof(buf), n,
                                fixed ? std::chars_format::fixed : std::chars_format::scientific);
    if (result.ec != std::errc()) fail("float format");
    string out(buf, result.ptr);
    auto p = out.find("e-0");
    if (json && p != string::npos) out.erase(p + 2, 1);
    return out;
}

static vector<size_t> keyOrder(const Value &v) {
    vector<size_t> order(v.keys.size());
    std::iota(order.begin(), order.end(), 0);
    for (W k : v.keys) if (kind(k) != Text) fail("JSON object key must be string");
    std::sort(order.begin(), order.end(), [&](size_t i, size_t j) {
        return val(v.keys[i]).text < val(v.keys[j]).text;
    });
    return order;
}

// 打印保留映射插入序；仅 JSON 的对象键排序。
static string format(W id, bool json = false, int depth = 0) {
    if (depth > 256) fail("value nesting too deep");
    if (!id) return "()";
    id = deref(id);
    if (id < 0) return std::to_string(number(id));
    auto &v = val(id);
    string out, close;
    vector<size_t> order;
    switch (v.kind) {
    case Text: return json || depth ? quoteText(v.text, json) : v.text;
    case Int: return std::to_string(v.n);
    case Real: return decimal(v.real, json);
    case Bool: return v.n ? "true" : "false";
    case Variant:
        if (json) {
            if (v.text == "None") return "null";
            fail("invalid JSON variant");
        }
        if (v.end) return v.text + "(" + format(v.n, false, depth + 1) + ")";
        if (v.items.empty()) return v.text;
        out = v.text + "("; close = ")"; break;
    case Map: case Record:
        if (json) order = keyOrder(v);
        out = !json && v.kind == Record ? v.text + "{" : "{";
        close = "}"; break;
    case List: out = "["; close = "]"; break;
    case Range: return std::to_string(v.n) + ".." + std::to_string(v.end);
    default: fail("not printable");
    }
    for (size_t i = 0; i < v.items.size(); ++i) {
        if (i) out += json ? "," : ", ";
        size_t k = order.empty() ? i : order[i];
        if (!v.keys.empty()) {
            out += v.kind == Record && !json ? val(v.keys[k]).text : format(v.keys[k], json, depth + 1);
            out += json ? ":" : ": ";
        }
        out += format(v.items[k], json, depth + 1);
    }
    return out + close;
}

class Json {
    const string &s;
    size_t i = 0;
    char peek() const { return i < s.size() ? s[i] : 0; }
    bool take(char c) {
        if (peek() != c) return false;
        ++i;
        return true;
    }
    void need(char c) { if (!take(c)) fail("invalid JSON"); }
    void ws() { while (take(' ') || take('\t') || take('\r') || take('\n')) {} }
    W hex4() {
        W code = 0;
        for (int n = 0; n < 4; ++n) { code = code * 16 + hexDigit(peek()); ++i; }
        return code;
    }
    string quoted() {
        need('"');
        string out;
        while (!take('"')) {
            if (static_cast<unsigned char>(peek()) < 32) fail("invalid JSON string");
            if (!take('\\')) { out += s[i++]; continue; }
            if (take('u')) {
                W code = hex4();
                if (code >= 0xd800 && code < 0xdc00) {
                    need('\\'); need('u');
                    W low = hex4();
                    if (low < 0xdc00 || low >= 0xe000) fail("invalid surrogate");
                    code = 0x10000 + (code - 0xd800) * 1024 + low - 0xdc00;
                }
                out += utf8(code);
            } else {
                auto pos = string("\"\\/bfnrt").find(peek());
                if (pos == string::npos) fail("invalid JSON escape");
                out += "\"\\/\b\f\n\r\t"[pos];
                ++i;
            }
        }
        return out;
    }
    void digits() {
        size_t start = i;
        while (peek() >= '0' && peek() <= '9') ++i;
        if (i == start) fail("invalid JSON number");
    }
    W number() {
        size_t start = i;
        take('-');
        if (!take('0')) digits();
        bool fraction = take('.');
        if (fraction) digits();
        if (take('e') || take('E')) {
            fraction = true;
            if (!take('-')) take('+');
            digits();
        }
        auto raw = s.substr(start, i - start);
        return fraction ? real(parseReal(raw)) : make(Int, parseInteger(raw));
    }
    W parse(int depth) {
        if (depth > 256) fail("JSON nesting too deep");
        ws();
        if (peek() == '"') return text(quoted());
        if (s.compare(i, 4, "null") == 0) { i += 4; return variant("None"); }
        if (s.compare(i, 4, "true") == 0) { i += 4; return make(Bool, 1); }
        if (s.compare(i, 5, "false") == 0) { i += 5; return make(Bool, 0); }
        if (take('[')) {
            W id = make(List);
            ws();
            if (take(']')) return id;
            do {
                lg_v_append(id, parse(depth + 1));
                ws();
            } while (take(','));
            need(']');
            return id;
        }
        if (!take('{')) return number();
        W id = make(Map);
        ws();
        if (take('}')) return id;
        do {
            ws();
            W key = text(quoted());
            ws();
            need(':');
            lg_v_set(id, key, parse(depth + 1));
            ws();
        } while (take(','));
        need('}');
        W sorted = make(Map);
        for (size_t k : keyOrder(val(id))) {
            val(sorted).keys.push_back(val(id).keys[k]);
            val(sorted).items.push_back(val(id).items[k]);
        }
        return sorted;
    }
public:
    explicit Json(const string &input) : s(input) {}
    W read() {
        W result = parse(0);
        ws();
        if (i != s.size()) fail("trailing JSON input");
        return result;
    }
};

extern "C" {
W lg_v_b_print(W args) {
    bool first = true;
    for (W id : as(args, List).items) {
        if (!first) std::putchar(' ');
        first = false;
        string s = format(id);
        std::fwrite(s.data(), 1, s.size(), stdout);
    }
    return 0;
}
W lg_v_b_println(W args) {
    lg_v_b_print(args);
    std::putchar('\n');
    return 0;
}
W lg_v_b_str(W args) { return text(format(at(args, 0))); }
W lg_v_b_char(W args) { return text(utf8(number(at(args, 0)))); }
W lg_v_b_int(W args) {
    if (at(args, 0) < 0) return at(args, 0);
    auto &v = val(at(args, 0));
    if (v.kind == Int) return at(args, 0);
    if (v.kind == Text) return make(Int, parseInteger(v.text));
    if (v.kind != Real || !std::isfinite(v.real) || v.real < -0x1p63 || v.real >= 0x1p63)
        fail("invalid int conversion");
    return make(Int, W(v.real));
}
W lg_v_b_float(W args) {
    if (at(args, 0) < 0) return real(double(number(at(args, 0))));
    auto &v = val(at(args, 0));
    if (v.kind == Real) return at(args, 0);
    if (v.kind == Text) return real(parseReal(v.text));
    return real(double(number(at(args, 0))));
}
W lg_v_length(W value) {
    auto &v = raw(deref(value));
    if (v.kind == Rows) return make(Int, v.n);
    if (v.kind == Text)
        return make(Int, std::count_if(v.text.begin(), v.text.end(), [](char c) { return (c & 0xc0) != 0x80; }));
    if (v.kind == Range) return make(Int, v.end <= v.n ? 0 : W(uint64_t(v.end) - uint64_t(v.n)));
    if (v.kind != List && v.kind != Map) fail("invalid len");
    return make(Int, W(v.items.size()));
}
W lg_v_b_push(W args) { return lg_v_append(at(args, 0), at(args, 1)); }
W lg_v_b_has(W args) {
    auto &v = as(at(args, 0), Map);
    return make(Bool, lookup(v, at(args, 1)) < v.keys.size());
}
W lg_v_b_keys(W args) {
    W out = make(List);
    val(out).items = as(at(args, 0), Map).keys;
    return out;
}
W lg_v_b_values(W args) {
    W out = make(List);
    for (W item : as(at(args, 0), Map).items) lg_v_append(out, item);
    return out;
}
W lg_v_b_isNone(W args) { return make(Bool, as(at(args, 0), Variant).text == "None"); }
W lg_v_b_err(W args) {
    W error = lg_v_record(text("error"));
    lg_v_set(error, text("msg"), at(args, 0));
    return error;
}
W lg_v_b_makeChan(W) { return make(Channel); }
W lg_v_b_send(W args) {
    auto &q = as(at(args, 0), Channel).items;
    if (q.size() >= 1024) fail("channel 缓冲已满（1024）");
    q.push_back(copyValue(at(args, 1)));
    return 0;
}
W lg_v_b_recv(W args) {
    auto &q = as(at(args, 0), Channel).items;
    if (q.empty()) {
        W error = lg_v_record(text("error"));
        lg_v_set(error, text("msg"), text("channel 空"));
        return variant("Err", {error});
    }
    W v = q.front();
    q.erase(q.begin());
    return variant("Ok", {v});
}
W lg_v_b_assert(W args) {
    if (!as(at(args, 0), Bool).n)
        fail(val(args).items.size() > 1 ? format(at(args, 1)) : "assertion failed");
    return 0;
}
W lg_v_b_jsonParse(W args) { return Json(as(at(args, 0), Text).text).read(); }
W lg_v_b_jsonStringify(W args) { return text(format(at(args, 0), true)); }
} // extern "C"
