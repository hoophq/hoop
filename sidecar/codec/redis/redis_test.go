package redis_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/hoophq/hoop/sidecar/codec/redis"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/proxy"
)

func TestRegistryBuildsFullRedisCodec(t *testing.T) {
	insp, err := inspect.New(inspect.Redis)
	if err != nil {
		t.Fatalf("inspect.New: %v", err)
	}
	codec := insp.Codec()
	if codec.Protocol() != inspect.Redis {
		t.Fatalf("protocol = %q", codec.Protocol())
	}
	if _, ok := codec.(gate.Duplex); !ok {
		t.Fatal("the Redis codec did not declare shared bidirectional state; replies pair with commands by order alone")
	}
	if _, ok := codec.(gate.Reframer); !ok {
		t.Fatal("the Redis codec did not expose response masking")
	}
	if _, ok := codec.(gate.DenyFramer); !ok {
		t.Fatal("the Redis codec renders no deny frame; a denial would be a bare close")
	}
	if !gate.MaskSupported(inspect.Redis) {
		t.Fatal("the Redis registration is not reported as mask-capable")
	}
}

// emailMasker stands in for the PII engine: it redacts a value holding an at
// sign, and every value of the column card_number.
type emailMasker struct{}

func (emailMasker) Mask(data []byte) ([]byte, []string, int) { return data, nil, 0 }

func (emailMasker) MaskCell(column string, value []byte) ([]byte, []string, int) {
	switch {
	case column == "card_number":
		return []byte("[CARD]"), []string{"CREDIT_CARD"}, 1
	case bytes.Contains(value, []byte("@")):
		return []byte("[EMAIL]"), []string{"EMAIL_ADDRESS"}, 1
	}
	return value, nil, 0
}

// The whole lane: a client library's bytes through the relay to a server
// that answers in RESP, with a rule and a masker in between.
func TestLaneDeniesAndMasksEndToEnd(t *testing.T) {
	upstream := newFakeRedis(t)
	rules, err := policy.NewRules([]policy.Rule{{
		Name:     "no-dangerous-commands",
		Type:     policy.MatchMetadata,
		Metadata: map[string][]string{"redis.category.dangerous": {"true"}},
		Message:  "administrative commands are not permitted through this lane",
	}})
	if err != nil {
		t.Fatalf("NewRules: %v", err)
	}
	srv, err := proxy.NewServer(proxy.Config{
		Listen:     "127.0.0.1:0",
		Upstream:   upstream.addr(),
		Protocol:   inspect.Redis,
		Connection: "cache",
		Policy:     rules,
		Masker:     emailMasker{},
		DenyWriter: proxy.ProtocolDenyWriter{},
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() { cancel(); srv.Close() })
	deadline := time.Now().Add(2 * time.Second)
	for srv.Addr() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if srv.Addr() == nil {
		t.Fatal("server did not bind")
	}

	c := dial(t, srv.Addr().String())

	if got := c.do("HSET", "user:1", "name", "Ada", "email", "ada@example.com", "card_number", "4111111111111111"); got != ":3\r\n" {
		t.Fatalf("HSET = %q", got)
	}
	// The field names survive, the values the masker knows do not: by
	// entity for email, by column for card_number.
	want := "*6\r\n$4\r\nname\r\n$3\r\nAda\r\n$5\r\nemail\r\n$7\r\n[EMAIL]\r\n$11\r\ncard_number\r\n$6\r\n[CARD]\r\n"
	if got := c.do("HGETALL", "user:1"); got != want {
		t.Fatalf("HGETALL through the lane:\n got %q\nwant %q", got, want)
	}

	// A pipeline: three commands in one write, three replies in order.
	c.send("SET", "greeting", "hello")
	c.send("SET", "contact", "ada@example.com")
	c.send("GET", "contact")
	if got := c.read(3); got != "+OK\r\n+OK\r\n$7\r\n[EMAIL]\r\n" {
		t.Fatalf("pipelined replies = %q", got)
	}

	// The denial is the server's own permission error, and the command
	// never reaches the server.
	c.send("FLUSHALL")
	line, err := c.r.ReadString('\n')
	if err != nil {
		t.Fatalf("no deny frame before the close: %v", err)
	}
	if line != "-NOPERM administrative commands are not permitted through this lane\r\n" {
		t.Fatalf("deny frame = %q", line)
	}
	if _, err := c.r.ReadByte(); err == nil {
		t.Fatal("the connection stayed open after a denial")
	}
	time.Sleep(50 * time.Millisecond)
	if seen := upstream.commands(); slices.Contains(seen, "FLUSHALL") {
		t.Fatalf("the denied command reached the server: %v", seen)
	}

	// A script cannot carry the same command past the rule.
	c = dial(t, srv.Addr().String())
	c.send("EVAL", "return redis.call('FLUSHALL')", "0")
	if line, _ := c.r.ReadString('\n'); !strings.HasPrefix(line, "-NOPERM ") {
		t.Fatalf("FLUSHALL inside a script was not denied: %q", line)
	}
	time.Sleep(50 * time.Millisecond)
	if seen := upstream.commands(); slices.Contains(seen, "EVAL") {
		t.Fatalf("the denied script reached the server: %v", seen)
	}

	// The server stored what the client sent: masking is on the way out.
	if got := upstream.get("contact"); got != "ada@example.com" {
		t.Fatalf("the server holds %q; requests must not be masked", got)
	}
}

type client struct {
	t *testing.T
	c net.Conn
	r *bufio.Reader
}

func dial(t *testing.T, addr string) *client {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return &client{t: t, c: c, r: bufio.NewReader(c)}
}

func (c *client) send(args ...string) {
	c.t.Helper()
	var b bytes.Buffer
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, arg := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(arg), arg)
	}
	if _, err := c.c.Write(b.Bytes()); err != nil {
		c.t.Fatalf("write %v: %v", args, err)
	}
}

