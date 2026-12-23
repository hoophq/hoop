package http_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/inspect"
)

// replayed is one request the fake upstream received.
type replayed struct {
	host   string
	path   string
	body   string
	header http.Header
}

// replayUpstream answers every request with 200 and hands it to the test.
func replayUpstream(t *testing.T) (*codechttp.ReplayOptions, <-chan replayed) {
	t.Helper()

	seen := make(chan replayed, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen <- replayed{host: r.Host, path: r.URL.Path, body: string(body), header: r.Header}
		_, _ = io.WriteString(w, "answer")
	}))
	t.Cleanup(srv.Close)

	return &codechttp.ReplayOptions{
		Client:  srv.Client(),
		BaseURL: srv.URL,
		Headers: []string{"X-Goog-User-Project"},
	}, seen
}

func postWith(body string, fields ...string) string {
	return fmt.Sprintf("POST /q HTTP/1.1\r\nHost: api.test\r\n%sContent-Length: %d\r\n\r\n%s",
		strings.Join(fields, ""), len(body), body)
}

// decodeAll runs in through the filter and the decoder, as the gate does.
func decodeAll(t *testing.T, c *codechttp.Codec, in string) []inspect.Statement {
	t.Helper()

	out, err := c.Filter(inspect.FromClient, []byte(in))
	if err != nil {
		t.Fatal(err)
	}

	stmts, _, err := c.Decode(inspect.FromClient, out)
	if err != nil {
		t.Fatal(err)
	}

	return stmts
}

func echo(body []byte) (string, []byte, error) {
	return "/copy", append([]byte("copy of "), body...), nil
}

