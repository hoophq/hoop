package http

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/hoophq/hoop/sidecar/inspect"
)

// maxReplayAnswerBytes bounds the answer of one replay.
const maxReplayAnswerBytes = 1 << 20

// ReplayOptions lets a policy evaluator send a changed copy of a request
// to the upstream before the request itself leaves (Codec.Replay).
type ReplayOptions struct {
	// Client reaches the lane's upstream.
	Client *http.Client

	// BaseURL is the scheme and host the replay is posted to, with no
	// path. The Host field is the one the request was forwarded with.
	BaseURL string

	// Headers names the request headers a replay repeats, beside the
	// credential.
	Headers []string
}

// replayHead is what a replay repeats from one forwarded head. header
// holds the credential, so it never leaves the replayer.
type replayHead struct {
	host   string
	header http.Header
}

// replayRequest is one decoded request that can still be replayed.
type replayRequest struct {
	head      replayHead
	body      string
	truncated bool
}

// replayer pairs each forwarded head with the request decoded from it.
//
// The filter queues a head before it forwards it, and the codec decodes
// exactly those heads, in the same order. The pairing is what gives each
// pipelined request its own credential.
type replayer struct {
	opts ReplayOptions

	mu      sync.Mutex
	heads   []replayHead
	pending map[*inspect.HTTPDetail]replayRequest
}

func newReplayer(o *ReplayOptions) *replayer {
	if o == nil {
		return nil
	}

	return &replayer{opts: *o}
}

// queue keeps the head the filter is about to forward: the credential
// fields and the listed headers of req that the lane did not remove, and
// the field the swap wrote.
func (r *replayer) queue(req *http.Request, host string, removed func(name string) bool, swapped SwapResult) error {
	header := http.Header{}

	for _, name := range append([]string{defaultSwapHeader}, r.opts.Headers...) {
		if values := req.Header.Values(name); len(values) > 0 && !removed(name) {
			header[http.CanonicalHeaderKey(name)] = slices.Clone(values)
		}
	}

	if swapped.Value != "" {
		header.Set(swapped.header(), swapped.Value)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.heads) >= maxHeldCredentials {
		return fmt.Errorf("%w: %d requests were forwarded and never decoded; refusing to hold more",
			inspect.ErrStreamUnsafe, maxHeldCredentials)
	}

	r.heads = append(r.heads, replayHead{host: host, header: header})

	return nil
}

// store makes the requests of one decode the ones that can be replayed,
// and drops their bodies unless keepBodies is set. The requests of the
// decode before were judged by now, so their credentials go.
func (r *replayer) store(stmts []inspect.Statement) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	clear(r.pending)

	for i := range stmts {
		d := stmts[i].HTTP
		if d == nil || d.WebSocket != nil || d.StatusCode != 0 {
			continue
		}

		if len(r.heads) == 0 {
			return fmt.Errorf("%w: a request reached the codec without passing the filter that reads its head",
				inspect.ErrStreamUnsafe)
		}

		if r.pending == nil {
			r.pending = map[*inspect.HTTPDetail]replayRequest{}
		}

		r.pending[d] = replayRequest{head: r.heads[0], body: d.Body, truncated: d.BodyTruncated}
		r.heads[0] = replayHead{}
		r.heads = r.heads[1:]
	}

	return nil
}

func (r *replayer) take(d *inspect.HTTPDetail) (replayRequest, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	req, ok := r.pending[d]
	delete(r.pending, d)

	return req, ok
}

// Replay posts a changed copy of stmt's request to the upstream, with the
// credential that request is forwarded with. No error holds a header value.
func (c *Codec) Replay(ctx context.Context, stmt inspect.Statement,
	change func(body []byte) (path string, out []byte, err error)) (status int, answer []byte, err error) {
	if c.replay == nil {
		return 0, nil, errors.New("this listener repeats no request")
	}

	kept, ok := c.replay.take(stmt.HTTP)
	if !ok {
		return 0, nil, errors.New("the request is not one this connection can repeat")
	}

	if kept.truncated {
		return 0, nil, errors.New("the request body is larger than http.max_body_bytes; raise it")
	}

	path, out, err := change([]byte(kept.body))
	if err != nil {
		return 0, nil, err
	}

	return c.replay.send(ctx, kept.head, path, out)
}

func (r *replayer) send(ctx context.Context, head replayHead, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.opts.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, errors.New("the copy of the request has no valid address")
	}

	req.Host = head.host
	req.Header = head.header
	req.Header.Set("Content-Type", "application/json")
	// The loop guard of via.go: a copy routed back into this sidecar is
	// refused as the request itself is.
	req.Header.Set("Via", "1.1 "+pseudonym)

	resp, err := r.opts.Client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("the upstream did not answer: %w", err)
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxReplayAnswerBytes+1))
	if err != nil {
		return 0, nil, fmt.Errorf("the upstream's answer was cut short: %w", err)
	}

	if len(answer) > maxReplayAnswerBytes {
		return 0, nil, errors.New("the upstream's answer is larger than 1 MiB")
	}

	return resp.StatusCode, answer, nil
}

// dropBodies removes the request bodies the lane captured only to replay
// them, so they reach neither the audit trail nor an analyzer.
func dropBodies(stmts []inspect.Statement) {
	for i := range stmts {
		if d := stmts[i].HTTP; d != nil && d.StatusCode == 0 {
			d.Body, d.BodyTruncated = "", false
		}
	}
}

// queueReplay hands the head being forwarded to the replayer; a lane that
// replays nothing keeps nothing.
func (f *viaFilter) queueReplay(req *http.Request, swapped SwapResult) error {
	if f.replay == nil {
		return nil
	}

	host := req.Host
	if f.origin != nil {
		host = f.origin.Host
	}

	removed := func(name string) bool {
		return (f.auth != nil && strings.EqualFold(name, f.auth.header)) ||
			(f.swap != nil && swapped.drops(name))
	}

	return f.replay.queue(req, host, removed, swapped)
}
