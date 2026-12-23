package analyzer_test

import (
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
)

func redisStatement(text, key string, metadata map[string]string) inspect.Statement {
	md := map[string]string{"redis.command": "SET"}
	for k, v := range metadata {
		md[k] = v
	}
	return inspect.Statement{
		Protocol:  inspect.Redis,
		Direction: inspect.FromClient,
		Text:      text,
		Operation: inspect.OpUpdate,
		Tables:    []string{key},
		Database:  "0",
		Metadata:  md,
	}
}

// An ai_analysis rule on a redis lane classifies nothing without a builder,
// and says nothing about it: the lane loads and the rule never fires.
func TestRedisBuilderIsRegistered(t *testing.T) {
	if _, ok := analyzer.BuilderFor(inspect.Redis); !ok {
		t.Fatal("no analyzer content builder is registered for redis")
	}
}

func TestRedisBuilderIncludesCommandFacts(t *testing.T) {
	stmt := redisStatement(`CONFIG SET maxmemory 0`, "", map[string]string{
		"redis.command": "CONFIG", "redis.subcommand": "SET", "redis.script": "dynamic", "redis.via": "script",
	})
	stmt.Tables = []string{"session:1"}
	content, ok := analyzer.RedisBuilder{}.Build(stmt, 4096)
	if !ok {
		t.Fatal("a Redis command produced no analyzer content")
	}
	for _, want := range []string{
		"Protocol: redis", "Command: CONFIG SET", "Operation: update", "Keys: session:1",
		"Database: 0", "Script commands: dynamic", "Runs inside: a Lua script", "CONFIG SET maxmemory 0",
	} {
		if !strings.Contains(content.Text, want) {
			t.Errorf("content omitted %q:\n%s", want, content.Text)
		}
	}

	// A reply's statement repeats the command's text and carries no value;
	// sending it to a model would spend a call to classify the command twice.
	stmt.Direction = inspect.FromServer
	if _, ok := (analyzer.RedisBuilder{}).Build(stmt, 4096); ok {
		t.Error("a server statement produced analyzer content")
	}
}

func TestRedisCacheKeyIsTheCommandShape(t *testing.T) {
	key := func(stmt inspect.Statement) string {
		t.Helper()
		content, ok := analyzer.RedisBuilder{}.Build(stmt, 4096)
		if !ok {
			t.Fatal("Build returned false")
		}
		return content.CacheKey
	}

	first := key(redisStatement("SET session:1 aaa", "session:1", nil))
	if second := key(redisStatement("SET session:2 bbb", "session:2", nil)); first != second {
		t.Error("the same command on two rows of one key family has two cache keys")
	}
	if other := key(redisStatement("SET feature_flags x", "feature_flags", nil)); first == other {
		t.Error("commands on different key families share a cache key")
	}

	// Two scripts are two statements even when they name the same keys:
	// the verdict on one must not stand in for the other.
	script := func(sha string) inspect.Statement {
		return redisStatement("EVAL ... 1 session:1", "session:1", map[string]string{"redis.command": "EVAL", "redis.script_sha": sha})
	}
	if key(script("aaaa")) == key(script("bbbb")) {
		t.Error("two different scripts share a cache key")
	}
}
