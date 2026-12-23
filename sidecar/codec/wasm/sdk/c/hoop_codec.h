/*
 * hoop_codec.h: the hoop codec plug-in ABI for C (see ../../abi/ABI.md).
 *
 * A plug-in is one freestanding wasm32 module:
 *
 *   clang --target=wasm32-unknown-unknown -nostdlib -fno-builtin -O2 \
 *     -Wl,--no-entry -o plugin.wasm plugin.c
 *
 * HOOP_EXPORT marks a function exported, so you need no --export flag and
 * nothing else leaks into the export list. -fno-builtin keeps the
 * optimizer from turning a copy loop into a memcpy call there is no libc
 * to satisfy. Linking needs wasm-ld (LLVM's lld).
 *
 * The header declares the five imports of module `hoop`, the attribute an
 * export carries, the packed-u64 helpers every export returns through,
 * hoop_json_string to read the JSON objects the host passes (the options
 * of `open`, the credential of `upstream_credential`), hoop_json_base64
 * and hoop_gss_answer to read the Kerberos tokens, and, under
 * HOOP_CODEC_ARENA, an `alloc`/`free` pair that needs no libc and lives
 * one export call at a time (see hoop_arena_reset). The skeleton at the
 * end of this file is a complete plug-in to copy.
 *
 * Everything is C99 and nothing here needs a libc: a module that links
 * nothing imports nothing the host would refuse.
 */
#ifndef HOOP_CODEC_H
#define HOOP_CODEC_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

/* The ABI version this header speaks; the manifest's "abi". */
#define HOOP_ABI_VERSION 1

/* `dir` of decode, deny and filter. */
enum hoop_direction { HOOP_DIR_CLIENT = 0, HOOP_DIR_SERVER = 1 };

/* `level` of hoop_log. */
enum hoop_log_level { HOOP_LOG_DEBUG = 0, HOOP_LOG_INFO = 1, HOOP_LOG_WARN = 2, HOOP_LOG_ERROR = 3 };

/* Marks a function as the export `name`. The wasm name is the ABI's; the
 * C name is yours, so `free` and `alloc` need not shadow libc's even when
 * you link one. */
#define HOOP_EXPORT(name) __attribute__((export_name(name), visibility("default")))

/* Marks a declaration as the import `name` of module `hoop`. */
#define HOOP_IMPORT(name) __attribute__((import_module("hoop"), import_name(name)))

/*
 * Imports. Each returns a packed region (see hoop_pack) the host wrote
 * through your `alloc`; read it through hoop_take, or read it and release
 * it with your `free` when you brought your own allocator. A module calls
 * only what it needs: the linker drops an unreferenced import, and a
 * module that never calls analyze_sql owes the host no sql_dialect.
 */

/* Classify SQL with the host lexer in the manifest's sql_dialect; returns
 * SQLAnalysis JSON. */
HOOP_IMPORT("analyze_sql") uint64_t hoop_analyze_sql(const char *sql, uint32_t len);

/* Split a multi-statement text with the host lexer; returns a JSON array
 * of strings. */
HOOP_IMPORT("split_sql") uint64_t hoop_split_sql(const char *sql, uint32_t len);

/* Mask one result-set cell; returns the value to forward, which may differ
 * in length. Legal only on the stack of rewrite or flush: the host traps
 * a call from anywhere else. */
HOOP_IMPORT("mask") uint64_t hoop_mask(const char *column, uint32_t column_len, const uint8_t *value, uint32_t value_len);

/* Hand the upstream's SPNEGO token to the host, which holds the Kerberos
 * exchange of this connection; returns GSSStep JSON, which hoop_gss_answer
 * reads. Only for a module that announces upstream_gss, and only on a
 * connection that received that call: the host traps any other. */
HOOP_IMPORT("gss_step") uint64_t hoop_gss_step(const uint8_t *token, uint32_t len);

/* One log line, tagged by the host with the lane and connection. */
HOOP_IMPORT("log") void hoop_log(uint32_t level, const char *message, uint32_t len);

/*
 * Packed regions. Every export that returns bytes returns one u64:
 * (ptr << 32) | len, and 0 means no output. The host reads len bytes at
 * ptr and then calls free(ptr, len), so the region must come from your
 * allocator and you must not free it.
 */

