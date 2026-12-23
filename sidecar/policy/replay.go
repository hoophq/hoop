package policy

import (
	"context"

	"github.com/hoophq/hoop/sidecar/inspect"
)

// Replayer sends a changed copy of the request under judgment to the
// lane's upstream, with the credential that request carries. The
// credential stays in the codec.
type Replayer interface {
	// Replay gives change the body of stmt's request and posts what it
	// returns. An error of change comes back wrapped, with nothing sent.
	// A request is replayed once.
	Replay(ctx context.Context, stmt inspect.Statement,
		change func(body []byte) (path string, out []byte, err error)) (status int, answer []byte, err error)
}
