#include "vela_rt.h"

#include <ctype.h>
#include <errno.h>
#include <limits.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <time.h>
#include <unistd.h>

_Thread_local VelaEvFrame *vela_ev_top = NULL;

#ifdef VELA_TRACK_ALLOCS
static int64_t vela_live_count = 0;
#endif
static int vela_g_argc = 0;
static char **vela_g_argv = NULL;

static void *xmalloc(size_t sz) {
    void *p = malloc(sz ? sz : 1);
    if (!p) {
        fprintf(stderr, "vela runtime: out of memory\n");
        abort();
    }
    return p;
}

static void *xrealloc(void *ptr, size_t sz) {
    void *p = realloc(ptr, sz ? sz : 1);
    if (!p) {
        fprintf(stderr, "vela runtime: out of memory\n");
        abort();
    }
    return p;
}

static void obj_init(VelaObj *o, uint8_t kind) {
    o->rc = 1;
    o->kind = kind;
    o->shared = 0;
#ifdef VELA_TRACK_ALLOCS
    __atomic_add_fetch(&vela_live_count, 1, __ATOMIC_RELAXED);
#endif
}

static uint64_t vela_rng_seed_seq = 0;
static _Thread_local uint64_t vela_rng_state = 0;

static inline uint64_t mix64(uint64_t x) {
    x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9ULL;
    x = (x ^ (x >> 27)) * 0x94d049bb133111ebULL;
    return x ^ (x >> 31);
}

static uint64_t vela_splitmix64(uint64_t *x) {
    return mix64(*x += 0x9e3779b97f4a7c15ULL);
}

static uint64_t vela_next_u64(void) {
    if (vela_rng_state == 0) {
        struct timespec ts;
        clock_gettime(CLOCK_REALTIME, &ts);
        uint64_t seq = __atomic_add_fetch(&vela_rng_seed_seq, 1, __ATOMIC_RELAXED);
        uint64_t seed = (uint64_t)ts.tv_sec * 1000000007ULL ^ (uint64_t)ts.tv_nsec ^
                        ((uint64_t)(uintptr_t)&ts) ^ (seq * 0x9e3779b97f4a7c15ULL);
        vela_rng_state = vela_splitmix64(&seed);
        if (vela_rng_state == 0) vela_rng_state = 0x2545f4914f6cdd1dULL;
    }
    uint64_t x = vela_rng_state;
    x ^= x >> 12;
    x ^= x << 25;
    x ^= x >> 27;
    vela_rng_state = x;
    return x * 0x2545f4914f6cdd1dULL;
}

static int64_t vela_rand_int(int64_t bound) {
    if (bound <= 0) return 0;
    uint64_t ubound = (uint64_t)bound;
    uint64_t threshold = (0ULL - ubound) % ubound;
    uint64_t r;
    do {
        r = vela_next_u64();
    } while (r < threshold);
    return (int64_t)(r % ubound);
}

void vela_rt_init(int argc, char **argv) {
    vela_g_argc = argc;
    vela_g_argv = argv;
}

void vela_rt_shutdown(void) {
    /* Optional leak hook checked in tests via vela_rt_live_allocs(). */
}

int64_t vela_rt_live_allocs(void) {
#ifdef VELA_TRACK_ALLOCS
    return __atomic_load_n(&vela_live_count, __ATOMIC_RELAXED);
#else
    return 0;
#endif
}

void vela_free_obj(VelaObj *o) {
#ifdef VELA_TRACK_ALLOCS
    __atomic_sub_fetch(&vela_live_count, 1, __ATOMIC_RELAXED);
#endif
    switch (o->kind) {
    case VELA_STR: {
        VelaStr *s = (VelaStr *)o;
        free(s->data);
        free(s);
        break;
    }
    case VELA_LIST: {
        VelaList *l = (VelaList *)o;
        for (size_t i = 0; i < l->len; i++) vela_release(l->items[i]);
        free(l->items);
        free(l);
        break;
    }
    case VELA_MAP: {
        VelaMap *m = (VelaMap *)o;
        for (size_t i = 0; i < m->entry_len; i++) {
            if (m->entries[i].alive) {
                vela_release(m->entries[i].key);
                vela_release(m->entries[i].val);
            }
        }
        free(m->entries);
        free(m->buckets);
        free(m);
        break;
    }
    case VELA_BOX: {
        VelaBox *b = (VelaBox *)o;
        pthread_mutex_destroy(&b->mu);
        vela_release(b->val);
        free(b);
        break;
    }
    case VELA_CTOR: {
        VelaCtor *c = (VelaCtor *)o;
        for (size_t i = 0; i < c->arity; i++) vela_release(c->fields[i]);
        free(c->fields);
        free(c);
        break;
    }
    case VELA_TUPLE: {
        VelaTuple *t = (VelaTuple *)o;
        for (size_t i = 0; i < t->len; i++) vela_release(t->items[i]);
        free(t->items);
        free(t);
        break;
    }
    case VELA_CLOSURE: {
        VelaClosure *cl = (VelaClosure *)o;
        for (size_t i = 0; i < cl->env_len; i++) vela_release(cl->env[i]);
        free(cl->env);
        free(cl);
        break;
    }
    case VELA_TASK: {
        VelaTask *t = (VelaTask *)o;
        pthread_mutex_destroy(&t->join_mu);
        if (t->cl) vela_release((VelaVal){.kind = VELA_CLOSURE, .as.obj = &t->cl->hdr});
        vela_release(t->result);
        free(t);
        break;
    }
    case VELA_SCOPE: {
        VelaScope *sc = (VelaScope *)o;
        for (size_t i = 0; i < sc->len; i++) {
            VelaTask *t = sc->tasks[i];
            pthread_mutex_lock(&t->join_mu);
            if (!t->joined) {
                pthread_join(t->tid, NULL);
                t->joined = true;
            }
            pthread_mutex_unlock(&t->join_mu);
            vela_release((VelaVal){.kind = VELA_TASK, .as.obj = &t->hdr});
        }
        free(sc->tasks);
        free(sc);
        break;
    }
    case VELA_CHAN: {
        VelaChan *ch = (VelaChan *)o;
        for (size_t i = 0; i < ch->count; i++) {
            vela_release(ch->buf[(ch->head + i) % ch->cap]);
        }
        free(ch->buf);
        pthread_mutex_destroy(&ch->mu);
        pthread_cond_destroy(&ch->not_empty);
        pthread_cond_destroy(&ch->not_full);
        free(ch);
        break;
    }
    default:
        free(o);
    }
}

void vela_mark_shared(VelaVal v) {
    if (v.kind < VELA_STR || !v.as.obj) return;
    VelaObj *o = v.as.obj;
    if (__atomic_load_n(&o->shared, __ATOMIC_ACQUIRE)) return;
    if (__atomic_load_n(&o->rc, __ATOMIC_RELAXED) < 0) return;
    uint8_t prev = __atomic_exchange_n(&o->shared, 1, __ATOMIC_RELEASE);
    if (prev) return;
    switch (o->kind) {
    case VELA_LIST: {
        VelaList *l = (VelaList *)o;
        for (size_t i = 0; i < l->len; i++) vela_mark_shared(l->items[i]);
        break;
    }
    case VELA_MAP: {
        VelaMap *m = (VelaMap *)o;
        for (size_t i = 0; i < m->entry_len; i++) {
            if (m->entries[i].alive) {
                vela_mark_shared(m->entries[i].key);
                vela_mark_shared(m->entries[i].val);
            }
        }
        break;
    }
    case VELA_BOX: {
        VelaBox *b = (VelaBox *)o;
        pthread_mutex_lock(&b->mu);
        VelaVal inner = b->val;
        vela_mark_shared(inner);
        pthread_mutex_unlock(&b->mu);
        break;
    }
    case VELA_CTOR: {
        VelaCtor *c = (VelaCtor *)o;
        for (size_t i = 0; i < c->arity; i++) vela_mark_shared(c->fields[i]);
        break;
    }
    case VELA_TUPLE: {
        VelaTuple *t = (VelaTuple *)o;
        for (size_t i = 0; i < t->len; i++) vela_mark_shared(t->items[i]);
        break;
    }
    case VELA_CLOSURE: {
        VelaClosure *cl = (VelaClosure *)o;
        for (size_t i = 0; i < cl->env_len; i++) vela_mark_shared(cl->env[i]);
        break;
    }
    default:
        break;
    }
}

static size_t next_pow2(size_t n) {
    size_t p = 16;
    while (p < n) {
        if (p > SIZE_MAX / 2) {
            fprintf(stderr, "vela runtime: out of memory\n");
            abort();
        }
        p *= 2;
    }
    return p;
}

static uint64_t fnv1a_bytes(uint64_t h, const void *data, size_t len) {
    const unsigned char *p = (const unsigned char *)data;
    while (len >= 8) {
        uint64_t w;
        memcpy(&w, p, 8);
        h ^= w;
        h *= 0x9e3779b97f4a7c15ULL;
        h ^= h >> 32;
        p += 8;
        len -= 8;
    }
    for (size_t i = 0; i < len; i++) {
        h ^= (uint64_t)p[i];
        h *= 1099511628211ULL;
    }
    return h;
}

static uint64_t fnv1a_cstr(const char *s) {
    if (!s) return 14695981039346656037ULL;
    return fnv1a_bytes(14695981039346656037ULL, s, strlen(s));
}

/* --- Constructors --- */
VelaVal vela_str_from(const char *s, size_t len) {
    VelaStr *o = (VelaStr *)xmalloc(sizeof(VelaStr));
    obj_init(&o->hdr, VELA_STR);
    o->len = len;
    o->cap = len + 1;
    o->data = (char *)xmalloc(o->cap);
    if (len > 0) memcpy(o->data, s, len);
    o->data[len] = '\0';
    return (VelaVal){.kind = VELA_STR, .as.obj = &o->hdr};
}

VelaVal vela_str_lit(const char *s) {
    return vela_str_from(s, s ? strlen(s) : 0);
}

