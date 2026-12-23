// cfixture.c is the x-cfix test protocol: a frame is one length byte and
// that many bytes of text. It exists to exercise the host, and it is
// freestanding C so the test fixture depends on nothing but clang's
// wasm32 target.
//
// One source builds every variant; build.sh lists them. Each -D flag
// breaks one rule of abi/ABI.md so a test can prove the host refuses it,
// or misbehaves in one way (trap, spin, memory growth) so a test can
// prove the failure semantics.
#include <stdint.h>

#if defined(UPSTREAM) || defined(UPSTREAMGSS)
// The variants that use the C SDK: they read the credential and the GSS
// answers with its helpers, so the tests prove those against the host's own
// encoder.
#include "../../sdk/c/hoop_codec.h"
#endif

typedef uint32_t u32;
typedef uint64_t u64;

#define EXPORT(n) __attribute__((export_name(n)))
#define IMPORT(m, n) __attribute__((import_module(m), import_name(n)))

IMPORT("hoop", "log") void hoop_log(u32 level, const char *p, u32 n);
#ifdef SQL
IMPORT("hoop", "analyze_sql") u64 hoop_analyze_sql(const char *p, u32 n);
#endif
#if defined(MASKABUSE) || defined(FLUSHMASK)
IMPORT("hoop", "mask") u64 hoop_mask(const char *c, u32 cn, const char *v, u32 vn);
#endif
#ifdef UNDECLARED
IMPORT("env", "bogus") void env_bogus(void);
#endif
#ifdef GSSNOCAP
IMPORT("hoop", "gss_step") u64 cfix_gss_step(const char *p, u32 n);
#endif
#ifdef WASI
typedef struct { const void *buf; u32 len; } ciovec;
IMPORT("wasi_snapshot_preview1", "fd_write") u32 fd_write(u32 fd, const ciovec *iovs, u32 n, u32 *nwritten);
#endif

// The manifest. Variants override the pieces through -D.
#ifndef ABI_VERSION
#define ABI_VERSION "1"
#endif
#ifndef PROTOCOL
#define PROTOCOL "x-cfix"
#endif
#ifndef CAPS
#ifdef FLUSHMASK
#define CAPS "[\"deny\",\"rewrite\"]"
#elif defined(CREDENTIAL)
#define CAPS "[\"deny\",\"credential\"]"
#elif defined(UPSTREAM) && defined(NOFILTER)
#define CAPS "[\"deny\",\"upstream_credential\"]"
#elif defined(UPSTREAM)
#define CAPS "[\"deny\",\"filter\",\"upstream_credential\"]"
#elif defined(UPSTREAMGSS)
#define CAPS "[\"deny\",\"filter\",\"upstream_gss\"]"
#else
#define CAPS "[\"deny\"]"
#endif
#endif
#ifndef EXTRA
#define EXTRA ""
#endif
static const char manifest[] =
    "{\"abi\":" ABI_VERSION ",\"protocol\":\"" PROTOCOL "\",\"label\":\"C Fixture\","
    "\"version\":\"0.1.0\",\"capabilities\":" CAPS ","
    "\"options\":[{\"name\":\"refuse\",\"label\":\"Refuse connections\",\"type\":\"bool\",\"default\":\"false\"}]"
    EXTRA "}";

// A bump allocator. Every region is dead once the export that produced or
// received it has returned and the host has called free, so free resets
// the arena when it releases the last live region. Memory grows on
// demand; a failed grow traps, which is the ABI's answer to a guest past
// its limit.
extern unsigned char __heap_base;
static u32 top, live;

static u32 grow_to(u32 end) {
  u32 size = __builtin_wasm_memory_size(0) * 65536u;
  if (end <= size) return 1;
  u32 need = (end - size + 65535u) / 65536u;
  return __builtin_wasm_memory_grow(0, need) != (u32)-1;
}