/* HOOP_NONE is the packed "no output". */
#define HOOP_NONE ((uint64_t)0)

static inline uint64_t hoop_pack(const void *ptr, uint32_t len) {
    if (len == 0) {
        return HOOP_NONE;
    }
    return ((uint64_t)(uint32_t)(uintptr_t)ptr << 32) | (uint64_t)len;
}

static inline void *hoop_ptr(uint64_t packed) { return (void *)(uintptr_t)(uint32_t)(packed >> 32); }

static inline uint32_t hoop_len(uint64_t packed) { return (uint32_t)packed; }

/* hoop_strlen avoids a libc for the one string function a plug-in
 * reaches for when handing a C string to hoop_pack or hoop_log. */
static inline uint32_t hoop_strlen(const char *s) {
    uint32_t n = 0;
    while (s[n] != '\0') {
        n++;
    }
    return n;
}

/*
 * Reading a JSON object the host passed, with no libc and no allocation.
 *
 * hoop_json_string copies the string value of the top-level key `key` of
 * the object at (json, len) into out, with every JSON escape resolved to
 * UTF-8, and returns its length in bytes. It writes no terminator. It
 * returns -1 when the key is absent, its value is not a string, the text
 * is not a JSON object, or the value needs more than cap bytes. Keys it
 * is not asked for are skipped, whatever their value.
 *
 * It reads the two payloads whose values are strings: the Options object
 * of `open`, and the UpstreamCredential object of `upstream_credential`.
 *
 * The upstream_credential export (capability "upstream_credential", which
 * needs "filter"):
 *
 *   static uint8_t user[64], password[128];
 *   static int32_t user_len = -1, password_len = -1;
 *
 *   HOOP_EXPORT("upstream_credential")
 *   uint32_t my_upstream_credential(uint32_t conn, const uint8_t *json, uint32_t len) {
 *       (void)conn;
 *       user_len = hoop_json_string(json, len, "user", user, sizeof user);
 *       password_len = hoop_json_string(json, len, "password", password, sizeof password);
 *       return user_len < 0 || password_len < 0;   // non-zero refuses the connection
 *   }
 *
 * The host calls it one time per connection, after `open` and before the
 * first `decode` or `filter`, on a lane that holds an upstream credential.
 * Your `filter` then writes the protocol's login with these bytes ahead of
 * the client's first bytes. Never copy the password into a statement or
 * into hoop_log, and overwrite your copy once the login is written.
 */

static inline uint32_t hoop_json_space(const uint8_t *s, uint32_t n, uint32_t i) {
    while (i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r')) {
        i++;
    }
    return i;
}

static inline int hoop_json_hex4(const uint8_t *s, uint32_t *value) {
    uint32_t v = 0;
    for (uint32_t k = 0; k < 4; k++) {
        uint8_t c = s[k];
        v <<= 4;
        if (c >= '0' && c <= '9') {
            v |= (uint32_t)(c - '0');
        } else if (c >= 'a' && c <= 'f') {
            v |= (uint32_t)(c - 'a' + 10);
        } else if (c >= 'A' && c <= 'F') {
            v |= (uint32_t)(c - 'A' + 10);
        } else {
            return 0;
        }
    }
    *value = v;
    return 1;
}

/* Reads the JSON string whose opening quote is s[i]. It writes the
 * resolved bytes to out when out is not NULL, sets *end to the index after
 * the closing quote and returns the resolved length; -1 on a malformed
 * string or one longer than cap. */