VelaVal vela_list_new(size_t cap) {
    VelaList *l = (VelaList *)xmalloc(sizeof(VelaList));
    obj_init(&l->hdr, VELA_LIST);
    l->len = 0;
    l->cap = cap > 0 ? cap : 4;
    l->items = (VelaVal *)xmalloc(l->cap * sizeof(VelaVal));
    return (VelaVal){.kind = VELA_LIST, .as.obj = &l->hdr};
}

VelaVal vela_list_from(const VelaVal *items, size_t len) {
    VelaVal lv = vela_list_new(len > 0 ? len : 4);
    VelaList *l = (VelaList *)lv.as.obj;
    for (size_t i = 0; i < len; i++) {
        l->items[i] = vela_retain(items[i]);
    }
    l->len = len;
    return lv;
}

VelaVal vela_map_new(size_t cap) {
    size_t mcap = cap > 0 ? cap : 8;
    if (mcap >= (size_t)INT32_MAX / 2) {
        fprintf(stderr, "vela runtime: map capacity exceeds int32_t limit\n");
        abort();
    }
    if (mcap > SIZE_MAX / sizeof(VelaMapEntry)) {
        fprintf(stderr, "vela runtime: out of memory\n");
        abort();
    }
    size_t bcap = next_pow2(mcap * 2);
    if (bcap >= (size_t)INT32_MAX) {
        fprintf(stderr, "vela runtime: map capacity exceeds int32_t limit\n");
        abort();
    }
    VelaMap *m = (VelaMap *)xmalloc(sizeof(VelaMap));
    obj_init(&m->hdr, VELA_MAP);
    m->len = 0;
    m->entry_len = 0;
    m->cap = mcap;
    m->entries = (VelaMapEntry *)xmalloc(m->cap * sizeof(VelaMapEntry));
    m->bucket_cap = bcap;
    m->bucket_used = 0;
    m->buckets = (int32_t *)calloc(m->bucket_cap, sizeof(int32_t));
    if (!m->buckets) {
        fprintf(stderr, "vela runtime: out of memory\n");
        abort();
    }
    return (VelaVal){.kind = VELA_MAP, .as.obj = &m->hdr};
}

VelaVal vela_box_new(VelaVal initial) {
    VelaBox *b = (VelaBox *)xmalloc(sizeof(VelaBox));
    obj_init(&b->hdr, VELA_BOX);
    pthread_mutex_init(&b->mu, NULL);
    b->val = vela_retain(initial);
    return (VelaVal){.kind = VELA_BOX, .as.obj = &b->hdr};
}

VelaVal vela_box_get(VelaVal box) {
    VelaBox *b = (VelaBox *)box.as.obj;
    pthread_mutex_lock(&b->mu);
    VelaVal r = vela_retain(b->val);
    pthread_mutex_unlock(&b->mu);
    return r;
}

void vela_box_set(VelaVal box, VelaVal val) {
    VelaBox *b = (VelaBox *)box.as.obj;
    pthread_mutex_lock(&b->mu);
    if (__atomic_load_n(&b->hdr.shared, __ATOMIC_ACQUIRE)) {
        vela_mark_shared(val);
    }
    VelaVal nv = vela_retain(val);
    VelaVal old = b->val;
    b->val = nv;
    pthread_mutex_unlock(&b->mu);
    vela_release(old);
}

VelaVal vela_ctor_new(const char *tag, size_t arity, const char **field_names, const VelaVal *fields) {
    VelaCtor *c = (VelaCtor *)xmalloc(sizeof(VelaCtor));
    obj_init(&c->hdr, VELA_CTOR);
    c->tag = tag;
    c->tag_hash = fnv1a_cstr(tag);
    c->field_names = field_names;
    c->arity = arity;
    c->is_distinct = 0;
    c->fields = arity > 0 ? (VelaVal *)xmalloc(arity * sizeof(VelaVal)) : NULL;
    for (size_t i = 0; i < arity; i++) {
        c->fields[i] = vela_retain(fields[i]);
    }
    return (VelaVal){.kind = VELA_CTOR, .as.obj = &c->hdr};
}

VelaVal vela_distinct_new(const char *tag, const char **field_names, VelaVal val) {
    VelaVal v = vela_ctor_new(tag, 1, field_names, &val);
    ((VelaCtor *)v.as.obj)->is_distinct = 1;
    return v;
}

VelaVal vela_ctor_spread(const char *tag, VelaVal base, size_t n_updates, const char **names, const VelaVal *vals) {
    VelaCtor *bc = (VelaCtor *)base.as.obj;
    VelaVal *nf = bc->arity > 0 ? (VelaVal *)xmalloc(bc->arity * sizeof(VelaVal)) : NULL;
    for (size_t i = 0; i < bc->arity; i++) {
        nf[i] = vela_retain(bc->fields[i]);
    }
    for (size_t u = 0; u < n_updates; u++) {
        for (size_t i = 0; i < bc->arity; i++) {
            if (bc->field_names && bc->field_names[i] && strcmp(bc->field_names[i], names[u]) == 0) {
                vela_release(nf[i]);
                nf[i] = vela_retain(vals[u]);
                break;
            }
        }
    }
    VelaCtor *c = (VelaCtor *)xmalloc(sizeof(VelaCtor));
    obj_init(&c->hdr, VELA_CTOR);
    c->tag = tag;
    c->tag_hash = fnv1a_cstr(tag);
    c->field_names = bc->field_names;
    c->arity = bc->arity;
    c->is_distinct = bc->is_distinct;
    c->fields = nf;
    return (VelaVal){.kind = VELA_CTOR, .as.obj = &c->hdr};
}

VelaVal vela_tuple_new(size_t len, const VelaVal *items) {
    VelaTuple *t = (VelaTuple *)xmalloc(sizeof(VelaTuple));
    obj_init(&t->hdr, VELA_TUPLE);
    t->len = len;
    t->items = len > 0 ? (VelaVal *)xmalloc(len * sizeof(VelaVal)) : NULL;
    for (size_t i = 0; i < len; i++) t->items[i] = vela_retain(items[i]);
    return (VelaVal){.kind = VELA_TUPLE, .as.obj = &t->hdr};
}

VelaVal vela_closure_new(VelaFnPtr fn, size_t env_len, const VelaVal *env) {
    VelaClosure *cl = (VelaClosure *)xmalloc(sizeof(VelaClosure));
    obj_init(&cl->hdr, VELA_CLOSURE);
    cl->fn = fn;
    cl->env_len = env_len;
    cl->env = env_len > 0 ? (VelaVal *)xmalloc(env_len * sizeof(VelaVal)) : NULL;
    for (size_t i = 0; i < env_len; i++) cl->env[i] = vela_retain(env[i]);
    return (VelaVal){.kind = VELA_CLOSURE, .as.obj = &cl->hdr};
}

/* --- Panic & Assertions --- */
VelaVal vela_panic(const char *msg) {
    fprintf(stderr, "panic: %s\n", msg ? msg : "");
    exit(1);
}

VelaVal vela_assert(VelaVal cond, const char *msg) {
    if (cond.kind != VELA_BOOL || !cond.as.b) {
        vela_panic(msg ? msg : "assertion failed");
    }
    return vela_unit();
}

VelaVal vela_assert_eq(VelaVal a, VelaVal b) {
    if (!vela_eq(a, b)) {
        VelaVal sa = vela_debug(a);
        VelaVal sb = vela_debug(b);
        fprintf(stderr, "panic: assertion failed: left = %s, right = %s\n",
                ((VelaStr *)sa.as.obj)->data, ((VelaStr *)sb.as.obj)->data);
        vela_release(sa);
        vela_release(sb);
        exit(1);
    }
    return vela_unit();
}

/* --- Arithmetic & Comparisons --- */
VelaVal vela_add(VelaVal a, VelaVal b) {
    if (a.kind == VELA_STR) return vela_concat(a, b);
    if (a.kind == VELA_FLOAT) return vela_float(a.as.f + b.as.f);
    return vela_int(a.as.i + b.as.i);
}
VelaVal vela_sub(VelaVal a, VelaVal b) {
    if (a.kind == VELA_FLOAT) return vela_float(a.as.f - b.as.f);
    return vela_int(a.as.i - b.as.i);
}
VelaVal vela_mul(VelaVal a, VelaVal b) {
    if (a.kind == VELA_FLOAT) return vela_float(a.as.f * b.as.f);
    return vela_int(a.as.i * b.as.i);
}
VelaVal vela_div(VelaVal a, VelaVal b) {
    if (a.kind == VELA_FLOAT) return vela_float(a.as.f / b.as.f);
    return vela_int(vela_i64_div(a.as.i, b.as.i));
}
VelaVal vela_mod(VelaVal a, VelaVal b) {
    return vela_int(vela_i64_mod(a.as.i, b.as.i));
}
VelaVal vela_neg(VelaVal a) {
    if (a.kind == VELA_FLOAT) return vela_float(-a.as.f);
    return vela_int(vela_i64_neg(a.as.i));
}
VelaVal vela_not(VelaVal a) {
    return vela_bool(!a.as.b);
}

static int64_t map_find_entry(const VelaMap *m, VelaVal key, uint64_t h);

