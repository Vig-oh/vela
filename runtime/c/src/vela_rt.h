#ifndef VELA_RT_H
#define VELA_RT_H

#define _POSIX_C_SOURCE 200809L
#include <stdint.h>
#include <stddef.h>
#include <stdbool.h>
#include <setjmp.h>
#include <pthread.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef enum {
    VELA_UNIT = 0,
    VELA_INT,
    VELA_FLOAT,
    VELA_BOOL,
    VELA_CHAR,
    VELA_STR,
    VELA_LIST,
    VELA_MAP,
    VELA_CTOR,
    VELA_TUPLE,
    VELA_CLOSURE,
    VELA_SCOPE,
    VELA_TASK,
    VELA_CHAN,
    VELA_BOX
} VelaKind;

typedef struct VelaObj VelaObj;
typedef struct VelaStr VelaStr;
typedef struct VelaList VelaList;
typedef struct VelaMap VelaMap;
typedef struct VelaCtor VelaCtor;
typedef struct VelaTuple VelaTuple;
typedef struct VelaClosure VelaClosure;
typedef struct VelaScope VelaScope;
typedef struct VelaTask VelaTask;
typedef struct VelaChan VelaChan;
typedef struct VelaBox VelaBox;

typedef struct {
    VelaKind kind;
    union {
        int64_t  i;
        double   f;
        int64_t  b;
        int32_t  ch;
        VelaObj *obj;
    } as;
} VelaVal;

struct VelaObj {
    int64_t rc;
    uint8_t kind;
    uint8_t shared; /* 1 once shared across pthread spawn/chan -> atomic RC */
};

struct VelaStr {
    VelaObj hdr;
    size_t  len;
    size_t  cap;
    char   *data;
};

struct VelaList {
    VelaObj  hdr;
    size_t   len;
    size_t   cap;
    VelaVal *items;
};

typedef struct {
    VelaVal  key;
    VelaVal  val;
    uint64_t hash;
    bool     alive;
} VelaMapEntry;

struct VelaMap {
    VelaObj       hdr;
    size_t        len;        /* live entries */
    size_t        entry_len;  /* total slots used in entries[] (insertion order) */
    size_t        cap;        /* allocated capacity of entries[] */
    VelaMapEntry *entries;
    int32_t      *buckets;    /* 0 = empty, -1 = tombstone, >0 = index+1 in entries[] */
    size_t        bucket_cap; /* power of 2 */
    size_t        bucket_used;
};

struct VelaBox {
    VelaObj         hdr;
    pthread_mutex_t mu;
    VelaVal         val;
};

struct VelaCtor {
    VelaObj      hdr;
    const char  *tag;
    uint64_t     tag_hash;
    const char **field_names;
    size_t       arity;
    uint8_t      is_distinct;
    VelaVal     *fields;
};

struct VelaTuple {
    VelaObj  hdr;
    size_t   len;
    VelaVal *items;
};

typedef VelaVal (*VelaFnPtr)(VelaClosure *self, VelaVal *args, int argc);

struct VelaClosure {
    VelaObj    hdr;
    VelaFnPtr  fn;
    size_t     env_len;
    VelaVal   *env;
};

struct VelaTask {
    VelaObj         hdr;
    pthread_t       tid;
    pthread_mutex_t join_mu;
    VelaClosure    *cl;
    VelaVal         result;
    bool            joined;
};

struct VelaScope {
    VelaObj     hdr;
    VelaTask  **tasks;
    size_t      len;
    size_t      cap;
};

struct VelaChan {
    VelaObj         hdr;
    pthread_mutex_t mu;
    pthread_cond_t  not_empty;
    pthread_cond_t  not_full;
    VelaVal        *buf;
    size_t          cap;
    size_t          head;
    size_t          tail;
    size_t          count;
    bool            closed;
};

/* --- Algebraic Effects Evidence Vector (tail-resumptive + aborting) --- */
#define VELA_MAX_EV_OPS 16

typedef VelaVal (*VelaEffHandlerFn)(VelaClosure *arm, VelaVal *args, int argc, bool *aborted);

typedef struct VelaEvFrame {
    struct VelaEvFrame *prev;
    int                 num_ops;
    const char         *op_names[VELA_MAX_EV_OPS];
    uint32_t            op_ids[VELA_MAX_EV_OPS];
    VelaClosure        *arms[VELA_MAX_EV_OPS];
    bool                is_abort[VELA_MAX_EV_OPS];
    jmp_buf             abort_jmp;
    VelaVal             abort_val;
} VelaEvFrame;

extern _Thread_local VelaEvFrame *vela_ev_top;

