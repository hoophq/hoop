package analyzer

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/hoophq/hoop/sidecar/inspect"
)

// RedisBuilder renders a Redis or Valkey command for classification.
type RedisBuilder struct{}

// Protocol implements Builder.
func (RedisBuilder) Protocol() inspect.Protocol { return inspect.Redis }

// Build prefixes the command line with the facts the wire codec derived.
//
// A command line says less than a SQL statement does: `DEL a b` names no
// table and no predicate. What the codec read out of the server's command
// table is what gives a model something to judge, so it goes in the prompt:
// the operation, the keys, and for a script whether every command it runs
// could be named.
func (RedisBuilder) Build(stmt inspect.Statement, maxBytes int) (Content, bool) {
	text := strings.TrimSpace(stmt.Text)
	if text == "" || stmt.Direction == inspect.FromServer {
		return Content{}, false
	}

	var sb strings.Builder
	sb.WriteString("Protocol: redis")
	if command := redisCommand(stmt); command != "" {
		sb.WriteString("\nCommand: ")
		sb.WriteString(command)
	}
	sb.WriteString("\nOperation: ")
	sb.WriteString(string(stmt.Operation))
	if len(stmt.Tables) > 0 {
		sb.WriteString("\nKeys: ")
		sb.WriteString(strings.Join(stmt.Tables, ", "))
	}
	if stmt.Database != "" {
		sb.WriteString("\nDatabase: ")
		sb.WriteString(stmt.Database)
	}
	if script := stmt.Metadata["redis.script"]; script != "" {
		sb.WriteString("\nScript commands: ")
		sb.WriteString(script)
	}
	if stmt.Metadata["redis.via"] == "script" {
		sb.WriteString("\nRuns inside: a Lua script")
	}
	sb.WriteString("\n\n")
	sb.WriteString(Truncate(text, maxBytes))

	return Content{
		Text:     sb.String(),
		CacheKey: redisCacheKey(stmt),
	}, true
}

func redisCommand(stmt inspect.Statement) string {
	command := stmt.Metadata["redis.command"]
	if sub := stmt.Metadata["redis.subcommand"]; sub != "" {
		command += " " + sub
	}
	return command
}

// redisCacheKey hashes what the command is and which keys it names, not the
// values it carries. `SET session:1 ...` and `SET session:2 ...` are one
// shape: the digits of a key are its row id, so they are stripped the way a
// SQL literal is.
//
// A script is its own shape. Its text is code, not a value, and two scripts
// that differ in one call are two statements, so the script's hash is part
// of the key.
func redisCacheKey(stmt inspect.Statement) string {
	h := sha256.New()
	h.Write([]byte(stmt.Protocol))
	h.Write([]byte{0})
	h.Write([]byte(redisCommand(stmt)))
	h.Write([]byte{0})
	h.Write([]byte(stmt.Operation))
	h.Write([]byte{0})
	h.Write([]byte(stmt.Metadata["redis.script_sha"]))
	h.Write([]byte{0})
	h.Write([]byte(stmt.Metadata["redis.via"]))
	for _, key := range stmt.Tables {
		h.Write([]byte{0})
		h.Write([]byte(stripSQLLiterals(key)))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}