bool vela_eq(VelaVal a, VelaVal b) {
    if (a.kind != b.kind) return false;
    switch (a.kind) {
    case VELA_UNIT: return true;
    case VELA_INT: return a.as.i == b.as.i;
    case VELA_FLOAT: return a.as.f == b.as.f;
    case VELA_BOOL: return a.as.b == b.as.b;
    case VELA_CHAR: return a.as.ch == b.as.ch;
    case VELA_STR: {
        VelaStr *sa = (VelaStr *)a.as.obj, *sb = (VelaStr *)b.as.obj;
        return sa->len == sb->len && memcmp(sa->data, sb->data, sa->len) == 0;
    }
    case VELA_LIST: {
        VelaList *la = (VelaList *)a.as.obj, *lb = (VelaList *)b.as.obj;
        if (la->len != lb->len) return false;
        for (size_t i = 0; i < la->len; i++) if (!vela_eq(la->items[i], lb->items[i])) return false;
        return true;
    }
    case VELA_TUPLE: {
        VelaTuple *ta = (VelaTuple *)a.as.obj, *tb = (VelaTuple *)b.as.obj;
        if (ta->len != tb->len) return false;
        for (size_t i = 0; i < ta->len; i++) if (!vela_eq(ta->items[i], tb->items[i])) return false;
        return true;
    }
    case VELA_CTOR: {
        VelaCtor *ca = (VelaCtor *)a.as.obj, *cb = (VelaCtor *)b.as.obj;
        if (ca->arity != cb->arity || strcmp(ca->tag, cb->tag) != 0) return false;
        for (size_t i = 0; i < ca->arity; i++) if (!vela_eq(ca->fields[i], cb->fields[i])) return false;
        return true;
    }
    case VELA_MAP: {
        VelaMap *ma = (VelaMap *)a.as.obj, *mb = (VelaMap *)b.as.obj;
        if (ma->len != mb->len) return false;
        for (size_t i = 0; i < ma->entry_len; i++) {
            if (!ma->entries[i].alive) continue;
            int64_t idx = map_find_entry(mb, ma->entries[i].key, ma->entries[i].hash);
            if (idx < 0 || !vela_eq(mb->entries[idx].val, ma->entries[i].val)) return false;
        }
        return true;
    }
    default:
        return a.as.obj == b.as.obj;
    }
}

static size_t utf8_encode_one(uint32_t cp, char out[4]) {
    if (cp > 0x10FFFF || (cp >= 0xD800 && cp <= 0xDFFF)) cp = 0xFFFD;
    if (cp <= 0x7F) {
        out[0] = (char)cp;
        return 1;
    }
    if (cp <= 0x7FF) {
        out[0] = (char)(0xC0 | (cp >> 6));
        out[1] = (char)(0x80 | (cp & 0x3F));
        return 2;
    }
    if (cp <= 0xFFFF) {
        out[0] = (char)(0xE0 | (cp >> 12));
        out[1] = (char)(0x80 | ((cp >> 6) & 0x3F));
        out[2] = (char)(0x80 | (cp & 0x3F));
        return 3;
    }
    out[0] = (char)(0xF0 | (cp >> 18));
    out[1] = (char)(0x80 | ((cp >> 12) & 0x3F));
    out[2] = (char)(0x80 | ((cp >> 6) & 0x3F));
    out[3] = (char)(0x80 | (cp & 0x3F));
    return 4;
}

static uint32_t utf8_decode_one(const char *s, size_t len, size_t *consumed) {
    if (len == 0) {
        *consumed = 0;
        return 0;
    }
    unsigned char b0 = (unsigned char)s[0];
    if (b0 < 0x80) {
        *consumed = 1;
        return b0;
    }
    if ((b0 & 0xE0) == 0xC0 && len >= 2) {
        unsigned char b1 = (unsigned char)s[1];
        if ((b1 & 0xC0) == 0x80) {
            uint32_t cp = ((uint32_t)(b0 & 0x1F) << 6) | (uint32_t)(b1 & 0x3F);
            if (cp >= 0x80) { *consumed = 2; return cp; }
        }
    } else if ((b0 & 0xF0) == 0xE0 && len >= 3) {
        unsigned char b1 = (unsigned char)s[1];
        unsigned char b2 = (unsigned char)s[2];
        if ((b1 & 0xC0) == 0x80 && (b2 & 0xC0) == 0x80) {
            uint32_t cp = ((uint32_t)(b0 & 0x0F) << 12) | ((uint32_t)(b1 & 0x3F) << 6) | (uint32_t)(b2 & 0x3F);
            if (cp >= 0x800 && !(cp >= 0xD800 && cp <= 0xDFFF)) { *consumed = 3; return cp; }
        }
    } else if ((b0 & 0xF8) == 0xF0 && len >= 4) {
        unsigned char b1 = (unsigned char)s[1];
        unsigned char b2 = (unsigned char)s[2];
        unsigned char b3 = (unsigned char)s[3];
        if ((b1 & 0xC0) == 0x80 && (b2 & 0xC0) == 0x80 && (b3 & 0xC0) == 0x80) {
            uint32_t cp = ((uint32_t)(b0 & 0x07) << 18) | ((uint32_t)(b1 & 0x3F) << 12) |
                          ((uint32_t)(b2 & 0x3F) << 6) | (uint32_t)(b3 & 0x3F);
            if (cp >= 0x10000 && cp <= 0x10FFFF) { *consumed = 4; return cp; }
        }
    }
    *consumed = 1;
    return 0xFFFD;
}

static const char *mem_find(const char *hay, size_t hay_len, const char *needle, size_t needle_len) {
    if (needle_len == 0) return hay;
    if (needle_len > hay_len) return NULL;
    size_t limit = hay_len - needle_len;
    unsigned char first = (unsigned char)needle[0];
    for (size_t i = 0; i <= limit; i++) {
        if ((unsigned char)hay[i] == first && memcmp(hay + i, needle, needle_len) == 0) {
            return hay + i;
        }
    }
    return NULL;
}

int vela_cmp(VelaVal a, VelaVal b) {
    if (a.kind == VELA_INT) return (a.as.i > b.as.i) - (a.as.i < b.as.i);
    if (a.kind == VELA_FLOAT) return (a.as.f > b.as.f) - (a.as.f < b.as.f);
    if (a.kind == VELA_STR) {
        VelaStr *sa = (VelaStr *)a.as.obj, *sb = (VelaStr *)b.as.obj;
        size_t minlen = sa->len < sb->len ? sa->len : sb->len;
        int r = minlen > 0 ? memcmp(sa->data, sb->data, minlen) : 0;
        if (r != 0) return (r > 0) - (r < 0);
        return (sa->len > sb->len) - (sa->len < sb->len);
    }
    if (a.kind == VELA_CHAR) return (a.as.ch > b.as.ch) - (a.as.ch < b.as.ch);
    return 0;
}

/* --- Formatting --- */
typedef struct {
    char  *buf;
    size_t len;
    size_t cap;
} StrBuf;

static void sb_append(StrBuf *sb, const char *s, size_t n) {
    if (sb->len + n + 1 > sb->cap) {
        size_t ncap = sb->cap ? sb->cap * 2 : 64;
        while (ncap < sb->len + n + 1) ncap *= 2;
        sb->buf = (char *)xrealloc(sb->buf, ncap);
        sb->cap = ncap;
    }
    memcpy(sb->buf + sb->len, s, n);
    sb->len += n;
    sb->buf[sb->len] = '\0';
}

static void sb_cstr(StrBuf *sb, const char *s) { sb_append(sb, s, strlen(s)); }

static void fmt_val(StrBuf *sb, VelaVal v, bool debug) {
    char tmp[128];
    switch (v.kind) {
    case VELA_UNIT: sb_cstr(sb, "()"); break;
    case VELA_INT: snprintf(tmp, sizeof(tmp), "%lld", (long long)v.as.i); sb_cstr(sb, tmp); break;
    case VELA_FLOAT: snprintf(tmp, sizeof(tmp), "%.15g", v.as.f); sb_cstr(sb, tmp); break;
    case VELA_BOOL: sb_cstr(sb, v.as.b ? "true" : "false"); break;
    case VELA_CHAR: {
        char utf8[4];
        size_t n = utf8_encode_one(v.as.ch, utf8);
        if (debug) {
            sb_cstr(sb, "'");
            if (v.as.ch == '\'' || v.as.ch == '\\') { sb_cstr(sb, "\\"); sb_append(sb, utf8, 1); }
            else if (v.as.ch == '\n') sb_cstr(sb, "\\n");
            else if (v.as.ch == '\t') sb_cstr(sb, "\\t");
            else if (v.as.ch == '\r') sb_cstr(sb, "\\r");
            else if (v.as.ch == '\0') sb_cstr(sb, "\\0");
            else if (v.as.ch < 0x20 || v.as.ch == 0x7F) {
                snprintf(tmp, sizeof(tmp), "\\x%02x", (unsigned)v.as.ch);
                sb_cstr(sb, tmp);
            } else {
                sb_append(sb, utf8, n);
            }
            sb_cstr(sb, "'");
        } else {
            sb_append(sb, utf8, n);
        }
        break;
    }
    case VELA_STR: {
        VelaStr *s = (VelaStr *)v.as.obj;
        if (debug) {
            sb_cstr(sb, "\"");
            for (size_t i = 0; i < s->len; i++) {
                unsigned char ch = (unsigned char)s->data[i];
                if (ch == '"' || ch == '\\') { sb_cstr(sb, "\\"); sb_append(sb, &s->data[i], 1); }
                else if (ch == '\n') sb_cstr(sb, "\\n");
                else if (ch == '\t') sb_cstr(sb, "\\t");
                else if (ch == '\r') sb_cstr(sb, "\\r");
                else if (ch == '\0') sb_cstr(sb, "\\0");
                else if (ch < 0x20) {
                    snprintf(tmp, sizeof(tmp), "\\x%02x", (unsigned)ch);
                    sb_cstr(sb, tmp);
                } else {
                    sb_append(sb, &s->data[i], 1);
                }
            }
            sb_cstr(sb, "\"");
        } else {
            sb_append(sb, s->data, s->len);
        }
        break;
    }
    case VELA_LIST: {
        VelaList *l = (VelaList *)v.as.obj;
        sb_cstr(sb, "[");
        for (size_t i = 0; i < l->len; i++) {
            if (i > 0) sb_cstr(sb, ", ");
            fmt_val(sb, l->items[i], true);
        }
        sb_cstr(sb, "]");
        break;
    }
    case VELA_TUPLE: {
        VelaTuple *t = (VelaTuple *)v.as.obj;
        sb_cstr(sb, "(");
        for (size_t i = 0; i < t->len; i++) {
            if (i > 0) sb_cstr(sb, ", ");
            fmt_val(sb, t->items[i], true);
        }
        sb_cstr(sb, ")");
        break;
    }
    case VELA_CTOR: {
        VelaCtor *c = (VelaCtor *)v.as.obj;
        if (c->arity == 0) { sb_cstr(sb, c->tag); break; }
        if (c->arity == 1 && c->is_distinct) { fmt_val(sb, c->fields[0], debug); break; }
        sb_cstr(sb, c->tag);
        sb_cstr(sb, "(");
        for (size_t i = 0; i < c->arity; i++) {
            if (i > 0) sb_cstr(sb, ", ");
            fmt_val(sb, c->fields[i], true);
        }
        sb_cstr(sb, ")");
        break;
    }
    case VELA_MAP: {
        VelaMap *m = (VelaMap *)v.as.obj;
        sb_cstr(sb, "{");
        bool first = true;
        for (size_t i = 0; i < m->entry_len; i++) {
            if (!m->entries[i].alive) continue;
            if (!first) sb_cstr(sb, ", ");
            first = false;
            fmt_val(sb, m->entries[i].key, true);
            sb_cstr(sb, ": ");
            fmt_val(sb, m->entries[i].val, true);
        }
        sb_cstr(sb, "}");
        break;
    }
    default: sb_cstr(sb, "<value>"); break;
    }
}