/* --- Constructors --- */
static inline VelaVal vela_unit(void) { VelaVal v; v.kind = VELA_UNIT; v.as.i = 0; return v; }
static inline VelaVal vela_int(int64_t n) { VelaVal v; v.kind = VELA_INT; v.as.i = n; return v; }
static inline VelaVal vela_float(double f) { VelaVal v; v.kind = VELA_FLOAT; v.as.f = f; return v; }
static inline VelaVal vela_bool(bool b) { VelaVal v; v.kind = VELA_BOOL; v.as.b = b ? 1 : 0; return v; }
static inline VelaVal vela_char(int32_t c) { VelaVal v; v.kind = VELA_CHAR; v.as.ch = c; return v; }
static inline VelaVal vela_str_ref(VelaStr *s) { VelaVal v; v.kind = VELA_STR; v.as.obj = &s->hdr; return v; }

VelaVal vela_str_from(const char *s, size_t len);
VelaVal vela_str_lit(const char *s);
VelaVal vela_list_new(size_t cap);
VelaVal vela_list_from(const VelaVal *items, size_t len);
VelaVal vela_map_new(size_t cap);
VelaVal vela_ctor_new(const char *tag, size_t arity, const char **field_names, const VelaVal *fields);
VelaVal vela_distinct_new(const char *tag, const char **field_names, VelaVal val);
VelaVal vela_ctor_spread(const char *tag, VelaVal base, size_t n_updates, const char **names, const VelaVal *vals);
VelaVal vela_tuple_new(size_t len, const VelaVal *items);
VelaVal vela_closure_new(VelaFnPtr fn, size_t env_len, const VelaVal *env);
VelaVal vela_box_new(VelaVal initial);
VelaVal vela_box_get(VelaVal box);
void    vela_box_set(VelaVal box, VelaVal val);

/* --- Reference Counting & FBIP Reuse --- */
void    vela_free_obj(VelaObj *o);

static inline VelaVal vela_retain(VelaVal v) {
    if (v.kind >= VELA_STR && v.as.obj) {
        VelaObj *o = v.as.obj;
        if (__atomic_load_n(&o->shared, __ATOMIC_ACQUIRE)) {
            if (__atomic_load_n(&o->rc, __ATOMIC_RELAXED) < 0) return v; /* immortal static literal */
            __atomic_add_fetch(&o->rc, 1, __ATOMIC_RELAXED);
        } else {
            if (o->rc < 0) return v; /* immortal static literal */
            o->rc++;
        }
    }
    return v;
}

static inline void vela_release(VelaVal v) {
    if (v.kind < VELA_STR || !v.as.obj) return;
    VelaObj *o = v.as.obj;
    int64_t next;
    if (__atomic_load_n(&o->shared, __ATOMIC_ACQUIRE)) {
        if (__atomic_load_n(&o->rc, __ATOMIC_RELAXED) < 0) return; /* immortal static literal */
        next = __atomic_sub_fetch(&o->rc, 1, __ATOMIC_ACQ_REL);
    } else {
        if (o->rc < 0) return; /* immortal static literal */
        next = --o->rc;
    }
    if (next == 0) {
        vela_free_obj(o);
    }
}

static inline bool vela_is_unique(VelaObj *o) {
    return o && !__atomic_load_n(&o->shared, __ATOMIC_ACQUIRE) && o->rc == 1;
}

void    vela_mark_shared(VelaVal v);
void    vela_rt_init(int argc, char **argv);
void    vela_rt_shutdown(void);
int64_t vela_rt_live_allocs(void);

/* --- Operations --- */
VelaVal vela_add(VelaVal a, VelaVal b);
VelaVal vela_sub(VelaVal a, VelaVal b);
VelaVal vela_mul(VelaVal a, VelaVal b);
VelaVal vela_div(VelaVal a, VelaVal b);
VelaVal vela_mod(VelaVal a, VelaVal b);
VelaVal vela_neg(VelaVal a);
VelaVal vela_not(VelaVal a);
bool    vela_eq(VelaVal a, VelaVal b);
int     vela_cmp(VelaVal a, VelaVal b);
VelaVal vela_concat(VelaVal a, VelaVal b);
VelaVal vela_concat_own(VelaVal a, VelaVal b); /* takes ownership of a for in-place append when rc==1 */
VelaVal vela_concat_bytes_own(VelaVal a, const char *s, size_t n); /* takes ownership of a; s must not alias a's buffer */
VelaVal vela_range(int64_t a, int64_t b, bool inclusive);

VelaVal vela_list_push(VelaVal list, VelaVal elem); /* FBIP in-place reuse when rc==1 */
VelaVal vela_list_push_own_slow(VelaVal list, VelaVal elem); /* takes ownership of list; slow path */

static inline VelaVal vela_list_push_own(VelaVal list, VelaVal elem) {
    VelaList *l = (VelaList *)list.as.obj;
    if (vela_is_unique(list.as.obj) && l->len < l->cap) {
        l->items[l->len++] = vela_retain(elem);
        return list;
    }
    return vela_list_push_own_slow(list, elem);
}

static inline VelaVal vela_list_push_int_own(VelaVal list, int64_t x) {
    VelaList *l = (VelaList *)list.as.obj;
    if (vela_is_unique(list.as.obj) && l->len < l->cap) {
        l->items[l->len++] = vela_int(x);
        return list;
    }
    return vela_list_push_own_slow(list, vela_int(x));
}

