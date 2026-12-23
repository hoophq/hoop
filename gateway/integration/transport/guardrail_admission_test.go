//go:build integration

package transport

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	pb "github.com/hoophq/hoop/common/proto"
	pbagent "github.com/hoophq/hoop/common/proto/agent"
	pbclient "github.com/hoophq/hoop/common/proto/client"
)

// Guardrails do not require a DLP provider. SessionOpenOK precedes proxy
// construction, so this checks gateway admission, not agent enforcement.
func TestGuardedConnectionOpensWithoutProvider(t *testing.T) {
	c := transports()[0] // gateway-side admission; wire-agnostic, gRPC suffices

	connName := uniqueName("guarded")
	agentID, dsn := createAgent(t, uniqueName("agent"))
	postPGConnection(t, connName, agentID)
	createGuardrailForConnection(t, uniqueName("gr"), connectionID(t, connName))
	startAgent(t, c, dsn)
	waitConnectionOnline(t, connName)

	cli, err := c.DialClient(context.Background(), ClientDialConfig{
		Token:          adminToken(t),
		ConnectionName: connName,
		Verb:           pb.ClientVerbConnect,
	})
	if err != nil {
		t.Fatalf("DialClient: %v", err)
	}
	defer cli.Close()

	if err := cli.Send(&pb.Packet{
		Type: pbagent.SessionOpen,
		Spec: map[string][]byte{pb.SpecGatewaySessionID: []byte(uuid.NewString())},
	}); err != nil {
		t.Fatalf("send SessionOpen: %v", err)
	}

	// The guarded session is admitted: the agent replies SessionOpenOK. If the
	// Presidio gate were still present the gateway would instead terminate the
	// stream with FailedPrecondition, which recvUntil surfaces as an error.
	if _, err := recvUntil(cli, 15*time.Second, pbclient.SessionOpenOK); err != nil {
		t.Fatalf("guarded connection was not admitted without a Presidio provider: %v", err)
	}
}