func (c *client) do(args ...string) string {
	c.t.Helper()
	c.send(args...)
	return c.read(1)
}

// read returns the raw bytes of n replies.
func (c *client) read(n int) string {
	c.t.Helper()
	var out strings.Builder
	for range n {
		if err := copyValue(c.r, &out); err != nil {
			c.t.Fatalf("read reply: %v (got %q)", err, out.String())
		}
	}
	return out.String()
}

// copyValue copies one RESP2 value from r to w.
func copyValue(r *bufio.Reader, w io.StringWriter) error {
	line, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	w.WriteString(line)
	switch line[0] {
	case '$':
		n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
		if err != nil || n < 0 {
			return err
		}
		body := make([]byte, n+2)
		if _, err := io.ReadFull(r, body); err != nil {
			return err
		}
		w.WriteString(string(body))
	case '*':
		n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
		if err != nil {
			return err
		}
		for range n {
			if err := copyValue(r, w); err != nil {
				return err
			}
		}
	}
	return nil
}

// fakeRedis answers the handful of commands the test sends, in RESP2, and
// remembers every command name it received.
type fakeRedis struct {
	ln      net.Listener
	mu      sync.Mutex
	seen    []string
	strings map[string]string
	hashes  map[string][]string
}

func newFakeRedis(t *testing.T) *fakeRedis {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("upstream listen: %v", err)
	}
	f := &fakeRedis{ln: ln, strings: map[string]string{}, hashes: map[string][]string{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeRedis) addr() string { return f.ln.Addr().String() }

func (f *fakeRedis) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seen)
}

func (f *fakeRedis) get(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.strings[key]
}

func (f *fakeRedis) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	for {
		args, err := readArgs(r)
		if err != nil {
			return
		}
		if _, err := io.WriteString(c, f.answer(args)); err != nil {
			return
		}
	}
}

func (f *fakeRedis) answer(args []string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := strings.ToUpper(args[0])
	f.seen = append(f.seen, name)
	switch name {
	case "SET":
		f.strings[args[1]] = args[2]
		return "+OK\r\n"
	case "GET":
		v, ok := f.strings[args[1]]
		if !ok {
			return "$-1\r\n"
		}
		return fmt.Sprintf("$%d\r\n%s\r\n", len(v), v)
	case "HSET":
		f.hashes[args[1]] = append(f.hashes[args[1]], args[2:]...)
		return fmt.Sprintf(":%d\r\n", (len(args)-2)/2)
	case "HGETALL":
		var b strings.Builder
		fmt.Fprintf(&b, "*%d\r\n", len(f.hashes[args[1]]))
		for _, v := range f.hashes[args[1]] {
			fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(v), v)
		}
		return b.String()
	}
	return "+OK\r\n"
}

func readArgs(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, n)
	for range n {
		head, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		size, err := strconv.Atoi(strings.TrimSpace(head[1:]))
		if err != nil {
			return nil, err
		}
		body := make([]byte, size+2)
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, err
		}
		args = append(args, string(body[:size]))
	}
	return args, nil
}