VelaVal vela_to_string(VelaVal v) {
    if (v.kind == VELA_STR) return vela_retain(v);
    StrBuf sb = {0};
    fmt_val(&sb, v, false);
    VelaVal out = vela_str_from(sb.buf ? sb.buf : "", sb.len);
    free(sb.buf);
    return out;
}

VelaVal vela_debug(VelaVal v) {
    StrBuf sb = {0};
    fmt_val(&sb, v, true);
    VelaVal out = vela_str_from(sb.buf ? sb.buf : "", sb.len);
    free(sb.buf);
    return out;
}

VelaVal vela_concat_own(VelaVal a, VelaVal b) {
    VelaVal sb = b.kind == VELA_STR ? vela_retain(b) : vela_to_string(b);
    VelaStr *xb = (VelaStr *)sb.as.obj;
    if (a.kind == VELA_STR && vela_is_unique(a.as.obj)) {
        VelaStr *xa = (VelaStr *)a.as.obj;
        if (xb->len > SIZE_MAX - 1 - xa->len) {
            fprintf(stderr, "vela runtime: out of memory\n");
            abort();
        }
        size_t total = xa->len + xb->len;
        if (total + 1 > xa->cap) {
            size_t ncap = (xa->cap && xa->cap <= SIZE_MAX / 2) ? xa->cap * 2 : 16;
            if (ncap < total + 1) ncap = total + 1;
            xa->data = (char *)xrealloc(xa->data, ncap);
            xa->cap = ncap;
        }
        if (xb->len > 0) memcpy(xa->data + xa->len, xb->data, xb->len);
        xa->len = total;
        xa->data[total] = '\0';
        vela_release(sb);
        return a;
    }
    VelaVal out = vela_concat(a, sb);
    vela_release(sb);
    vela_release(a);
    return out;
}

VelaVal vela_concat_bytes_own(VelaVal a, const char *s, size_t n) {
    if (a.kind != VELA_STR) {
        VelaVal sa = vela_to_string(a);
        vela_release(a);
        a = sa;
    }
    if (n == 0) return a;
    VelaStr *xa = (VelaStr *)a.as.obj;
    if (n > SIZE_MAX - 1 - xa->len) {
        fprintf(stderr, "vela runtime: out of memory\n");
        abort();
    }
    size_t total = xa->len + n;
    if (vela_is_unique(a.as.obj)) {
        if (total + 1 > xa->cap) {
            size_t ncap = (xa->cap && xa->cap <= SIZE_MAX / 2) ? xa->cap * 2 : 16;
            if (ncap < total + 1) ncap = total + 1;
            xa->data = (char *)xrealloc(xa->data, ncap);
            xa->cap = ncap;
        }
        memcpy(xa->data + xa->len, s, n);
        xa->len = total;
        xa->data[total] = '\0';
        return a;
    }
    VelaStr *out = (VelaStr *)xmalloc(sizeof(VelaStr));
    obj_init(&out->hdr, VELA_STR);
    out->len = total;
    out->cap = total + 1;
    out->data = (char *)xmalloc(out->cap);
    if (xa->len > 0) memcpy(out->data, xa->data, xa->len);
    memcpy(out->data + xa->len, s, n);
    out->data[total] = '\0';
    vela_release(a);
    return (VelaVal){.kind = VELA_STR, .as.obj = &out->hdr};
}

VelaVal vela_concat(VelaVal a, VelaVal b) {
    VelaVal sa = a.kind == VELA_STR ? a : vela_to_string(a);
    bool own_sa = a.kind != VELA_STR;
    VelaVal sb = b.kind == VELA_STR ? b : vela_to_string(b);
    bool own_sb = b.kind != VELA_STR;
    VelaStr *xa = (VelaStr *)sa.as.obj;
    VelaStr *xb = (VelaStr *)sb.as.obj;
    size_t total = xa->len + xb->len;
    VelaStr *out = (VelaStr *)xmalloc(sizeof(VelaStr));
    obj_init(&out->hdr, VELA_STR);
    out->len = total;
    out->cap = total + 1;
    out->data = (char *)xmalloc(out->cap);
    if (xa->len > 0) memcpy(out->data, xa->data, xa->len);
    if (xb->len > 0) memcpy(out->data + xa->len, xb->data, xb->len);
    out->data[total] = '\0';
    if (own_sa) vela_release(sa);
    if (own_sb) vela_release(sb);
    return (VelaVal){.kind = VELA_STR, .as.obj = &out->hdr};
}

VelaVal vela_range(int64_t a, int64_t b, bool inclusive) {
    if (inclusive && a > b) return vela_list_new(0);
    if (!inclusive && a >= b) return vela_list_new(0);
    uint64_t diff = (uint64_t)b - (uint64_t)a;
    size_t n = (size_t)(inclusive ? diff + 1 : diff);
    VelaVal lv = vela_list_new(n);
    VelaList *l = (VelaList *)lv.as.obj;
    int64_t i = a;
    for (size_t k = 0; k < n; k++) {
        l->items[l->len++] = vela_int(i);
        if (k + 1 < n) i++;
    }
    return lv;
}

/* --- List Operations (with Perceus FBIP in-place reuse when rc==1!) --- */
VelaVal vela_list_push_own_slow(VelaVal list, VelaVal elem) {
    VelaList *src = (VelaList *)list.as.obj;
    if (vela_is_unique(list.as.obj)) {
        if (src->len == src->cap) {
            if (src->cap > SIZE_MAX / (2 * sizeof(VelaVal))) {
                fprintf(stderr, "vela runtime: out of memory\n");
                abort();
            }
            src->cap = src->cap ? src->cap * 2 : 4;
            src->items = (VelaVal *)xrealloc(src->items, src->cap * sizeof(VelaVal));
        }
        src->items[src->len++] = vela_retain(elem);
        return list;
    }
    if (src->len > SIZE_MAX / (2 * sizeof(VelaVal))) {
        fprintf(stderr, "vela runtime: out of memory\n");
        abort();
    }
    size_t ncap = src->len < 4 ? 8 : src->len * 2;
    VelaVal nl = vela_list_new(ncap);
    VelaList *dst = (VelaList *)nl.as.obj;
    for (size_t i = 0; i < src->len; i++) dst->items[i] = vela_retain(src->items[i]);
    dst->items[src->len] = vela_retain(elem);
    dst->len = src->len + 1;
    vela_release(list);
    return nl;
}

VelaVal vela_list_push(VelaVal list, VelaVal elem) {
    VelaList *src = (VelaList *)list.as.obj;
    if (vela_is_unique(list.as.obj)) {
        if (src->len == src->cap) {
            if (src->cap > SIZE_MAX / (2 * sizeof(VelaVal))) {
                fprintf(stderr, "vela runtime: out of memory\n");
                abort();
            }
            src->cap = src->cap ? src->cap * 2 : 4;
            src->items = (VelaVal *)xrealloc(src->items, src->cap * sizeof(VelaVal));
        }
        src->items[src->len++] = vela_retain(elem);
        return vela_retain(list);
    }
    if (src->len > SIZE_MAX / (2 * sizeof(VelaVal))) {
        fprintf(stderr, "vela runtime: out of memory\n");
        abort();
    }
    size_t ncap = src->len < 4 ? 8 : src->len * 2;
    VelaVal nl = vela_list_new(ncap);
    VelaList *dst = (VelaList *)nl.as.obj;
    for (size_t i = 0; i < src->len; i++) dst->items[i] = vela_retain(src->items[i]);
    dst->items[src->len] = vela_retain(elem);
    dst->len = src->len + 1;
    return nl;
}

VelaVal vela_list_pop(VelaVal list) {
    VelaList *l = (VelaList *)list.as.obj;
    if (l->len == 0) return vela_ctor_new("Option.None", 0, NULL, NULL);
    VelaVal last = l->items[l->len - 1];
    return vela_ctor_new("Option.Some", 1, NULL, &last);
}

VelaVal vela_list_get_opt(VelaVal list, int64_t idx) {
    VelaList *l = (VelaList *)list.as.obj;
    if (idx < 0 || (size_t)idx >= l->len) return vela_ctor_new("Option.None", 0, NULL, NULL);
    return vela_ctor_new("Option.Some", 1, NULL, &l->items[idx]);
}

VelaVal vela_list_concat_own(VelaVal a, VelaVal b) {
    VelaList *la = (VelaList *)a.as.obj, *lb = (VelaList *)b.as.obj;
    if (vela_is_unique(a.as.obj)) {
        if (la->len > SIZE_MAX / sizeof(VelaVal) || lb->len > SIZE_MAX / sizeof(VelaVal) - la->len) {
            fprintf(stderr, "vela runtime: out of memory\n");
            abort();
        }
        size_t need = la->len + lb->len;
        if (need > la->cap) {
            size_t ncap = (la->cap && la->cap <= SIZE_MAX / (2 * sizeof(VelaVal))) ? la->cap * 2 : 4;
            while (ncap < need) {
                if (ncap > SIZE_MAX / (2 * sizeof(VelaVal))) {
                    ncap = need;
                    break;
                }
                ncap *= 2;
            }
            la->items = (VelaVal *)xrealloc(la->items, ncap * sizeof(VelaVal));
            la->cap = ncap;
        }
        size_t b_len = lb->len;
        for (size_t i = 0; i < b_len; i++) la->items[la->len++] = vela_retain(lb->items[i]);
        return a;
    }
    VelaVal out = vela_list_concat(a, b);
    vela_release(a);
    return out;
}