static inline int32_t hoop_json_read(const uint8_t *s, uint32_t n, uint32_t i, uint8_t *out, uint32_t cap, uint32_t *end) {
    uint32_t w = 0;
    if (i >= n || s[i] != '"') {
        return -1;
    }
    i++;
    while (i < n) {
        uint8_t utf8[4];
        uint32_t count = 1, cp = s[i++];
        if (cp == '"') {
            *end = i;
            return (int32_t)w;
        }
        if (cp < 0x20) {
            return -1;
        }
        utf8[0] = (uint8_t)cp;
        if (cp == '\\') {
            if (i >= n) {
                return -1;
            }
            switch (s[i++]) {
            case '"': cp = '"'; break;
            case '\\': cp = '\\'; break;
            case '/': cp = '/'; break;
            case 'b': cp = 8; break;
            case 'f': cp = 12; break;
            case 'n': cp = 10; break;
            case 'r': cp = 13; break;
            case 't': cp = 9; break;
            case 'u':
                if (n - i < 4 || !hoop_json_hex4(s + i, &cp)) {
                    return -1;
                }
                i += 4;
                if (cp >= 0xD800 && cp <= 0xDBFF) {
                    uint32_t low;
                    if (n - i < 6 || s[i] != '\\' || s[i + 1] != 'u' || !hoop_json_hex4(s + i + 2, &low) ||
                        low < 0xDC00 || low > 0xDFFF) {
                        return -1;
                    }
                    i += 6;
                    cp = 0x10000 + ((cp - 0xD800) << 10) + (low - 0xDC00);
                } else if (cp >= 0xDC00 && cp <= 0xDFFF) {
                    return -1;
                }
                break;
            default:
                return -1;
            }
            if (cp < 0x80) {
                utf8[0] = (uint8_t)cp;
            } else if (cp < 0x800) {
                utf8[0] = (uint8_t)(0xC0 | (cp >> 6));
                utf8[1] = (uint8_t)(0x80 | (cp & 0x3F));
                count = 2;
            } else if (cp < 0x10000) {
                utf8[0] = (uint8_t)(0xE0 | (cp >> 12));
                utf8[1] = (uint8_t)(0x80 | ((cp >> 6) & 0x3F));
                utf8[2] = (uint8_t)(0x80 | (cp & 0x3F));
                count = 3;
            } else {
                utf8[0] = (uint8_t)(0xF0 | (cp >> 18));
                utf8[1] = (uint8_t)(0x80 | ((cp >> 12) & 0x3F));
                utf8[2] = (uint8_t)(0x80 | ((cp >> 6) & 0x3F));
                utf8[3] = (uint8_t)(0x80 | (cp & 0x3F));
                count = 4;
            }
        }
        for (uint32_t k = 0; k < count; k++) {
            if (out != NULL) {
                if (w >= cap) {
                    return -1;
                }
                out[w] = utf8[k];
            }
            w++;
        }
    }
    return -1;
}

/* Moves *at past one JSON value. It stops at the comma or the brace that
 * follows the value; 0 when a string inside the value is malformed. */
static inline int hoop_json_skip(const uint8_t *s, uint32_t n, uint32_t *at) {
    uint32_t i = *at, depth = 0;
    while (i < n) {
        uint8_t c = s[i];
        if (c == '"') {
            uint32_t end;
            if (hoop_json_read(s, n, i, NULL, 0, &end) < 0) {
                return 0;
            }
            i = end;
        } else if (c == '{' || c == '[') {
            depth++;
            i++;
            continue;
        } else if (c == '}' || c == ']') {
            if (depth == 0) {
                break;
            }
            depth--;
            i++;
        } else if (c == ',' && depth == 0) {
            break;
        } else {
            i++;
            continue;
        }
        if (depth == 0) {
            break;
        }
    }
    *at = i;
    return 1;
}

/* Finds the top-level key `key` of the object at (json, len) and returns
 * the index of its value, or -1. */
static inline int32_t hoop_json_find(const uint8_t *json, uint32_t len, const char *key) {
    uint32_t key_len = 0;
    while (key[key_len] != '\0') {
        key_len++;
    }
    uint32_t i = hoop_json_space(json, len, 0);
    if (i >= len || json[i] != '{') {
        return -1;
    }
    i = hoop_json_space(json, len, i + 1);
    while (i < len && json[i] != '}') {
        uint8_t name[64];
        uint32_t end;
        int32_t name_len = hoop_json_read(json, len, i, NULL, 0, &end);
        if (name_len < 0) {
            return -1;
        }
        int match = (uint32_t)name_len == key_len && key_len <= sizeof name;
        if (match) {
            hoop_json_read(json, len, i, name, sizeof name, &end);
            for (uint32_t k = 0; k < key_len; k++) {
                if (name[k] != (uint8_t)key[k]) {
                    match = 0;
                }
            }
        }
        i = hoop_json_space(json, len, end);
        if (i >= len || json[i] != ':') {
            return -1;
        }
        i = hoop_json_space(json, len, i + 1);
        if (match) {
            return i < len ? (int32_t)i : -1;
        }
        if (!hoop_json_skip(json, len, &i)) {
            return -1;
        }
        i = hoop_json_space(json, len, i);
        if (i < len && json[i] == ',') {
            i = hoop_json_space(json, len, i + 1);
        } else if (i >= len || json[i] != '}') {
            return -1;
        }
    }
    return -1;
}

