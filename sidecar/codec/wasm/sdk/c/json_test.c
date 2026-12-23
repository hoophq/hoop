/*
 * The JSON readers, proven natively. hoop_json_string reads the credential the host
 * passes to `upstream_credential` with every JSON escape resolved, and
 * refuses what it cannot read whole; hoop_json_base64 and hoop_gss_answer
 * do the same for the tokens of a Kerberos login. Built and run by test.sh with any C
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

static int32_t read_base64(const char *text, uint8_t *out, uint32_t cap) {
    char json[128];
    snprintf(json, sizeof json, "{\"user\":\"alice\",\"token\":\"%s\"}", text);
    return hoop_json_base64((const uint8_t *)json, (uint32_t)strlen(json), "token", out, cap);
}

static void a_token_is_decoded_from_base64(void) {
    static const char *bad[] = {"Zg", "Zg=", "Z===", "====", "Zg==Zg==", "Zh==", "Zm9=", "Z=9v", "Zm9 ", "Zm-_"};
    uint8_t out[8];

    CHECK(is(out, read_base64("Zg==", out, sizeof out), "f"), "one byte");
    CHECK(is(out, read_base64("Zm8=", out, sizeof out), "fo"), "two bytes");
    CHECK(is(out, read_base64("Zm9vYmFy", out, sizeof out), "foobar"), "two groups that fill the buffer");
    CHECK(is(out, read_base64("\\/\\/79", out, sizeof out), "\xff\xfe\xfd"), "an escaped slash");
    CHECK(read_base64("", out, sizeof out) == 0, "an empty token");
    CHECK(read_base64("Zm9vYmFyZm9v", out, sizeof out) == -1, "text longer than the buffer");
    for (size_t i = 0; i < sizeof bad / sizeof bad[0]; i++) {
        CHECK(read_base64(bad[i], out, sizeof out) == -1, bad[i]);
    }
}

static int32_t answer(const char *json, uint8_t *out, uint32_t cap, int *done) {
    return hoop_gss_answer((const uint8_t *)json, (uint32_t)strlen(json), out, cap, done);
}

static void the_answer_of_gss_step_is_read(void) {
    uint8_t out[16];
    int done = 0;

    CHECK(is(out, answer("{\"token\":\"Zm9v\",\"done\":false,\"error\":\"\"}", out, sizeof out, &done), "foo"), "a token");
    CHECK(done == 0, "not done");
    CHECK(answer("{\"token\":\"\",\"done\":true,\"error\":\"\"}", out, sizeof out, &done) == 0, "no token");
    CHECK(done == 1, "done");
    CHECK(answer("{\"token\":\"\",\"done\":true,\"error\":\"clock skew\"}", out, sizeof out, &done) == -1, "an error");
    CHECK(done == 0, "an error is not done");

    done = 1;
    CHECK(answer("{\"token\":\"Zm9v\",\"done\":true", out, sizeof out, &done) == -1, "a cut answer");
    CHECK(done == 0, "a cut answer is not done");
    CHECK(answer("", out, sizeof out, &done) == -1, "no answer");
}

int main(void) {
    a_credential_is_read_with_its_escapes_resolved();
    a_key_the_guest_does_not_know_is_skipped();
    what_cannot_be_read_whole_is_refused();
    a_token_is_decoded_from_base64();
    the_answer_of_gss_step_is_read();
    if (failures) {
        fprintf(stderr, "json_test: %d failure(s)\n", failures);
        return 1;
    }
    puts("json_test: ok");
    return 0;
}