VelaVal vela_list_concat(VelaVal a, VelaVal b) {
    VelaList *la = (VelaList *)a.as.obj, *lb = (VelaList *)b.as.obj;
    if (la->len > SIZE_MAX / sizeof(VelaVal) || lb->len > SIZE_MAX / sizeof(VelaVal) - la->len) {
        fprintf(stderr, "vela runtime: out of memory\n");
        abort();
    }
    VelaVal out = vela_list_new(la->len + lb->len);
    VelaList *dst = (VelaList *)out.as.obj;
    for (size_t i = 0; i < la->len; i++) dst->items[dst->len++] = vela_retain(la->items[i]);
    for (size_t i = 0; i < lb->len; i++) dst->items[dst->len++] = vela_retain(lb->items[i]);
    return out;
}

VelaVal vela_list_slice(VelaVal list, int64_t a, int64_t b) {
    VelaList *l = (VelaList *)list.as.obj;
    if (a < 0) a = 0;
    if (b > (int64_t)l->len) b = (int64_t)l->len;
    if (a > b) return vela_list_new(4);
    size_t n = (size_t)(b - a);
    VelaVal out = vela_list_new(n);
    VelaList *dst = (VelaList *)out.as.obj;
    for (size_t i = 0; i < n; i++) dst->items[dst->len++] = vela_retain(l->items[a + i]);
    return out;
}

VelaVal vela_list_reverse(VelaVal list) {
    VelaList *l = (VelaList *)list.as.obj;
    VelaVal out = vela_list_new(l->len);
    VelaList *dst = (VelaList *)out.as.obj;
    for (size_t i = 0; i < l->len; i++) dst->items[dst->len++] = vela_retain(l->items[l->len - 1 - i]);
    return out;
}

VelaVal vela_list_join(VelaVal list, VelaVal sep) {
    VelaList *l = (VelaList *)list.as.obj;
    VelaStr *sp = (VelaStr *)sep.as.obj;
    StrBuf sb = {0};
    for (size_t i = 0; i < l->len; i++) {
        if (i > 0) sb_append(&sb, sp->data, sp->len);
        fmt_val(&sb, l->items[i], false);
    }
    VelaVal out = vela_str_from(sb.buf ? sb.buf : "", sb.len);
    free(sb.buf);
    return out;
}

VelaVal vela_list_contains(VelaVal list, VelaVal elem) {
    VelaList *l = (VelaList *)list.as.obj;
    for (size_t i = 0; i < l->len; i++) if (vela_eq(l->items[i], elem)) return vela_bool(true);
    return vela_bool(false);
}

VelaVal vela_list_map(VelaVal list, VelaVal fn) {
    VelaList *l = (VelaList *)list.as.obj;
    VelaVal out = vela_list_new(l->len);
    VelaList *dst = (VelaList *)out.as.obj;
    for (size_t i = 0; i < l->len; i++) {
        VelaVal arg = l->items[i];
        dst->items[dst->len++] = vela_call(fn, &arg, 1);
    }
    return out;
}

VelaVal vela_list_filter(VelaVal list, VelaVal fn) {
    VelaList *l = (VelaList *)list.as.obj;
    VelaVal out = vela_list_new(l->len);
    VelaList *dst = (VelaList *)out.as.obj;
    for (size_t i = 0; i < l->len; i++) {
        VelaVal arg = l->items[i];
        VelaVal keep = vela_call(fn, &arg, 1);
        if (keep.as.b) dst->items[dst->len++] = vela_retain(arg);
        vela_release(keep);
    }
    return out;
}

VelaVal vela_list_fold(VelaVal list, VelaVal init, VelaVal fn) {
    VelaList *l = (VelaList *)list.as.obj;
    VelaVal acc = vela_retain(init);
    for (size_t i = 0; i < l->len; i++) {
        VelaVal args[2] = {acc, l->items[i]};
        VelaVal next = vela_call(fn, args, 2);
        vela_release(acc);
        acc = next;
    }
    return acc;
}

VelaVal vela_list_sum(VelaVal list) {
    VelaList *l = (VelaList *)list.as.obj;
    int64_t total = 0;
    for (size_t i = 0; i < l->len; i++) total += l->items[i].as.i;
    return vela_int(total);
}

/* --- Map Operations (O(1) open-addressed hash table + insertion order + FBIP reuse!) --- */
static inline bool map_key_eq(VelaVal a, VelaVal b) {
    if (a.kind == VELA_INT) return b.kind == VELA_INT && a.as.i == b.as.i;
    return vela_eq(a, b);
}

static uint64_t vela_hash(VelaVal v) {
    switch (v.kind) {
    case VELA_UNIT:
        return 0x9e3779b97f4a7c15ULL;
    case VELA_INT:
        return mix64((uint64_t)v.as.i ^ 0x517cc1b727220a95ULL);
    case VELA_BOOL:
        return mix64((uint64_t)(v.as.b ? 1 : 0) ^ 0x2545f4914f6cdd1dULL);
    case VELA_FLOAT: {
        double d = v.as.f == 0.0 ? 0.0 : v.as.f;
        uint64_t bits;
        memcpy(&bits, &d, sizeof(bits));
        return mix64(bits ^ 0xd6e8feb86659fd93ULL);
    }
    case VELA_CHAR:
        return mix64((uint64_t)(uint32_t)v.as.ch ^ 0xa0761d6478bd642fULL);
    default:
        break;
    }
    uint64_t h = 14695981039346656037ULL;
    uint8_t k = (uint8_t)v.kind;
    h = fnv1a_bytes(h, &k, 1);
    switch (v.kind) {
    case VELA_STR: {
        VelaStr *s = (VelaStr *)v.as.obj;
        return fnv1a_bytes(h, s->data, s->len);
    }
    case VELA_CTOR: {
        VelaCtor *c = (VelaCtor *)v.as.obj;
        h = fnv1a_bytes(h, &c->tag_hash, sizeof(c->tag_hash));
        for (size_t i = 0; i < c->arity; i++) {
            uint64_t fh = vela_hash(c->fields[i]);
            h = fnv1a_bytes(h, &fh, sizeof(fh));
        }
        return h;
    }
    case VELA_TUPLE: {
        VelaTuple *t = (VelaTuple *)v.as.obj;
        for (size_t i = 0; i < t->len; i++) {
            uint64_t eh = vela_hash(t->items[i]);
            h = fnv1a_bytes(h, &eh, sizeof(eh));
        }
        return h;
    }
    case VELA_LIST: {
        VelaList *l = (VelaList *)v.as.obj;
        for (size_t i = 0; i < l->len; i++) {
            uint64_t eh = vela_hash(l->items[i]);
            h = fnv1a_bytes(h, &eh, sizeof(eh));
        }
        return h;
    }
    default:
        return fnv1a_bytes(h, &v.as.obj, sizeof(v.as.obj));
    }
}

static void map_rehash(VelaMap *m, size_t new_bcap) {
    new_bcap = next_pow2(new_bcap);
    if (new_bcap >= (size_t)INT32_MAX) {
        fprintf(stderr, "vela runtime: map capacity exceeds int32_t limit\n");
        abort();
    }
    int32_t *nb = (int32_t *)calloc(new_bcap, sizeof(int32_t));
    if (!nb) {
        fprintf(stderr, "vela runtime: out of memory\n");
        abort();
    }
    /* Compact dead entries so insert/remove churn cannot grow entries[] forever. */
    size_t write = 0;
    for (size_t i = 0; i < m->entry_len; i++) {
        if (!m->entries[i].alive) continue;
        if (write != i) m->entries[write] = m->entries[i];
        write++;
    }
    m->entry_len = write;
    if (m->entry_len >= (size_t)INT32_MAX) {
        free(nb);
        fprintf(stderr, "vela runtime: map capacity exceeds int32_t limit\n");
        abort();
    }
    size_t mask = new_bcap - 1;
    size_t used = 0;
    for (size_t i = 0; i < m->entry_len; i++) {
        size_t pos = (size_t)(m->entries[i].hash & mask);
        while (nb[pos] != 0) pos = (pos + 1) & mask;
        nb[pos] = (int32_t)(i + 1);
        used++;
    }
    free(m->buckets);
    m->buckets = nb;
    m->bucket_cap = new_bcap;
    m->bucket_used = used;
}

static int64_t map_find_entry(const VelaMap *m, VelaVal key, uint64_t h) {
    if (!m->buckets || m->bucket_cap == 0) return -1;
    size_t mask = m->bucket_cap - 1;
    size_t pos = (size_t)(h & mask);
    for (size_t step = 0; step < m->bucket_cap; step++) {
        int32_t slot = m->buckets[pos];
        if (slot == 0) return -1;
        if (slot > 0) {
            size_t idx = (size_t)(slot - 1);
            const VelaMapEntry *e = &m->entries[idx];
            if (e->alive && e->hash == h) {
                if (key.kind == VELA_INT) {
                    if (e->key.kind == VELA_INT && e->key.as.i == key.as.i) {
                        return (int64_t)idx;
                    }
                } else if (vela_eq(e->key, key)) {
                    return (int64_t)idx;
                }
            }
        }
        pos = (pos + 1) & mask;
    }
    return -1;
}