static inline int32_t hoop_json_string(const uint8_t *json, uint32_t len, const char *key, uint8_t *out, uint32_t cap) {
    uint32_t end;
    int32_t at = hoop_json_find(json, len, key);
    return at < 0 ? -1 : hoop_json_read(json, len, (uint32_t)at, out, cap, &end);
}

/*
 * The Kerberos login (capability "upstream_gss", which needs "filter" and
 * the manifest key "gss_service").
 *
 *   static uint8_t token[16384];
 *   static int32_t token_len = -1;
 *
 *   HOOP_EXPORT("upstream_gss")
 *   uint32_t my_upstream_gss(uint32_t conn, const uint8_t *json, uint32_t len) {
 *       (void)conn;
 *       token_len = hoop_json_base64(json, len, "token", token, sizeof token);
 *       return token_len < 0;                      // non-zero refuses the connection
 *   }
 *
 * The host calls it one time per connection, after `open` and before the
 * first `decode` or `filter`, on a lane that holds a Kerberos credential.
 * Your `filter` writes the token in the protocol's own login message and
 * holds the client's bytes. Give each token the upstream answers to the
 * host:
 *
 *   uint32_t answer_len;
 *   int done;
 *   const uint8_t *answer = hoop_take(hoop_gss_step(reply, reply_len), &answer_len);
 *   token_len = hoop_gss_answer(answer, answer_len, token, sizeof token, &done);
 *
 * No client byte may go upstream before `done` is 1. A token_len of -1
 * means the exchange failed: call __builtin_trap(), and the host closes the
 * connection. Never copy a token into a statement or into hoop_log.
 *
 * After a call that used hoop_gss_step, the host calls `filter` for the
 * client with no bytes. Each client call returns what waits first: the
 * next token, or the held bytes once `done` is 1.
 */

static inline int32_t hoop_base64_value(uint8_t c) {
    if (c >= 'A' && c <= 'Z') {
        return c - 'A';
    }
    if (c >= 'a' && c <= 'z') {
        return c - 'a' + 26;
    }
    if (c >= '0' && c <= '9') {
        return c - '0' + 52;
    }
    return c == '+' ? 62 : c == '/' ? 63 : -1;
}

/* hoop_json_base64 reads the string value of the top-level key `key` as
 * standard base64 with padding, writes the decoded bytes to out and returns
 * their count. It returns -1 where hoop_json_string does, and for text that
 * is not base64. It decodes in place, so cap must hold the base64 text: 4
 * bytes for each 3 decoded. */
static inline int32_t hoop_json_base64(const uint8_t *json, uint32_t len, const char *key, uint8_t *out, uint32_t cap) {
    int32_t n = hoop_json_string(json, len, key, out, cap);
    if (n < 0 || n % 4 != 0) {
        return -1;
    }

    int32_t w = 0;
    for (int32_t i = 0; i < n; i += 4) {
        int32_t pad = out[i + 3] != '=' ? 0 : out[i + 2] != '=' ? 1 : 2;
        if (pad > 0 && i + 4 != n) {
            return -1;
        }

        uint32_t bits = 0;
        for (int32_t k = 0; k < 4 - pad; k++) {
            int32_t v = hoop_base64_value(out[i + k]);
            if (v < 0) {
                return -1;
            }
            bits = (bits << 6) | (uint32_t)v;
        }
        bits <<= 6 * pad;

        /* Bits the padding drops must be zero. */
        if ((bits & ((1u << (8 * pad)) - 1)) != 0) {
            return -1;
        }
        for (int32_t k = 0; k < 3 - pad; k++) {
            out[w++] = (uint8_t)(bits >> (16 - 8 * k));
        }
    }
    return w;
}

