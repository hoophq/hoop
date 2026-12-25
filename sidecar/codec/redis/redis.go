// Package redis registers the Redis codec with the inspect registry. It
// serves Valkey too: the two servers speak one wire protocol, RESP.
//
// The codec itself lives in github.com/hoophq/libhoop/v2/codec/redis. This
// package is the seam between the repositories: libhoop is a leaf and cannot
// import sidecar to register itself.
//
// Nothing is injected here. RESP commands are not SQL, so the codec does not
// take the classifier: it reads a command's operation and keys from the
// server's own command table, which libhoop generates from the Valkey source
// tree.
package redis

import (
	"github.com/hoophq/hoop/sidecar/inspect"
	codecredis "github.com/hoophq/libhoop/v2/codec/redis"
)

// New builds one stateful Redis codec per connection. Replies pair with
// commands by order alone, so the state is the connection's queue of
// commands in flight and must never be shared.
func New() inspect.Codec { return codecredis.New(codecredis.Options{}) }

func init() {
	inspect.Register(func() inspect.Codec { return New() })
}