static void map_put_inplace(VelaMap *m, VelaVal key, VelaVal val, uint64_t h) {
    int64_t existing = map_find_entry(m, key, h);
    if (existing >= 0) {
        VelaVal nv = vela_retain(val);
        vela_release(m->entries[existing].val);
        m->entries[existing].val = nv;
        return;
    }
    if ((m->bucket_used + 1) * 10 >= m->bucket_cap * 6) {
        if (m->len * 10 < m->bucket_cap * 3) {
            map_rehash(m, m->bucket_cap);
        } else {
            if (m->bucket_cap > SIZE_MAX / 2) {
                fprintf(stderr, "vela runtime: map capacity exceeds int32_t limit\n");
                abort();
            }
            map_rehash(m, m->bucket_cap * 2);
        }
    }
    if (m->entry_len == m->cap) {
        if (m->len * 2 < m->cap) {
            map_rehash(m, m->bucket_cap);
        } else {
            if (m->cap > SIZE_MAX / 2) {
                fprintf(stderr, "vela runtime: map capacity exceeds int32_t limit\n");
                abort();
            }
            size_t ncap = m->cap ? m->cap * 2 : 8;
            if (ncap >= (size_t)INT32_MAX || ncap > SIZE_MAX / sizeof(VelaMapEntry)) {
                fprintf(stderr, "vela runtime: map capacity exceeds int32_t limit\n");
                abort();
            }
            m->cap = ncap;
            m->entries = (VelaMapEntry *)xrealloc(m->entries, m->cap * sizeof(VelaMapEntry));
        }
    }
    if (m->entry_len >= (size_t)INT32_MAX - 1) {
        fprintf(stderr, "vela runtime: map capacity exceeds int32_t limit\n");
        abort();
    }
    size_t idx = m->entry_len++;
    m->entries[idx].key = vela_retain(key);
    m->entries[idx].val = vela_retain(val);
    m->entries[idx].hash = h;
    m->entries[idx].alive = true;
    m->len++;
    size_t mask = m->bucket_cap - 1;
    size_t pos = (size_t)(h & mask);
    while (m->buckets[pos] > 0) pos = (pos + 1) & mask;
    if (m->buckets[pos] == 0) m->bucket_used++;
    m->buckets[pos] = (int32_t)(idx + 1);
}

static VelaVal map_insert_copy(const VelaMap *src, VelaVal key, VelaVal val, uint64_t h) {
    if (src->len >= (size_t)INT32_MAX - 1) {
        fprintf(stderr, "vela runtime: map capacity exceeds int32_t limit\n");
        abort();
    }
    VelaVal nm = vela_map_new(src->len + 1 < 8 ? 8 : src->len + 1);
    VelaMap *dst = (VelaMap *)nm.as.obj;
    for (size_t i = 0; i < src->entry_len; i++) {
        if (src->entries[i].alive) {
            map_put_inplace(dst, src->entries[i].key, src->entries[i].val, src->entries[i].hash);
        }
    }
    map_put_inplace(dst, key, val, h);
    return nm;
}

VelaVal vela_map_insert(VelaVal map, VelaVal key, VelaVal val) {
    VelaMap *src = (VelaMap *)map.as.obj;
    uint64_t h = vela_hash(key);
    if (vela_is_unique(map.as.obj)) {
        map_put_inplace(src, key, val, h);
        return vela_retain(map);
    }
    return map_insert_copy(src, key, val, h);
}

VelaVal vela_map_insert_own(VelaVal map, VelaVal key, VelaVal val) {
    VelaMap *src = (VelaMap *)map.as.obj;
    uint64_t h = vela_hash(key);
    if (vela_is_unique(map.as.obj)) {
        map_put_inplace(src, key, val, h);
        return map;
    }
    VelaVal nm = map_insert_copy(src, key, val, h);
    vela_release(map);
    return nm;
}

VelaVal vela_map_get(VelaVal map, VelaVal key) {
    VelaMap *m = (VelaMap *)map.as.obj;
    int64_t idx = map_find_entry(m, key, vela_hash(key));
    if (idx >= 0) {
        return vela_ctor_new("Option.Some", 1, NULL, &m->entries[idx].val);
    }
    return vela_ctor_new("Option.None", 0, NULL, NULL);
}

static void map_remove_inplace(VelaMap *src, VelaVal key, uint64_t h) {
    int64_t idx = map_find_entry(src, key, h);
    if (idx >= 0) {
        VelaVal old_k = src->entries[idx].key;
        VelaVal old_v = src->entries[idx].val;
        src->entries[idx].alive = false;
        src->len--;
        size_t mask = src->bucket_cap - 1;
        size_t pos = (size_t)(h & mask);
        for (size_t step = 0; step < src->bucket_cap; step++) {
            if (src->buckets[pos] == (int32_t)(idx + 1)) {
                src->buckets[pos] = -1;
                break;
            }
            pos = (pos + 1) & mask;
        }
        vela_release(old_k);
        vela_release(old_v);
    }
}

static VelaVal map_remove_copy(const VelaMap *src, VelaVal key, uint64_t h) {
    VelaVal nm = vela_map_new(src->len > 0 ? src->len : 8);
    VelaMap *dst = (VelaMap *)nm.as.obj;
    for (size_t i = 0; i < src->entry_len; i++) {
        if (src->entries[i].alive && !(src->entries[i].hash == h && map_key_eq(src->entries[i].key, key))) {
            map_put_inplace(dst, src->entries[i].key, src->entries[i].val, src->entries[i].hash);
        }
    }
    return nm;
}

VelaVal vela_map_remove(VelaVal map, VelaVal key) {
    VelaMap *src = (VelaMap *)map.as.obj;
    uint64_t h = vela_hash(key);
    if (vela_is_unique(map.as.obj)) {
        map_remove_inplace(src, key, h);
        return vela_retain(map);
    }
    return map_remove_copy(src, key, h);
}

VelaVal vela_map_remove_own(VelaVal map, VelaVal key) {
    VelaMap *src = (VelaMap *)map.as.obj;
    uint64_t h = vela_hash(key);
    if (vela_is_unique(map.as.obj)) {
        map_remove_inplace(src, key, h);
        return map;
    }
    VelaVal nm = map_remove_copy(src, key, h);
    vela_release(map);
    return nm;
}

VelaVal vela_map_contains(VelaVal map, VelaVal key) {
    VelaMap *m = (VelaMap *)map.as.obj;
    return vela_bool(map_find_entry(m, key, vela_hash(key)) >= 0);
}

VelaVal vela_map_keys(VelaVal map) {
    VelaMap *m = (VelaMap *)map.as.obj;
    VelaVal out = vela_list_new(m->len);
    VelaList *l = (VelaList *)out.as.obj;
    for (size_t i = 0; i < m->entry_len; i++) {
        if (m->entries[i].alive) l->items[l->len++] = vela_retain(m->entries[i].key);
    }
    return out;
}

VelaVal vela_map_values(VelaVal map) {
    VelaMap *m = (VelaMap *)map.as.obj;
    VelaVal out = vela_list_new(m->len);
    VelaList *l = (VelaList *)out.as.obj;
    for (size_t i = 0; i < m->entry_len; i++) {
        if (m->entries[i].alive) l->items[l->len++] = vela_retain(m->entries[i].val);
    }
    return out;
}

/* --- String Operations --- */
VelaVal vela_str_char_at(VelaVal s, int64_t idx) {
    VelaStr *o = (VelaStr *)s.as.obj;
    if (idx < 0 || (size_t)idx >= o->len) return vela_str_lit("");
    return vela_str_from(o->data + idx, 1);
}
VelaVal vela_str_byte_at(VelaVal s, int64_t idx) {
    VelaStr *o = (VelaStr *)s.as.obj;
    if (idx < 0 || (size_t)idx >= o->len) return vela_int(-1);
    return vela_int((unsigned char)o->data[idx]);
}
VelaVal vela_str_slice(VelaVal s, int64_t a, int64_t b) {
    VelaStr *o = (VelaStr *)s.as.obj;
    if (a < 0) a = 0;
    if (b > (int64_t)o->len) b = (int64_t)o->len;
    if (a > b) return vela_str_lit("");
    return vela_str_from(o->data + a, (size_t)(b - a));
}
VelaVal vela_str_split(VelaVal s, VelaVal sep) {
    VelaStr *o = (VelaStr *)s.as.obj, *sp = (VelaStr *)sep.as.obj;
    if (sp->len == 0) {
        return vela_str_chars(s);
    }
    VelaVal out = vela_list_new(8);
    const char *p = o->data;
    const char *end = o->data + o->len;
    while (p <= end) {
        const char *hit = mem_find(p, (size_t)(end - p), sp->data, sp->len);
        if (!hit) {
            VelaVal part = vela_str_from(p, (size_t)(end - p));
            out = vela_list_push_own(out, part);
            vela_release(part);
            break;
        }
        VelaVal part = vela_str_from(p, (size_t)(hit - p));
        out = vela_list_push_own(out, part);
        vela_release(part);
        p = hit + sp->len;
    }
    return out;
}
VelaVal vela_str_trim(VelaVal s) {
    VelaStr *o = (VelaStr *)s.as.obj;
    size_t a = 0, b = o->len;
    while (a < b && isspace((unsigned char)o->data[a])) a++;
    while (b > a && isspace((unsigned char)o->data[b - 1])) b--;
    return vela_str_from(o->data + a, b - a);
}
VelaVal vela_str_lower(VelaVal s) {
    VelaStr *o = (VelaStr *)s.as.obj;
    VelaVal out = vela_str_from(o->data, o->len);
    VelaStr *dst = (VelaStr *)out.as.obj;
    for (size_t i = 0; i < dst->len; i++) dst->data[i] = (char)tolower((unsigned char)dst->data[i]);
    return out;
}
VelaVal vela_str_upper(VelaVal s) {
    VelaStr *o = (VelaStr *)s.as.obj;
    VelaVal out = vela_str_from(o->data, o->len);
    VelaStr *dst = (VelaStr *)out.as.obj;
    for (size_t i = 0; i < dst->len; i++) dst->data[i] = (char)toupper((unsigned char)dst->data[i]);
    return out;
}
VelaVal vela_str_starts_with(VelaVal s, VelaVal p) {
    VelaStr *a = (VelaStr *)s.as.obj, *b = (VelaStr *)p.as.obj;
    return vela_bool(a->len >= b->len && memcmp(a->data, b->data, b->len) == 0);
}
VelaVal vela_str_ends_with(VelaVal s, VelaVal p) {
    VelaStr *a = (VelaStr *)s.as.obj, *b = (VelaStr *)p.as.obj;
    return vela_bool(a->len >= b->len && memcmp(a->data + a->len - b->len, b->data, b->len) == 0);
}
VelaVal vela_str_contains(VelaVal s, VelaVal sub) {
    VelaStr *a = (VelaStr *)s.as.obj, *b = (VelaStr *)sub.as.obj;
    return vela_bool(mem_find(a->data, a->len, b->data, b->len) != NULL);
}
VelaVal vela_str_replace(VelaVal s, VelaVal old_s, VelaVal new_s) {
    VelaStr *src = (VelaStr *)s.as.obj, *o = (VelaStr *)old_s.as.obj, *n = (VelaStr *)new_s.as.obj;
    if (o->len == 0) return vela_retain(s);
    StrBuf sb = {0};
    const char *p = src->data;
    const char *end = src->data + src->len;
    while (p <= end) {
        const char *hit = mem_find(p, (size_t)(end - p), o->data, o->len);
        if (!hit) { sb_append(&sb, p, (size_t)(end - p)); break; }
        sb_append(&sb, p, (size_t)(hit - p));
        sb_append(&sb, n->data, n->len);
        p = hit + o->len;
    }
    VelaVal out = vela_str_from(sb.buf ? sb.buf : "", sb.len);
    free(sb.buf);
    return out;
}
VelaVal vela_str_chars(VelaVal s) {
    VelaStr *o = (VelaStr *)s.as.obj;
    VelaVal out = vela_list_new(o->len);
    VelaList *l = (VelaList *)out.as.obj;
    size_t i = 0;
    while (i < o->len) {
        size_t consumed = 0;
        (void)utf8_decode_one(o->data + i, o->len - i, &consumed);
        if (consumed == 0) break;
        l->items[l->len++] = vela_str_from(o->data + i, consumed);
        i += consumed;
    }
    return out;
}