EXPORT("alloc") u32 cfix_alloc(u32 n) {
  if (top == 0) top = (u32)&__heap_base;
  u32 p = (top + 7u) & ~7u;
  if (!grow_to(p + n)) __builtin_trap();
  top = p + n;
  live++;
  return p;
}

EXPORT("free") void cfix_free(u32 p, u32 n) {
  (void)p;
  (void)n;
  if (live != 0 && --live == 0) top = (u32)&__heap_base;
}

static u64 pack(const char *p, u32 n) { return ((u64)(u32)p << 32) | n; }

// Output builder over one region whose capacity the caller sizes.
static char *ob;
static u32 on;

static void begin(u32 cap) {
  ob = (char *)cfix_alloc(cap);
  on = 0;
}
static void put(const char *s, u32 n) {
  for (u32 i = 0; i < n; i++) ob[on++] = s[i];
}
static void puts_(const char *s) {
  u32 n = 0;
  while (s[n]) n++;
  put(s, n);
}
static void put_u32(u32 v) {
  char t[10];
  u32 i = 10;
  do {
    t[--i] = (char)('0' + v % 10);
    v /= 10;
  } while (v);
  put(t + i, 10 - i);
}
static void put_json_str(const unsigned char *s, u32 n) {
  static const char hex[] = "0123456789abcdef";
  put("\"", 1);
  for (u32 i = 0; i < n; i++) {
    unsigned char c = s[i];
    if (c == '"' || c == '\\') {
      char e[2] = {'\\', (char)c};
      put(e, 2);
    } else if (c < 0x20) {
      char e[6] = {'\\', 'u', '0', '0', hex[c >> 4], hex[c & 15]};
      put(e, 6);
    } else {
      put((const char *)s + i, 1);
    }
  }
  put("\"", 1);
}
static void put_b64(const unsigned char *s, u32 n) {
  static const char tbl[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
  for (u32 i = 0; i < n; i += 3) {
    u32 v = (u32)s[i] << 16;
    if (i + 1 < n) v |= (u32)s[i + 1] << 8;
    if (i + 2 < n) v |= s[i + 2];
    char q[4] = {tbl[(v >> 18) & 63], tbl[(v >> 12) & 63],
                 i + 1 < n ? tbl[(v >> 6) & 63] : '=', i + 2 < n ? tbl[v & 63] : '='};
    put(q, 4);
  }
}
static u64 finish(void) { return pack(ob, on); }

// Per-connection state, so an instancing test can tell connections apart:
// seq counts the frames each connection decoded.
static u32 seq[16], opens, closes, initialized;

#ifdef UPSTREAM
// The upstream credential of each connection. login is 0 with none, 1 when
// the credential waits for the first client bytes, 2 when filter wrote the
// login frame and decode has not passed it yet, 3 after.
static unsigned char cred_user[16][64], cred_pass[16][64];
static u32 cred_user_n[16], cred_pass_n[16];
static unsigned char login[16];
#endif

#ifdef UPSTREAMGSS
// The Kerberos login of each connection. tok is the token to send next;
// sent counts the AUTH frames filter wrote and decode has not passed yet;
// reply gathers the server's answer frame; held keeps the client's bytes
// until the exchange is done.
static unsigned char tok[16][256], reply[16][256], held[16][512];
static u32 tok_n[16], reply_n[16], held_n[16];
static unsigned char gss_on[16], gss_done[16], sent[16];
#endif

EXPORT("_initialize") void cfix_initialize(void) { initialized = 1; }

EXPORT("describe") u64 cfix_describe(void) {
  begin(sizeof(manifest));
  put(manifest, sizeof(manifest) - 1);
  return finish();
}

static int contains(const char *s, u32 n, const char *needle) {
  u32 m = 0;
  while (needle[m]) m++;
  if (m > n) return 0;
  for (u32 i = 0; i + m <= n; i++) {
    u32 j = 0;
    while (j < m && s[i + j] == needle[j]) j++;
    if (j == m) return 1;
  }
  return 0;
}

EXPORT("open") u32 cfix_open(u32 conn, const char *opts, u32 n) {
  hoop_log(0, opts, n);
  seq[conn & 15] = 0;
#ifdef UPSTREAM
  login[conn & 15] = 0;
#endif
#ifdef UPSTREAMGSS
  u32 g = conn & 15;
  gss_on[g] = gss_done[g] = sent[g] = 0;
  tok_n[g] = reply_n[g] = held_n[g] = 0;
#endif
  opens++;
  return contains(opts, n, "\"refuse\":\"true\"") ? 1 : 0;
}

EXPORT("close") void cfix_close(u32 conn) {
  seq[conn & 15] = 0;
  closes++;
}

#ifdef GROW
// text is a decimal page count; the statement reports whether memory.grow
// honoured it, so a test can prove the manifest's memory_limit_pages
// reached the runtime.
static u32 parse_u32(const unsigned char *s, u32 n) {
  u32 v = 0;
  for (u32 i = 0; i < n; i++) v = v * 10 + (s[i] - '0');
  return v;
}
#endif

EXPORT("decode") u64 cfix_decode(u32 conn, u32 dir, const unsigned char *in, u32 n) {
  (void)dir;
#ifdef DECODE_TRAP
  __builtin_trap();
#endif
#ifdef DECODE_SPIN
  for (volatile u32 spin = 1; spin;) {
  }
#endif
#ifdef UNDECLARED
  if (n == 0xFFFFFFFFu) env_bogus();
#endif
#ifdef GSSNOCAP
  if (n == 0xFFFFFFFFu) cfix_gss_step("", 0);
#endif
#ifdef MASKABUSE
  hoop_mask("c", 1, "v", 1);
#endif
#ifdef WASI
  static const char hi[] = "cfix says hi\n";
  ciovec iov = {hi, sizeof(hi) - 1};
  u32 wrote;
  fd_write(1, &iov, 1, &wrote);
#endif
  // Worst case: every byte escaped to six, plus the fixed JSON per frame,
  // and a frame is at least one byte.
  begin(512u + 160u * n);
  puts_("{\"statements\":[");
  u32 off = 0, count = 0;
  while (off < n) {
    u32 len = in[off];
    if (off + 1 + len > n) break; // incomplete trailing frame: the host retains it
    if (len == 0) {
      begin(64);
      puts_("{\"error\":\"empty frame\"}");
      return finish();
    }
    const unsigned char *text = in + off + 1;
#ifdef UPSTREAM
    // The login frame is the lane's own: it holds the password, so it is
    // consumed and never reported.
    if (dir == 0 && login[conn & 15] == 2) {
      login[conn & 15] = 3;
      off += 1 + len;
      continue;
    }
#endif
#ifdef UPSTREAMGSS
    // An AUTH frame holds a token: consumed and never reported.
    if (dir == 0 && sent[conn & 15] != 0) {
      sent[conn & 15]--;
      off += 1 + len;
      continue;
    }
#endif
    if (count++) put(",", 1);
#ifdef GROW
    u32 pages = parse_u32(text, len);
    if (__builtin_wasm_memory_grow(0, pages) == (u32)-1) {
      begin(64);
      puts_("{\"error\":\"memory.grow(");
      put_u32(pages);
      puts_(") failed\"}");
      return finish();
    }
    puts_("{\"operation\":\"other\",\"text\":\"grew ");
    put_u32(pages);
    puts_("\"");
#elif defined(SQL)
    u64 a = hoop_analyze_sql((const char *)text, len);
    const unsigned char *ap = (const unsigned char *)(u32)(a >> 32);
    u32 an = (u32)a;
    puts_("{\"operation\":\"other\",\"text\":");
    put_json_str(ap, an);
    cfix_free((u32)ap, an);
#else
    puts_("{\"operation\":\"other\",\"text\":");
    put_json_str(text, len);
#endif
    puts_(",\"metadata\":{\"x-cfix.verb\":\"TEXT\",\"x-cfix.conn\":\"");
    put_u32(conn);
    puts_("\",\"x-cfix.seq\":\"");
    put_u32(++seq[conn & 15]);
    puts_("\",\"x-cfix.opens\":\"");
    put_u32(opens);
    puts_("\",\"x-cfix.closes\":\"");
    put_u32(closes);
    puts_("\",\"x-cfix.initialized\":\"");
    put_u32(initialized);
    puts_("\"}}");
    off += 1 + len;
  }
  puts_("],\"consumed\":");
  put_u32(off);
  puts_("}");
  return finish();
}

#ifndef NO_DENY
EXPORT("deny") u64 cfix_deny(u32 conn, u32 dir, const char *msg, u32 n) {
  (void)conn;
  (void)dir;
  begin(8 + n);
  puts_("CFIX:");
  put(msg, n);
  return finish();
}
#endif

#ifdef UPSTREAM
// upstream_credential keeps the user and the password of the connection.
// A credential whose user is "refuse" is refused, so a test can prove the
// host closes the connection on a non-zero answer.
EXPORT("upstream_credential") u32 cfix_upstream_credential(u32 conn, const unsigned char *json, u32 n) {
  u32 c = conn & 15;
  int32_t un = hoop_json_string(json, n, "user", cred_user[c], sizeof(cred_user[c]));
  int32_t pn = hoop_json_string(json, n, "password", cred_pass[c], sizeof(cred_pass[c]));
  if (un < 0 || pn < 0) return 1;
  if (un == 6 && contains((const char *)cred_user[c], 6, "refuse")) return 2;
  cred_user_n[c] = (u32)un;
  cred_pass_n[c] = (u32)pn;
  login[c] = 1;
  return 0;
}

#ifndef NOFILTER
// filter writes the login frame, "LOGIN <user> <password>", ahead of the
// first client bytes, and forgets the password.
EXPORT("filter") u64 cfix_filter(u32 conn, u32 dir, const unsigned char *in, u32 n) {
  u32 c = conn & 15;
  begin(256u + n);
  if (dir == 0 && login[c] == 1) {
    char len = (char)(6u + cred_user_n[c] + 1u + cred_pass_n[c]);
    put(&len, 1);
    puts_("LOGIN ");
    put((const char *)cred_user[c], cred_user_n[c]);
    put(" ", 1);
    put((const char *)cred_pass[c], cred_pass_n[c]);
    for (u32 i = 0; i < sizeof(cred_pass[c]); i++) cred_pass[c][i] = 0;
    login[c] = 2;
  }
  put((const char *)in, n);
  return finish();
}
#endif
#endif

#ifdef UPSTREAMGSS
// upstream_gss keeps the first token of the connection. The user "refuse"
// is refused, as in upstream_credential.
EXPORT("upstream_gss") u32 cfix_upstream_gss(u32 conn, const unsigned char *json, u32 n) {
  u32 c = conn & 15;
  unsigned char user[64];
  int32_t un = hoop_json_string(json, n, "user", user, sizeof(user));
  int32_t tn = hoop_json_base64(json, n, "token", tok[c], sizeof(tok[c]));
  if (un < 0 || tn <= 0) return 1;
  if (un == 6 && contains((const char *)user, 6, "refuse")) return 2;
  tok_n[c] = (u32)tn;
  gss_on[c] = 1;
  return 0;
}

static void gss_answer(u32 c, const unsigned char *token, u32 n) {
  u64 a = hoop_gss_step(token, n);
  const unsigned char *ap = (const unsigned char *)(u32)(a >> 32);
  int done;
  int32_t next = hoop_gss_answer(ap, (u32)a, tok[c], sizeof(tok[c]), &done);
  cfix_free((u32)ap, (u32)a);
  tok_n[c] = next > 0 ? (u32)next : 0;
  gss_done[c] = (unsigned char)done;
}

// filter writes each token as the frame "AUTH <token>", gives the server's
// answer frame to the host, and forwards client bytes only after the
// exchange is done. On a connection with no exchange it changes nothing,
// but a server frame that names STEPNOW calls gss_step, which must trap.
EXPORT("filter") u64 cfix_filter(u32 conn, u32 dir, const unsigned char *in, u32 n) {
  u32 c = conn & 15;
  u32 at = 0;

  if (dir == 1) {
    if (!gss_on[c] && contains((const char *)in, n, "STEPNOW")) gss_answer(c, in, n);

    // The server answers a token that was sent; bytes ahead of that are its
    // greeting.
    while (gss_on[c] && !gss_done[c] && tok_n[c] == 0 && at < n) {
      reply[c][reply_n[c]++] = in[at++];
      if (reply_n[c] == 1u + reply[c][0]) {
        gss_answer(c, reply[c] + 1, reply[c][0]);
        reply_n[c] = 0;
      }
    }

    begin(1u + n);
    put((const char *)in + at, n - at);
    return finish();
  }

  begin(1024u + n);
  if (tok_n[c] != 0) {
    char len = (char)(5u + tok_n[c]);
    put(&len, 1);
    puts_("AUTH ");
    put((const char *)tok[c], tok_n[c]);
    for (u32 i = 0; i < sizeof(tok[c]); i++) tok[c][i] = 0;
    tok_n[c] = 0;
    sent[c]++;
  }
  if (gss_on[c] && !gss_done[c]) {
    if (held_n[c] + n > sizeof(held[c])) __builtin_trap();
    for (u32 i = 0; i < n; i++) held[c][held_n[c]++] = in[i];
    return finish();
  }
  put((const char *)held[c], held_n[c]);
  held_n[c] = 0;
  put((const char *)in, n);
  return finish();
}
#endif

#ifdef FLUSHMASK
// rewrite holds every server chunk and flush releases it through `mask`,
// so a test can prove the host serves `mask` inside flush whether or not
// the lane has a masker: the gate flushes with no masker on a denied
// response, and a trap there would kill the instance.
static unsigned char held[256];
static u32 heldn;

EXPORT("enable_rewrite") void cfix_enable_rewrite(u32 conn) { (void)conn; }

EXPORT("rewrite") u64 cfix_rewrite(u32 conn, const unsigned char *in, u32 n) {
  (void)conn;
  for (u32 i = 0; i < n && heldn < sizeof(held); i++) held[heldn++] = in[i];
  return 0;
}

EXPORT("flush") u64 cfix_flush(u32 conn) {
  (void)conn;
  u64 m = hoop_mask("text", 4, (const char *)held, heldn);
  const unsigned char *mp = (const unsigned char *)(u32)(m >> 32);
  u32 mn = (u32)m;
  u32 changed = mn != heldn;
  for (u32 i = 0; !changed && i < mn; i++) changed = mp[i] != held[i];
  begin(64 + 2 * mn);
  puts_("{\"bytes\":\"");
  put_b64(mp, mn);
  puts_("\",\"cells\":");
  put_u32(changed);
  puts_(",\"rows\":");
  put_u32(heldn ? 1 : 0);
  puts_("}");
  if (m) cfix_free((u32)mp, mn);
  heldn = 0;
  return finish();
}
#endif

#ifdef CREDENTIAL
// take_credential misbehaves on cue: a statement whose text is "trap"
// traps, "junk" answers with bytes that are not JSON, and anything else
// lifts a fixed token. The host must refuse the frame on the first two.
EXPORT("take_credential") u64 cfix_take_credential(u32 conn, const char *stmt, u32 n) {
  (void)conn;
  if (contains(stmt, n, "\"text\":\"trap\"")) __builtin_trap();
  begin(128);
  if (contains(stmt, n, "\"text\":\"junk\"")) {
    puts_("{\"ok\":true");
    return finish();
  }
  puts_("{\"ok\":true,\"credential\":\"tok\",\"statement\":{\"operation\":\"other\",\"text\":\"lifted\"}}");
  return finish();
}
#endif
