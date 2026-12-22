/*
 * hoop_json_string, proven natively: it reads the credential the host
 * passes to `upstream_credential` with every JSON escape resolved, and
 * refuses what it cannot read whole. Built and run by test.sh with any C
 * compiler.
 */
#include "hoop_codec.h"

#include <stdio.h>
#include <string.h>

static int failures;

#define CHECK(cond, what)                                                      \
    do {                                                                       \
        if (!(cond)) {                                                         \
            fprintf(stderr, "json_test: FAIL %s:%d: %s\n", __FILE__, __LINE__, what); \
            failures++;                                                        \
        }                                                                      \
    } while (0)

static int32_t read_key(const char *json, const char *key, uint8_t *out, uint32_t cap) {
    return hoop_json_string((const uint8_t *)json, (uint32_t)strlen(json), key, out, cap);
}

static int is(const uint8_t *out, int32_t n, const char *want) {
    return n == (int32_t)strlen(want) && memcmp(out, want, (size_t)n) == 0;
}

static void a_credential_is_read_with_its_escapes_resolved(void) {
    const char *json = "{\"user\":\"app\",\"password\":\"p\\\"a\\\\s\\u0001\\n\\u00e9\\ud83d\\ude00 \xc3\xa9\"}";
    uint8_t out[64];

    CHECK(is(out, read_key(json, "user", out, sizeof out), "app"), "user");
    CHECK(is(out, read_key(json, "password", out, sizeof out), "p\"a\\s\x01\n\xc3\xa9\xf0\x9f\x98\x80 \xc3\xa9"),
          "password with escapes");
}

static void a_key_the_guest_does_not_know_is_skipped(void) {
    const char *json = " { \"note\" : {\"password\":\"inner\", \"n\":[1,\"]\",{}]}, \"ttl\": 30,\n \"password\" : \"outer\" } ";
    uint8_t out[16];

    CHECK(is(out, read_key(json, "password", out, sizeof out), "outer"), "only a top-level key is read");
    CHECK(read_key(json, "user", out, sizeof out) == -1, "an absent key");
    CHECK(read_key(json, "ttl", out, sizeof out) == -1, "a value that is not a string");
}

static void what_cannot_be_read_whole_is_refused(void) {
    uint8_t out[4];

    CHECK(read_key("{\"password\":\"12345\"}", "password", out, sizeof out) == -1, "a value longer than the buffer");
    CHECK(is(out, read_key("{\"password\":\"1234\"}", "password", out, sizeof out), "1234"), "a value that fills the buffer");
    CHECK(read_key("{\"password\":\"\"}", "password", out, sizeof out) == 0, "an empty value");
    CHECK(read_key("{\"password\":\"12", "password", out, sizeof out) == -1, "an unterminated string");
    CHECK(read_key("{\"password\":\"\\ud83d\"}", "password", out, sizeof out) == -1, "half a surrogate pair");
    CHECK(read_key("{\"password\":\"\\x\"}", "password", out, sizeof out) == -1, "an unknown escape");
    CHECK(read_key("[\"password\"]", "password", out, sizeof out) == -1, "not an object");
    CHECK(read_key("", "password", out, sizeof out) == -1, "no bytes");
}

int main(void) {
    a_credential_is_read_with_its_escapes_resolved();
    a_key_the_guest_does_not_know_is_skipped();
    what_cannot_be_read_whole_is_refused();
    if (failures) {
        fprintf(stderr, "json_test: %d failure(s)\n", failures);
        return 1;
    }
    puts("json_test: ok");
    return 0;
}