/* hoop_gss_answer reads the GSSStep JSON of hoop_gss_step. It writes the
 * next token for the upstream to out, sets *done and returns the token's
 * length; 0 means nothing to send. It returns -1, with *done 0, when the
 * host reports an error or the answer cannot be read. hoop_json_string
 * reads the error's text under the key "error". cap is as for
 * hoop_json_base64. */
static inline int32_t hoop_gss_answer(const uint8_t *json, uint32_t len, uint8_t *out, uint32_t cap, int *done) {
    *done = 0;

    /* out is NULL: only the length of the error text is read. */
    if (hoop_json_string(json, len, "error", NULL, 0) != 0) {
        return -1;
    }
    int32_t n = hoop_json_base64(json, len, "token", out, cap);
    if (n < 0) {
        return -1;
    }

    int32_t at = hoop_json_find(json, len, "done");
    *done = at >= 0 && json[at] == 't';
    return n;
}

/*
 * An arena allocator for the ABI buffers, when the plug-in links no libc.
 *
 * Define HOOP_CODEC_ARENA in a single translation unit to get the
 * `alloc` and `free` exports and hoop_arena_reset. It is a bump
 * allocator with one lifetime: the export call. Everything allocated
 * during one call (the host's input, the regions imports return, your
 * scratch, the output) stays where it is until the call ends. `free` is
 * a no-op, so a region an import returned is readable until the export
 * returns, however much the export allocates after taking it. The bound
 * is the sum of one call's allocations, which the host's max_reassembly
 * already bounds on the input side.
 *
 * Each export calls hoop_arena_reset() as the last thing before it
 * returns. The reset takes effect at the next allocation: the output the
 * export returns stays allocated while the host reads it, and the first
 * `alloc` of the next call, the host's input, rewinds to the start. An
 * export that returns without the reset leaks its call until the next
 * export resets; it never corrupts a region.
 *
 * Consequence: nothing that must outlive one export call may live in the
 * arena. Keep per-connection state in static storage.
 *
 * HOOP_CODEC_ARENA_BYTES sets the size; the default takes four pages. A
 * request the arena cannot serve traps, which the host reports as a
 * failed call and fails the connection closed.
 */
#ifdef HOOP_CODEC_ARENA

#ifndef HOOP_CODEC_ARENA_BYTES
#define HOOP_CODEC_ARENA_BYTES (4u * 65536u)
#endif

static uint8_t hoop_arena[HOOP_CODEC_ARENA_BYTES] __attribute__((aligned(16)));
static uint32_t hoop_arena_used = 0;
static int hoop_arena_reclaim = 0;

/* hoop_arena_reset marks the current call's regions dead. The rewind
 * waits for the next hoop_alloc, so the output being returned survives
 * the host's read of it. */
static inline void hoop_arena_reset(void) { hoop_arena_reclaim = 1; }

HOOP_EXPORT("alloc") uint32_t hoop_alloc(uint32_t len) {
    if (hoop_arena_reclaim) {
        hoop_arena_reclaim = 0;
        hoop_arena_used = 0;
    }
    uint32_t rounded = (len + 15u) & ~15u;
    if (rounded < len || HOOP_CODEC_ARENA_BYTES - hoop_arena_used < rounded) {
        hoop_log(HOOP_LOG_ERROR, "hoop_codec: arena exhausted", 27);
        __builtin_trap();
    }
    uint8_t *p = hoop_arena + hoop_arena_used;
    hoop_arena_used += rounded;
    return (uint32_t)(uintptr_t)p;
}

/* The host frees an export's input and output after the export returns;
 * both die with the call under hoop_arena_reset, so there is nothing left
 * to do here. A bump arena cannot give back a region in the middle. */
HOOP_EXPORT("free") void hoop_free(uint32_t ptr, uint32_t len) {
    (void)ptr;
    (void)len;
}

/* hoop_take reads a packed region a host import returned. The bytes stay
 * readable until the export returns, whatever the export allocates next;
 * there is nothing to release. */
static inline const uint8_t *hoop_take(uint64_t packed, uint32_t *len) {
    *len = hoop_len(packed);
    if (packed == HOOP_NONE) {
        return (const uint8_t *)"";
    }
    return (const uint8_t *)hoop_ptr(packed);
}