/* --- General Introspection / Access --- */
VelaVal vela_len(VelaVal v) {
    if (v.kind == VELA_STR) return vela_int((int64_t)((VelaStr *)v.as.obj)->len);
    if (v.kind == VELA_LIST) return vela_int((int64_t)((VelaList *)v.as.obj)->len);
    if (v.kind == VELA_MAP) return vela_int((int64_t)((VelaMap *)v.as.obj)->len);
    vela_panic("len() unsupported on this type");
    return vela_int(0);
}

VelaVal vela_index(VelaVal obj, VelaVal idx) {
    if (obj.kind == VELA_LIST) {
        VelaList *l = (VelaList *)obj.as.obj;
        if (idx.as.i < 0 || (size_t)idx.as.i >= l->len) vela_panic("list index out of bounds");
        return vela_retain(l->items[idx.as.i]);
    }
    if (obj.kind == VELA_STR) {
        return vela_str_char_at(obj, idx.as.i);
    }
    if (obj.kind == VELA_MAP) {
        return vela_map_get(obj, idx);
    }
    vela_panic("cannot index value");
    return vela_unit();
}

VelaVal vela_get_field(VelaVal obj, const char *name) {
    if (obj.kind == VELA_CTOR) {
        VelaCtor *c = (VelaCtor *)obj.as.obj;
        for (size_t i = 0; i < c->arity; i++) {
            if (c->field_names && c->field_names[i] && strcmp(c->field_names[i], name) == 0) {
                return vela_retain(c->fields[i]);
            }
        }
        if (c->arity == 1 && strcmp(name, "value") == 0) return vela_retain(c->fields[0]);
    }
    if (obj.kind == VELA_TUPLE && name[0] >= '0' && name[0] <= '9' && name[1] == '\0') {
        size_t idx = (size_t)(name[0] - '0');
        VelaTuple *t = (VelaTuple *)obj.as.obj;
        if (idx < t->len) return vela_retain(t->items[idx]);
    }
    vela_panic("unknown field access");
    return vela_unit();
}

VelaVal vela_extract(VelaVal obj, size_t idx) {
    if (obj.kind == VELA_CTOR) return vela_retain(((VelaCtor *)obj.as.obj)->fields[idx]);
    if (obj.kind == VELA_TUPLE) return vela_retain(((VelaTuple *)obj.as.obj)->items[idx]);
    if (obj.kind == VELA_LIST) return vela_retain(((VelaList *)obj.as.obj)->items[idx]);
    vela_panic("cannot destructure value");
    return vela_unit();
}

VelaVal vela_list_tail(VelaVal list, size_t start) {
    VelaList *l = (VelaList *)list.as.obj;
    return vela_list_slice(list, (int64_t)start, (int64_t)l->len);
}

bool vela_match_tag(VelaVal obj, const char *tag) {
    if (obj.kind != VELA_CTOR) return false;
    VelaCtor *c = (VelaCtor *)obj.as.obj;
    if (strcmp(c->tag, tag) == 0) return true;
    const char *cdot = strchr(c->tag, '.');
    const char *csuf = cdot ? cdot + 1 : c->tag;
    const char *tdot = strchr(tag, '.');
    const char *tsuf = tdot ? tdot + 1 : tag;
    return strcmp(csuf, tsuf) == 0;
}

static const char *skip_ascii_ws(const char *s) {
    while (*s && isspace((unsigned char)*s)) s++;
    return s;
}

VelaVal vela_parse_int(VelaVal s) {
    VelaStr *o = (VelaStr *)s.as.obj;
    const char *start = skip_ascii_ws(o->data);
    if (*start == '\0' || strlen(o->data) != o->len) {
        VelaVal err = vela_str_lit("invalid integer");
        VelaVal r = vela_ctor_new("Result.Err", 1, NULL, &err);
        vela_release(err);
        return r;
    }
    errno = 0;
    char *end = NULL;
    long long v = strtoll(start, &end, 10);
    if (end == start || errno == ERANGE || *skip_ascii_ws(end) != '\0') {
        VelaVal err = vela_str_lit("invalid integer");
        VelaVal r = vela_ctor_new("Result.Err", 1, NULL, &err);
        vela_release(err);
        return r;
    }
    return vela_ctor_new("Result.Ok", 1, NULL, &(VelaVal){.kind = VELA_INT, .as.i = (int64_t)v});
}

VelaVal vela_parse_float(VelaVal s) {
    VelaStr *o = (VelaStr *)s.as.obj;
    const char *start = skip_ascii_ws(o->data);
    if (*start == '\0' || strlen(o->data) != o->len) {
        VelaVal err = vela_str_lit("invalid float");
        VelaVal r = vela_ctor_new("Result.Err", 1, NULL, &err);
        vela_release(err);
        return r;
    }
    errno = 0;
    char *end = NULL;
    double v = strtod(start, &end);
    if (end == start || errno == ERANGE || *skip_ascii_ws(end) != '\0') {
        VelaVal err = vela_str_lit("invalid float");
        VelaVal r = vela_ctor_new("Result.Err", 1, NULL, &err);
        vela_release(err);
        return r;
    }
    return vela_ctor_new("Result.Ok", 1, NULL, &(VelaVal){.kind = VELA_FLOAT, .as.f = v});
}

VelaVal vela_char_code(VelaVal s) {
    VelaStr *o = (VelaStr *)s.as.obj;
    if (o->len == 0) return vela_int(0);
    size_t consumed = 0;
    return vela_int((int64_t)utf8_decode_one(o->data, o->len, &consumed));
}

VelaVal vela_from_char_code(VelaVal code) {
    char utf8[4];
    int64_t cp = code.as.i;
    uint32_t ucp = (cp < 0 || cp > 0x10FFFF) ? 0xFFFDu : (uint32_t)cp;
    size_t n = utf8_encode_one(ucp, utf8);
    return vela_str_from(utf8, n);
}

VelaVal vela_print(VelaVal v) {
    VelaVal s = vela_to_string(v);
    fputs(((VelaStr *)s.as.obj)->data, stdout);
    vela_release(s);
    return vela_unit();
}

VelaVal vela_println(VelaVal v) {
    VelaVal s = vela_to_string(v);
    puts(((VelaStr *)s.as.obj)->data);
    vela_release(s);
    return vela_unit();
}

VelaVal vela_call(VelaVal fn, VelaVal *args, int argc) {
    if (fn.kind != VELA_CLOSURE || !fn.as.obj) vela_panic("attempt to call non-function");
    VelaClosure *cl = (VelaClosure *)fn.as.obj;
    return cl->fn(cl, args, argc);
}

static VelaVal vela_perform_ambient(const char *op_name, VelaVal *args, int argc);

/* --- Effects (evidence-passing tail-resumptive + setjmp/longjmp abort + ambient roots) --- */
VelaVal vela_perform_id(uint32_t op_id, const char *op_name, VelaVal *args, int argc) {
    for (VelaEvFrame *f = vela_ev_top; f != NULL; f = f->prev) {
        for (int i = 0; i < f->num_ops; i++) {
            bool hit = (op_id != 0 && f->op_ids[i] != 0)
                ? (f->op_ids[i] == op_id)
                : (strcmp(f->op_names[i], op_name) == 0);
            if (hit) {
                VelaClosure *arm = f->arms[i];
                VelaEvFrame *saved = vela_ev_top;
                vela_ev_top = f->prev;
                VelaVal res = arm->fn(arm, args, argc);
                vela_ev_top = saved;
                if (f->is_abort[i]) {
                    f->abort_val = res;
                    longjmp(f->abort_jmp, 1);
                }
                return res;
            }
        }
    }
    return vela_perform_ambient(op_name, args, argc);
}

VelaVal vela_perform(const char *op_name, VelaVal *args, int argc) {
    return vela_perform_id(0, op_name, args, argc);
}