VelaVal vela_list_pop(VelaVal list);
VelaVal vela_list_get_opt(VelaVal list, int64_t idx);
VelaVal vela_list_concat(VelaVal a, VelaVal b);
VelaVal vela_list_concat_own(VelaVal a, VelaVal b); /* takes ownership of a for in-place append when rc==1 */
VelaVal vela_list_slice(VelaVal list, int64_t a, int64_t b);
VelaVal vela_list_reverse(VelaVal list);
VelaVal vela_list_join(VelaVal list, VelaVal sep);
VelaVal vela_list_contains(VelaVal list, VelaVal elem);
VelaVal vela_list_map(VelaVal list, VelaVal fn);
VelaVal vela_list_filter(VelaVal list, VelaVal fn);
VelaVal vela_list_fold(VelaVal list, VelaVal init, VelaVal fn);
VelaVal vela_list_sum(VelaVal list);

VelaVal vela_map_insert(VelaVal map, VelaVal key, VelaVal val); /* FBIP reuse when rc==1 */
VelaVal vela_map_insert_own(VelaVal map, VelaVal key, VelaVal val); /* takes ownership of map */
VelaVal vela_map_get(VelaVal map, VelaVal key);
VelaVal vela_map_remove(VelaVal map, VelaVal key);
VelaVal vela_map_remove_own(VelaVal map, VelaVal key); /* takes ownership of map */
VelaVal vela_map_contains(VelaVal map, VelaVal key);
VelaVal vela_map_keys(VelaVal map);
VelaVal vela_map_values(VelaVal map);

VelaVal vela_str_char_at(VelaVal s, int64_t idx);
VelaVal vela_str_byte_at(VelaVal s, int64_t idx);
VelaVal vela_str_slice(VelaVal s, int64_t a, int64_t b);
VelaVal vela_str_split(VelaVal s, VelaVal sep);
VelaVal vela_str_trim(VelaVal s);
VelaVal vela_str_lower(VelaVal s);
VelaVal vela_str_upper(VelaVal s);
VelaVal vela_str_starts_with(VelaVal s, VelaVal p);
VelaVal vela_str_ends_with(VelaVal s, VelaVal p);
VelaVal vela_str_contains(VelaVal s, VelaVal sub);
VelaVal vela_str_replace(VelaVal s, VelaVal old_s, VelaVal new_s);
VelaVal vela_str_chars(VelaVal s);

VelaVal vela_len(VelaVal v);
VelaVal vela_index(VelaVal obj, VelaVal idx);
VelaVal vela_get_field(VelaVal obj, const char *name);
VelaVal vela_extract(VelaVal obj, size_t idx);
VelaVal vela_list_tail(VelaVal list, size_t start);
bool    vela_match_tag(VelaVal obj, const char *tag);

VelaVal vela_to_string(VelaVal v);
VelaVal vela_debug(VelaVal v);
VelaVal vela_parse_int(VelaVal s);
VelaVal vela_parse_float(VelaVal s);
VelaVal vela_char_code(VelaVal s);
VelaVal vela_from_char_code(VelaVal code);
VelaVal vela_print(VelaVal v);
VelaVal vela_println(VelaVal v);
VelaVal vela_assert(VelaVal cond, const char *msg);
VelaVal vela_assert_eq(VelaVal a, VelaVal b);
VelaVal vela_panic(const char *msg);
VelaVal vela_call(VelaVal fn, VelaVal *args, int argc);

static inline int64_t vela_i64_div(int64_t a, int64_t b) {
    if (b == 0) vela_panic("division by zero");
    if (a == INT64_MIN && b == -1) vela_panic("integer overflow in division");
    return a / b;
}
static inline int64_t vela_i64_mod(int64_t a, int64_t b) {
    if (b == 0) vela_panic("modulo by zero");
    if (a == INT64_MIN && b == -1) vela_panic("integer overflow in modulo");
    return a % b;
}
static inline int64_t vela_i64_neg(int64_t a) {
    if (a == INT64_MIN) vela_panic("integer overflow in negation");
    return -a;
}

/* --- Effects --- */
VelaVal vela_perform(const char *op_name, VelaVal *args, int argc);
VelaVal vela_perform_id(uint32_t op_id, const char *op_name, VelaVal *args, int argc);

/* --- Concurrency --- */
VelaVal vela_scope_new(void);
VelaVal vela_scope_spawn(VelaVal scope, VelaVal closure);
void    vela_scope_wait(VelaVal scope);
VelaVal vela_task_join(VelaVal task);
VelaVal vela_chan_new(size_t cap);
VelaVal vela_chan_send(VelaVal ch, VelaVal val);
VelaVal vela_chan_recv(VelaVal ch);
VelaVal vela_chan_try_recv(VelaVal ch);
void    vela_chan_close(VelaVal ch);

#ifdef __cplusplus
}
#endif

#endif