#endif /* HOOP_CODEC_ARENA */

#ifdef __cplusplus
}
#endif

#endif /* HOOP_CODEC_H */

/*
 * Skeleton. A complete plug-in for a protocol whose every frame is one
 * length byte and that many bytes of text; it declares the deny
 * capability and nothing else, so its export list is: memory, alloc,
 * free, describe, decode, open, close, deny. Build it with the clang line
 * at the top of this file.
 *
 *   #define HOOP_CODEC_ARENA
 *   #include "hoop_codec.h"
 *
 *   // This skeleton writes JSON by hand; a real plug-in links a JSON
 *   // encoder and escapes its strings. Everything the host reads is UTF-8 JSON.
 *   static const char MANIFEST[] =
 *       "{\"abi\":1,\"protocol\":\"x-skel\",\"label\":\"Skeleton\","
 *       "\"capabilities\":[\"deny\"]}";
 *
 *   // Per-connection state lives in static storage, never in the arena.
 *   static uint32_t frames_seen;
 *
 *   // Every export ends with hoop_arena_reset(): the call's regions die
 *   // with it, and the first alloc of the next call rewinds the arena.
 *   HOOP_EXPORT("describe") uint64_t skel_describe(void) {
 *       hoop_arena_reset();
 *       return hoop_pack(MANIFEST, sizeof MANIFEST - 1);
 *   }
 *
 *   HOOP_EXPORT("open") uint32_t skel_open(uint32_t conn, const uint8_t *options, uint32_t len) {
 *       (void)conn; (void)options; (void)len;  // Options JSON, string to string
 *       frames_seen = 0;
 *       hoop_arena_reset();
 *       return 0;                               // non-zero refuses the connection
 *   }
 *
 *   HOOP_EXPORT("close") void skel_close(uint32_t conn) { (void)conn; hoop_arena_reset(); }
 *
 *   static uint32_t put(uint8_t *out, uint32_t n, const char *s) {
 *       while (*s) out[n++] = (uint8_t)*s++;
 *       return n;
 *   }
 *
 *   HOOP_EXPORT("decode") uint64_t skel_decode(uint32_t conn, uint32_t dir, const uint8_t *data, uint32_t len) {
 *       (void)conn; (void)dir;
 *       // One frame: length byte, then text. On an incomplete frame,
 *       // report consumed = 0 and the host retries with more.
 *       if (len == 0 || len < 1u + data[0]) {
 *           static const char EMPTY[] = "{\"statements\":[],\"consumed\":0}";
 *           hoop_arena_reset();
 *           return hoop_pack(EMPTY, sizeof EMPTY - 1);
 *       }
 *       frames_seen++;
 *       uint32_t plen = data[0];
 *       uint8_t *out = (uint8_t *)(uintptr_t)hoop_alloc(80 + 2 * plen);
 *       uint32_t n = put(out, 0, "{\"statements\":[{\"text\":\"");
 *       for (uint32_t i = 0; i < plen; i++) {
 *           uint8_t c = data[1 + i];
 *           if (c == '"' || c == '\\') out[n++] = '\\';
 *           if (c < 0x20) c = '?';
 *           out[n++] = c;
 *       }
 *       n = put(out, n, "\",\"operation\":\"other\"}],\"consumed\":");
 *       uint32_t consumed = 1 + plen;
 *       char digits[11];
 *       int d = 0;
 *       do { digits[d++] = (char)('0' + consumed % 10); consumed /= 10; } while (consumed);
 *       while (d) out[n++] = (uint8_t)digits[--d];
 *       out[n++] = '}';
 *       hoop_arena_reset();
 *       return hoop_pack(out, n);
 *   }
 *
 *   HOOP_EXPORT("deny") uint64_t skel_deny(uint32_t conn, uint32_t dir, const uint8_t *message, uint32_t len) {
 *       (void)conn; (void)dir;
 *       if (len > 255) len = 255;
 *       uint8_t *out = (uint8_t *)(uintptr_t)hoop_alloc(1 + len);
 *       out[0] = (uint8_t)len;
 *       for (uint32_t i = 0; i < len; i++) out[1 + i] = message[i];
 *       hoop_arena_reset();
 *       return hoop_pack(out, 1 + len);
 *   }
 */