static VelaVal vela_perform_ambient(const char *op_name, VelaVal *args, int argc) {
    (void)argc;
    /* Ambient root handlers */
    if (strcmp(op_name, "IO.print") == 0) return vela_print(args[0]);
    if (strcmp(op_name, "IO.println") == 0) return vela_println(args[0]);
    if (strcmp(op_name, "IO.read_line") == 0) {
        char buf[4096];
        if (!fgets(buf, sizeof(buf), stdin)) return vela_str_lit("");
        size_t n = strlen(buf);
        while (n > 0 && (buf[n - 1] == '\n' || buf[n - 1] == '\r')) n--;
        return vela_str_from(buf, n);
    }
    if (strcmp(op_name, "Fs.read_text") == 0) {
        const char *path = ((VelaStr *)args[0].as.obj)->data;
        FILE *fp = fopen(path, "rb");
        if (!fp) {
            VelaVal e = vela_str_lit("cannot open file");
            VelaVal r = vela_ctor_new("Result.Err", 1, NULL, &e);
            vela_release(e);
            return r;
        }
        StrBuf sb = {0};
        char chunk[4096];
        size_t nread;
        while ((nread = fread(chunk, 1, sizeof(chunk), fp)) > 0) {
            sb_append(&sb, chunk, nread);
        }
        int had_err = ferror(fp);
        fclose(fp);
        if (had_err) {
            free(sb.buf);
            VelaVal e = vela_str_lit("error reading file");
            VelaVal r = vela_ctor_new("Result.Err", 1, NULL, &e);
            vela_release(e);
            return r;
        }
        VelaVal s = vela_str_from(sb.buf ? sb.buf : "", sb.len);
        free(sb.buf);
        VelaVal r = vela_ctor_new("Result.Ok", 1, NULL, &s);
        vela_release(s);
        return r;
    }
    if (strcmp(op_name, "Fs.write_text") == 0) {
        const char *path = ((VelaStr *)args[0].as.obj)->data;
        VelaStr *data = (VelaStr *)args[1].as.obj;
        FILE *fp = fopen(path, "wb");
        if (!fp) {
            VelaVal e = vela_str_lit("cannot write file");
            VelaVal r = vela_ctor_new("Result.Err", 1, NULL, &e);
            vela_release(e);
            return r;
        }
        size_t written = data->len > 0 ? fwrite(data->data, 1, data->len, fp) : 0;
        int werr = (written != data->len) || ferror(fp);
        if (fclose(fp) != 0 || werr) {
            VelaVal e = vela_str_lit("error writing file");
            VelaVal r = vela_ctor_new("Result.Err", 1, NULL, &e);
            vela_release(e);
            return r;
        }
        VelaVal u = vela_unit();
        return vela_ctor_new("Result.Ok", 1, NULL, &u);
    }
    if (strcmp(op_name, "Fs.exists") == 0) {
        struct stat st;
        return vela_bool(stat(((VelaStr *)args[0].as.obj)->data, &st) == 0);
    }
    if (strcmp(op_name, "Clock.now_ms") == 0) {
        struct timespec ts;
        clock_gettime(CLOCK_REALTIME, &ts);
        return vela_int((int64_t)ts.tv_sec * 1000 + ts.tv_nsec / 1000000);
    }
    if (strcmp(op_name, "Clock.sleep_ms") == 0) {
        int64_t ms = args[0].as.i;
        if (ms <= 0) return vela_unit();
        struct timespec ts = { ms / 1000, (ms % 1000) * 1000000L };
        nanosleep(&ts, NULL);
        return vela_unit();
    }
    if (strcmp(op_name, "Rand.int") == 0) {
        return vela_int(vela_rand_int(args[0].as.i));
    }
    if (strcmp(op_name, "Env.get") == 0) {
        const char *val = getenv(((VelaStr *)args[0].as.obj)->data);
        if (!val) return vela_ctor_new("Option.None", 0, NULL, NULL);
        VelaVal s = vela_str_lit(val);
        VelaVal r = vela_ctor_new("Option.Some", 1, NULL, &s);
        vela_release(s);
        return r;
    }
    if (strcmp(op_name, "Env.args") == 0) {
        VelaVal l = vela_list_new(vela_g_argc > 1 ? (size_t)(vela_g_argc - 1) : 4);
        VelaList *lp = (VelaList *)l.as.obj;
        for (int i = 1; i < vela_g_argc; i++) lp->items[lp->len++] = vela_str_lit(vela_g_argv[i]);
        return l;
    }
    fprintf(stderr, "panic: unhandled effect operation '%s'\n", op_name);
    exit(1);
}

/* --- Structured Concurrency (pthreads) --- */
static void *task_trampoline(void *arg) {
    VelaTask *t = (VelaTask *)arg;
    t->result = t->cl->fn(t->cl, NULL, 0);
    return NULL;
}

VelaVal vela_scope_new(void) {
    VelaScope *sc = (VelaScope *)xmalloc(sizeof(VelaScope));
    obj_init(&sc->hdr, VELA_SCOPE);
    sc->len = 0;
    sc->cap = 8;
    sc->tasks = (VelaTask **)xmalloc(sc->cap * sizeof(VelaTask *));
    return (VelaVal){.kind = VELA_SCOPE, .as.obj = &sc->hdr};
}

VelaVal vela_scope_spawn(VelaVal scope, VelaVal closure) {
    vela_mark_shared(closure);
    VelaScope *sc = (VelaScope *)scope.as.obj;
    VelaTask *t = (VelaTask *)xmalloc(sizeof(VelaTask));
    obj_init(&t->hdr, VELA_TASK);
    __atomic_store_n(&t->hdr.shared, 1, __ATOMIC_RELEASE);
    t->cl = (VelaClosure *)vela_retain(closure).as.obj;
    t->result = vela_unit();
    t->joined = false;
    pthread_mutex_init(&t->join_mu, NULL);
    int rc = pthread_create(&t->tid, NULL, task_trampoline, t);
    if (rc != 0) {
        pthread_mutex_destroy(&t->join_mu);
        vela_release((VelaVal){.kind = VELA_CLOSURE, .as.obj = &t->cl->hdr});
        free(t);
#ifdef VELA_TRACK_ALLOCS
        __atomic_sub_fetch(&vela_live_count, 1, __ATOMIC_RELAXED);
#endif
        vela_panic("failed to spawn thread");
    }
    if (sc->len == sc->cap) {
        sc->cap *= 2;
        sc->tasks = (VelaTask **)xrealloc(sc->tasks, sc->cap * sizeof(VelaTask *));
    }
    sc->tasks[sc->len++] = t;
    return vela_retain((VelaVal){.kind = VELA_TASK, .as.obj = &t->hdr});
}

VelaVal vela_task_join(VelaVal task) {
    VelaTask *t = (VelaTask *)task.as.obj;
    pthread_mutex_lock(&t->join_mu);
    if (!t->joined) {
        pthread_join(t->tid, NULL);
        t->joined = true;
    }
    VelaVal out = vela_retain(t->result);
    pthread_mutex_unlock(&t->join_mu);
    return out;
}

void vela_scope_wait(VelaVal scope) {
    VelaScope *sc = (VelaScope *)scope.as.obj;
    for (size_t i = 0; i < sc->len; i++) {
        VelaTask *t = sc->tasks[i];
        pthread_mutex_lock(&t->join_mu);
        if (!t->joined) {
            pthread_join(t->tid, NULL);
            t->joined = true;
        }
        pthread_mutex_unlock(&t->join_mu);
    }
    vela_release(scope);
}

VelaVal vela_chan_new(size_t cap) {
    VelaChan *ch = (VelaChan *)xmalloc(sizeof(VelaChan));
    obj_init(&ch->hdr, VELA_CHAN);
    __atomic_store_n(&ch->hdr.shared, 1, __ATOMIC_RELEASE);
    ch->cap = cap > 0 ? cap : 64;
    ch->buf = (VelaVal *)xmalloc(ch->cap * sizeof(VelaVal));
    ch->head = ch->tail = ch->count = 0;
    ch->closed = false;
    pthread_mutex_init(&ch->mu, NULL);
    pthread_cond_init(&ch->not_empty, NULL);
    pthread_cond_init(&ch->not_full, NULL);
    return (VelaVal){.kind = VELA_CHAN, .as.obj = &ch->hdr};
}

VelaVal vela_chan_send(VelaVal cv, VelaVal val) {
    vela_mark_shared(val);
    VelaChan *ch = (VelaChan *)cv.as.obj;
    pthread_mutex_lock(&ch->mu);
    while (ch->count == ch->cap && !ch->closed) pthread_cond_wait(&ch->not_full, &ch->mu);
    if (ch->closed) {
        pthread_mutex_unlock(&ch->mu);
        vela_panic("send on closed channel");
    }
    ch->buf[ch->tail] = vela_retain(val);
    ch->tail = (ch->tail + 1) % ch->cap;
    ch->count++;
    pthread_cond_signal(&ch->not_empty);
    pthread_mutex_unlock(&ch->mu);
    return vela_unit();
}

VelaVal vela_chan_recv(VelaVal cv) {
    VelaChan *ch = (VelaChan *)cv.as.obj;
    pthread_mutex_lock(&ch->mu);
    while (ch->count == 0 && !ch->closed) pthread_cond_wait(&ch->not_empty, &ch->mu);
    if (ch->count == 0) {
        pthread_mutex_unlock(&ch->mu);
        return vela_ctor_new("Option.None", 0, NULL, NULL);
    }
    VelaVal out = ch->buf[ch->head];
    ch->head = (ch->head + 1) % ch->cap;
    ch->count--;
    pthread_cond_signal(&ch->not_full);
    pthread_mutex_unlock(&ch->mu);
    VelaVal r = vela_ctor_new("Option.Some", 1, NULL, &out);
    vela_release(out);
    return r;
}

VelaVal vela_chan_try_recv(VelaVal cv) {
    VelaChan *ch = (VelaChan *)cv.as.obj;
    pthread_mutex_lock(&ch->mu);
    if (ch->count == 0) {
        pthread_mutex_unlock(&ch->mu);
        return vela_ctor_new("Option.None", 0, NULL, NULL);
    }
    VelaVal out = ch->buf[ch->head];
    ch->head = (ch->head + 1) % ch->cap;
    ch->count--;
    pthread_cond_signal(&ch->not_full);
    pthread_mutex_unlock(&ch->mu);
    VelaVal r = vela_ctor_new("Option.Some", 1, NULL, &out);
    vela_release(out);
    return r;
}

void vela_chan_close(VelaVal cv) {
    VelaChan *ch = (VelaChan *)cv.as.obj;
    pthread_mutex_lock(&ch->mu);
    ch->closed = true;
    pthread_cond_broadcast(&ch->not_empty);
    pthread_cond_broadcast(&ch->not_full);
    pthread_mutex_unlock(&ch->mu);
}