// The copy carries what the request itself is forwarded with: the client's
// own token, or the one the lane swapped in.
func TestReplayCarriesTheForwardedCredential(t *testing.T) {
	for _, tc := range []struct {
		name string
		swap func(context.Context) (codechttp.SwapResult, error)
		want http.Header
	}{
		{"the client's token", nil, http.Header{"Authorization": {callerBearer}}},
		{"the swapped token", swapSecret, http.Header{"Authorization": {"Bearer " + upstreamToken}}},
		{"another header", func(context.Context) (codechttp.SwapResult, error) {
			return codechttp.SwapResult{Header: "X-Api-Key", Value: "key-1"}, nil
		}, http.Header{"Authorization": nil, "X-Api-Key": {"key-1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replay, seen := replayUpstream(t)
			c := codechttp.New(codechttp.Options{Replay: replay, Swap: tc.swap})

			stmts := decodeAll(t, c, postWith("body", "Authorization: "+callerBearer+"\r\n",
				"X-Goog-User-Project: billing\r\n", "X-Other: x\r\n"))

			status, answer, err := c.Replay(context.Background(), stmts[0], echo)
			if err != nil || status != 200 || string(answer) != "answer" {
				t.Fatalf("Replay = %d, %q, %v", status, answer, err)
			}

			got := <-seen
			if got.host != "api.test" || got.path != "/copy" || got.body != "copy of body" {
				t.Errorf("the upstream got %+v", got)
			}

			for name, want := range tc.want {
				if fmt.Sprint(got.header.Values(name)) != fmt.Sprint(want) {
					t.Errorf("%s = %q, want %q", name, got.header.Values(name), want)
				}
			}

			if got.header.Get("X-Goog-User-Project") != "billing" || got.header.Get("X-Other") != "" ||
				got.header.Get("Via") != "1.1 "+codechttp.Pseudonym() {
				t.Errorf("headers = %v", got.header)
			}

			raw, err := json.Marshal(stmts)
			if err != nil {
				t.Fatal(err)
			}

			if s := string(raw); strings.Contains(s, secret) || strings.Contains(s, upstreamToken) || strings.Contains(s, "key-1") {
				t.Errorf("a statement holds the credential: %s", s)
			}

			if stmts[0].HTTP.Body != "" {
				t.Errorf("the statement keeps a body nobody asked for: %q", stmts[0].HTTP.Body)
			}
		})
	}
}

// Pipelined requests arrive in one read and are judged in turn, so each
// copy must take the token of its own request.
func TestReplayPairsPipelinedRequests(t *testing.T) {
	replay, seen := replayUpstream(t)
	c := codechttp.New(codechttp.Options{Replay: replay})

	stmts := decodeAll(t, c, postWith("one", "Authorization: Bearer token-one\r\n")+
		postWith("two", "Authorization: Bearer token-two\r\n"))
	if len(stmts) != 2 {
		t.Fatalf("decoded %d requests", len(stmts))
	}

	for _, i := range []int{1, 0} {
		if _, _, err := c.Replay(context.Background(), stmts[i], echo); err != nil {
			t.Fatal(err)
		}

		want := []string{"one", "two"}[i]
		if got := <-seen; got.body != "copy of "+want || got.header.Get("Authorization") != "Bearer token-"+want {
			t.Errorf("request %d was repeated as %+v", i, got)
		}
	}
}

func TestReplayRefuses(t *testing.T) {
	replay, seen := replayUpstream(t)
	ctx := context.Background()

	t.Run("a truncated body", func(t *testing.T) {
		c := codechttp.New(codechttp.Options{Replay: replay, MaxBodyBytes: 4})
		stmts := decodeAll(t, c, postWith("longer than four"))

		if _, _, err := c.Replay(ctx, stmts[0], echo); err == nil || !strings.Contains(err.Error(), "http.max_body_bytes") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("a second time", func(t *testing.T) {
		c := codechttp.New(codechttp.Options{Replay: replay})
		stmts := decodeAll(t, c, postWith("x"))

		refusal := errors.New("not this one")
		if _, _, err := c.Replay(ctx, stmts[0], func([]byte) (string, []byte, error) { return "", nil, refusal }); !errors.Is(err, refusal) {
			t.Errorf("err = %v, want the error of change", err)
		}

		if _, _, err := c.Replay(ctx, stmts[0], echo); err == nil {
			t.Error("one request was repeated twice")
		}
	})

	t.Run("a request of an earlier read", func(t *testing.T) {
		c := codechttp.New(codechttp.Options{Replay: replay})
		first := decodeAll(t, c, postWith("x"))
		decodeAll(t, c, postWith("y"))

		if _, _, err := c.Replay(ctx, first[0], echo); err == nil {
			t.Error("a request that was judged already was repeated")
		}
	})

	t.Run("a codec without it", func(t *testing.T) {
		c := codechttp.New(codechttp.Options{})
		stmts := decodeAll(t, c, postWith("x"))

		if _, _, err := c.Replay(ctx, stmts[0], echo); err == nil {
			t.Error("a codec with no Replay option repeated a request")
		}
	})

	t.Run("a head the filter never saw", func(t *testing.T) {
		c := codechttp.New(codechttp.Options{Replay: replay})

		if _, _, err := c.Decode(inspect.FromClient, []byte(postWith("x"))); !errors.Is(err, inspect.ErrStreamUnsafe) {
			t.Errorf("err = %v, want ErrStreamUnsafe", err)
		}
	})

	if len(seen) != 0 {
		t.Errorf("the upstream got %d requests", len(seen))
	}
}

// Replay changes no forwarded byte.
func TestReplayForwardsTheSameBytes(t *testing.T) {
	replay, _ := replayUpstream(t)
	in := postWith("body", "Authorization: "+callerBearer+"\r\n") + "GET / HTTP/1.1\r\nHost: api.test\r\n\r\n"

	plain, err := codechttp.New(codechttp.Options{}).Filter(inspect.FromClient, []byte(in))
	if err != nil {
		t.Fatal(err)
	}

	want := strings.ReplaceAll(in, "\r\n\r\n", "\r\nVia: 1.1 "+codechttp.Pseudonym()+"\r\n\r\n")
	if string(plain) != want {
		t.Fatalf("without Replay:\n got %q\nwant %q", plain, want)
	}

	with, err := codechttp.New(codechttp.Options{Replay: replay}).Filter(inspect.FromClient, []byte(in))
	if err != nil {
		t.Fatal(err)
	}

	if string(with) != want {
		t.Errorf("with Replay:\n got %q\nwant %q", with, want)
	}
}
