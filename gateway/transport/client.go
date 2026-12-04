package transport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/hoophq/libhoop/redactor"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/apiutils"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/common/grpc"
	"github.com/hoophq/hoop/common/log"
	pb "github.com/hoophq/hoop/common/proto"
	pbagent "github.com/hoophq/hoop/common/proto/agent"
	pbclient "github.com/hoophq/hoop/common/proto/client"
	pbgateway "github.com/hoophq/hoop/common/proto/gateway"
	"github.com/hoophq/hoop/gateway/analytics"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/federation"
	"github.com/hoophq/hoop/gateway/guardrails"
	"github.com/hoophq/hoop/gateway/idp"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/proxyproto/grpckey"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/transport/connectionrequests"
	transportext "github.com/hoophq/hoop/gateway/transport/extensions"
	accessrequestinterceptor "github.com/hoophq/hoop/gateway/transport/interceptors/accessrequest"
	pluginslack "github.com/hoophq/hoop/gateway/transport/plugins/slack"
	plugintypes "github.com/hoophq/hoop/gateway/transport/plugins/types"
	"github.com/hoophq/hoop/gateway/transport/streamclient"
	"github.com/hoophq/hoop/gateway/transport/usertoken"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
)

// federationResolveTimeout caps the SessionOpen-time blocking call to the
// federation service. Tight by design: we'd rather fail-closed than hang
// MCP clients waiting on a stuck cloud-side credential mint. The custom
// runbook hook has its own (longer) timeout managed by transportsystem.
const federationResolveTimeout = 30 * time.Second

// mcpOAuthResolveTimeout caps the SessionOpen-time grant refresh. It exceeds
// the token-endpoint timeout inside the service because the call may also wait
// on the grant's row lock while another replica refreshes the same credential
// — that wait ends with a token already renewed, so it is worth sitting
// through.
const mcpOAuthResolveTimeout = 45 * time.Second

func requestProxyConnection(stream *streamclient.ProxyStream) error {
	pctx := stream.PluginContext()
	if !stream.IsAgentOnline() {
		log.With("user", pctx.UserEmail, "agentname", pctx.AgentName, "connection", pctx.ConnectionName).
			Infof("requesting connection with remote agent")
		err := connectionrequests.RequestProxyConnection(connectionrequests.Info{
			OrgID:          pctx.GetOrgID(),
			AgentID:        pctx.AgentID,
			AgentMode:      pctx.AgentMode,
			ConnectionName: pctx.ConnectionName,
			SID:            pctx.SID,
		})
		switch err {
		case connectionrequests.ErrConnTimeout:
			if err := stream.ContextCauseError(); err != nil {
				log.With("user", pctx.UserEmail, "agentname", pctx.AgentName, "connection", pctx.ConnectionName).
					Infof("timeout requesting connection with agent, reason=%v", err)
				return err
			}
			log.With("user", pctx.UserEmail, "agentname", pctx.AgentName, "connection", pctx.ConnectionName).Infof("agent offline")
			return pb.ErrAgentOffline
		case nil:
			log.With("user", pctx.UserEmail, "agentname", pctx.AgentName, "connection", pctx.ConnectionName).Infof("connection established with agent")
		default:
			log.With("user", pctx.UserEmail, "agentname", pctx.AgentName, "connection", pctx.ConnectionName).
				Warnf("failed to establish connection with agent, reason=%v", err)
			return status.Errorf(codes.Aborted, "%s", err.Error())
		}
	}
	return nil
}

func (s *Server) subscribeClient(stream *streamclient.ProxyStream) (err error) {
	clientVerb := stream.GetMeta("verb")
	clientOrigin := stream.GetMeta("origin")
	pctx := stream.PluginContext()
	tokenVerifier, _, err := idp.NewUserInfoTokenVerifierProvider()
	if err != nil {
		log.Errorf("failed to load IDP provider: %v", err)
		return err
	}

	if err := requestProxyConnection(stream); err != nil {
		closeRefusedSession(pctx.OrgID, pctx.UserID, pctx.ConnectionName, stream.GetMeta, err)
		return err
	}

	if err := validateConnectionType(clientVerb, pctx); err != nil {
		closeRefusedSession(pctx.OrgID, pctx.UserID, pctx.ConnectionName, stream.GetMeta, err)
		return err
	}

	if err := stream.Save(); err != nil {
		log.With("connection", pctx.ConnectionName).Error(err)
		return err
	}
	// The webapp client must keep the stream open to be able
	// to process packets when the grpc client disconnects.
	// The stream will be closed when receiving a SessionClose packet
	// from the agent or when the stream process manager closes it.
	if clientOrigin == pb.ConnectionOriginClient {
		// Machine-identity and API-key sessions reach this path with the same client origin
		// but have no IDP-issued user token to poll — skip polling for them.
		if pctx.IdentityType != plugintypes.IdentityTypeMachine &&
			pctx.IdentityType != plugintypes.IdentityTypeAPIKey {
			usertoken.PollingUserToken(stream.Context(), func(cause error) {
				_ = stream.Close(cause)
			}, tokenVerifier, pctx.UserID)
		}

		// defer inside a function will bind any returned error
		defer func() { stream.Close(err) }()
	}
	eventName := analytics.EventGrpcExec
	if clientVerb == pb.ClientVerbConnect {
		eventName = analytics.EventGrpcConnect
	}
	var cmdEntrypoint string
	if len(pctx.ConnectionCommand) > 0 {
		cmdEntrypoint = pctx.ConnectionCommand[0]
	}

	userAgent := apiutils.NormalizeUserAgent(func(key string) []string {
		return []string{stream.GetMeta("user-agent")}
	})
	trackClient := analytics.New()
	defer trackClient.Close()
	trackClient.Track(pctx.UserID, eventName, map[string]any{
		"org-id":                pctx.OrgID,
		"license-type":          pctx.OrgLicenseType,
		"connection-name":       pctx.ConnectionName,
		"connection-type":       pctx.ConnectionType,
		"connection-subtype":    pctx.ConnectionSubType,
		"connection-entrypoint": cmdEntrypoint,
		"client-version":        stream.GetMeta("version"),
		"platform":              stream.GetMeta("platform"),
		"user-agent":            userAgent,
		"origin":                clientOrigin,
		"verb":                  clientVerb,
	})

	logAttrs := []any{"sid", pctx.SID, "connection", pctx.ConnectionName,
		"agent-name", pctx.AgentName, "mode", pctx.AgentMode, "ua", userAgent}
	log.With(logAttrs...).Infof("proxy connected: %v", stream)
	defer func() { log.With(logAttrs...).Infof("proxy disconnected, reason=%v", err) }()
	return s.listenClientMessages(stream)
}

func (s *Server) listenClientMessages(stream *streamclient.ProxyStream) error {
	pctx := stream.PluginContext()
	// Connect refuses unknown verbs; any verb but connect and plain-exec still gets the check.
	execOnly := pctx.ClientVerb != pb.ClientVerbConnect && pctx.ClientVerb != pb.ClientVerbPlainExec &&
		!isGatewayProxyStream(stream)
	recvCh := grpc.NewStreamRecv(stream.Context(), stream)
	for {
		var dstream *grpc.DataStream
		var ok bool
		select {
		case <-stream.Context().Done():
			return stream.ContextCauseError()
		case <-pctx.Context.Done():
			return status.Error(codes.Aborted, "session ended, reached connection duration")
		case dstream, ok = <-recvCh:
			if !ok {
				// Channel was closed, stream ended
				return io.EOF
			}
		}

		// receive data from stream channel
		pkt, err := dstream.Recv()
		if err != nil {
			if err == io.EOF {
				return err
			}
			if status, ok := status.FromError(err); ok && status.Code() == codes.Canceled {
				return err
			}
			log.Warnf("received error from client, err=%v", err)
			return status.Errorf(codes.Internal, "internal error, failed receiving client packet")
		}

		// do not process any system packets issued by the user
		if handled := handleSystemPacketRequests(pkt.Type); handled {
			continue
		}

		// The access rule comes from the client's verb. A proxy packet on an
		// exec stream would skip the jit rule (ENG-766).
		if execOnly && !isExecPacket(pkt.Type) {
			log.With("sid", pctx.SID, "connection", pctx.ConnectionName).
				Warnf("refused packet %v on an exec session", pkt.Type)
			err := status.Errorf(codes.PermissionDenied, "packet type %v is not allowed on an exec session", pkt.Type)
			// subscribeClient closes only client-origin streams on return.
			_ = stream.Close(err)
			return err
		}

		if pkt.Spec == nil {
			pkt.Spec = make(map[string][]byte)
		}
		pkt.Spec[pb.SpecGatewaySessionID] = []byte(pctx.SID)
		shouldProcessClientPacket := true

		// Review check
		connectResponse, err := accessrequestinterceptor.OnReceive(pctx, pkt)
		if err != nil {
			log.With("sid", pctx.SID).Errorf("access request interceptor error: %v", err)
			return status.Errorf(codes.Internal, "%s", err.Error())
		}
		if connectResponse != nil {
			if connectResponse.Context != nil {
				pctx.Context = connectResponse.Context
			}
			if connectResponse.ClientPacket != nil {
				// propagate the review state to the stream
				// to avoid clearing the state of the session on a disconnect
				stream.SetReviewed()
				_ = stream.Send(connectResponse.ClientPacket)
				shouldProcessClientPacket = false
			}
		}

		connectResponse, err = stream.PluginExecOnReceive(pctx, pkt)
		switch v := err.(type) {
		case *plugintypes.InternalError:
			if v.HasInternalErr() {
				log.With("sid", pctx.SID).Errorf("plugin rejected packet, %v", v.FullErr())
			}
			return status.Errorf(codes.Internal, "%s", err.Error())
		case nil: // noop
		default:
			return status.Errorf(codes.Internal, "%s", err.Error())
		}

		// this function must deperecate the plugin system above
		if err := handleExtensionOnReceive(pctx, pkt); err != nil {
			log.With("sid", pctx.SID).Warn(err)
			return err
		}

		if connectResponse != nil {
			if connectResponse.Context != nil {
				pctx.Context = connectResponse.Context
			}
			if connectResponse.ClientPacket != nil {
				// propagate the review state to the stream
				// to avoid clearing the state of the session on a disconnect
				stream.SetReviewed()
				_ = stream.Send(connectResponse.ClientPacket)
				shouldProcessClientPacket = false
			}
		}
		if shouldProcessClientPacket {
			err = s.processClientPacket(stream, pkt, pctx)
			if err != nil {
				log.With("sid", pctx.SID, "agent-id", pctx.AgentID).Warnf("failed processing client packet, err=%v", err)
				return status.Errorf(codes.FailedPrecondition, "%s", err.Error())
			}
		}
	}
}

func handleExtensionOnReceive(pctx plugintypes.Context, pkt *pb.Packet) error {
	extContext := transportext.Context{
		OrgID:                               pctx.OrgID,
		SID:                                 pctx.SID,
		AgentID:                             pctx.AgentID,
		ConnectionName:                      pctx.ConnectionName,
		ConnectionType:                      pctx.ConnectionType,
		ConnectionSubType:                   pctx.ConnectionSubType,
		ConnectionEnvs:                      pctx.ConnectionSecret,
		ConnectionJiraTransitionNameOnClose: pctx.ConnectionJiraTransitionNameOnClose,
		ConnectionJiraSkipTransitionOnNonZeroExitCode: pctx.ConnectionJiraSkipTransitionOnNonZeroExitCode,
		ConnectionReviewers:                           pctx.ConnectionReviewers,
		UserEmail:                                     pctx.UserEmail,
		Verb:                                          pctx.ClientVerb,
	}

	return transportext.OnReceive(extContext, pkt)
}

func getGuardRailsRulesForConnection(pctx *plugintypes.Context) (json.RawMessage, error) {
	connGuardRailRules, err := services.GetGuardRailRulesForConnection(pctx.OrgID, pctx.ConnectionName)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed obtaining guard rail rules, err=%v", err)
	}
	return encodeGuardRailRules(connGuardRailRules)
}

// encodeGuardRailRules turns the connection's stored guardrail rules into the
// JSON payload shipped to the agent (AgentConnectionParams.GuardRailRules).
// It returns nil — meaning "no guardrails" — when the connection has no rules
// to enforce. Emptiness MUST be judged by rule count, not slice nil-ness:
// services.GetGuardRailRulesForConnection fabricates "[]" (JSON empty array)
// rule sets for connections without guardrails, and json.Unmarshal turns "[]"
// into an empty NON-nil slice. A nil-ness check made every ruleless
// connection look guarded, which the fail-closed admission check (DEP-48)
// then refused for connection types without guardrail enforcement.
func configuredGuardRailRules(rules []guardrails.DataRules) []guardrails.DataRules {
	n := 0
	for _, rule := range rules {
		if len(rule.Items) == 0 {
			continue
		}
		rules[n] = rule
		n++
	}
	return rules[:n]
}

func encodeGuardRailRules(connGuardRailRules *models.ConnectionGuardRailRules) (json.RawMessage, error) {
	if connGuardRailRules == nil {
		return nil, nil
	}

	var inputRules, outputRules []guardrails.DataRules
	var err error

	// decode input rules
	if connGuardRailRules.GuardRailInputRules != nil {
		if inputRules, err = guardrails.Decode(connGuardRailRules.GuardRailInputRules); err != nil {
			return nil, status.Errorf(codes.Internal, "failed decoding guard rail input rules, err=%v", err)
		}
	}

	// decode output rules
	if connGuardRailRules.GuardRailOutputRules != nil {
		if outputRules, err = guardrails.Decode(connGuardRailRules.GuardRailOutputRules); err != nil {
			return nil, status.Errorf(codes.Internal, "failed decoding guard rail output rules, err=%v", err)
		}
	}

	inputRules = configuredGuardRailRules(inputRules)
	outputRules = configuredGuardRailRules(outputRules)
	if len(inputRules) == 0 && len(outputRules) == 0 {
		return nil, nil
	}

	// marshal rules to json
	guardRailRulesJsonData, err := json.Marshal(struct {
		InputRules  []guardrails.DataRules `json:"input_rules"`
		OutputRules []guardrails.DataRules `json:"output_rules"`
	}{
		InputRules:  inputRules,
		OutputRules: outputRules,
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed marshaling guard rail rules, err=%v", err)
	}

	return guardRailRulesJsonData, nil
}

// Guardrail enforcement admission is NOT checked here. The authoritative
// fail-closed check (DEP-48) lives in libhoop at proxy construction: native
// proxies without a guardrail evaluation path (mysql, mongodb, ssm, raw tcp)
// refuse guarded sessions at the agent, at the point of enforcement. Gateways
// and agents are upgraded together, so a gateway-side duplicate of that list
// would only drift (it did: DEP-48 → #1611 → the mysql/mongodb web terminal
// regression).
//
// MSSQL is no longer in that fail-closed list: its native proxy evaluates INPUT
// guardrails (DEP-69), and refuses at construction when only output rules are
// configured (which it cannot enforce). There is no gateway-side knob — native
// MSSQL enforcement is driven purely by whether the connection has guardrail
// rules configured, exactly like Postgres and MySQL.

func getAnalyzerMetricsRulesForConnection() (json.RawMessage, error) {
	rules := []redactor.DataMaskingEntityData{
		{
			SupportedEntityTypes: []redactor.SupportedEntityTypesEntry{
				{
					EntityTypes: []string{"PERSON", "PHONE_NUMBER", "LOCATION", "EMAIL_ADDRESS"},
				},
			},
		},
	}

	analyzerMetricsRulesJsonData, err := json.Marshal(rules)
	if err != nil {
		return nil, err
	}

	return analyzerMetricsRulesJsonData, nil
}

// agentEnforcesAIAnalysis reports whether the agent classifies and enforces AI
// risk analysis inline for a connection type.
//
// Only these types carry an analyzer through to the agent. Every other type
// either has no inline analysis at all or is analyzed gateway-side on the exec
// path, where the whole script is classified once before the session starts.
//
//   - httpproxy / kubernetes: one verdict per proxied HTTP request.
//   - mcpproxy: one verdict per MCP tool call, produced by a stage of the MCP
//     inspection pipeline (agent/controller/mcpproxy_aianalyzer.go). The unit
//     analyzed is the tool name plus its arguments, not an HTTP request line —
//     every MCP call is a POST to the same path.
func agentEnforcesAIAnalysis(connType pb.ConnectionType) bool {
	switch connType {
	case pb.ConnectionTypeHttpProxy, pb.ConnectionTypeKubernetes, pb.ConnectionTypeMcpProxy:
		return true
	}
	return false
}

// getAISessionAnalyzerParams resolves the per-connection AI session analyzer
// configuration shipped to the agent so it can classify and enforce requests
// inline.
//
// It returns (nil, nil) — analysis disabled — when:
//   - the experimental.http_session_analyzer flag is off for the org,
//   - the connection is not one the agent analyzes inline (the HTTP-family
//     types and mcpproxy; DB/exec analysis runs gateway-side),
//   - the connection has no analyzer rule (the feature is opt-in), or
//   - no AI provider is configured for the org (can't analyze without one).
func getAISessionAnalyzerParams(pctx *plugintypes.Context) (*pb.AISessionAnalyzerParams, error) {
	if !featureflag.IsEnabled(pctx.OrgID, "experimental.http_session_analyzer") {
		return nil, nil
	}
	if !agentEnforcesAIAnalysis(pctx.ProtoConnectionType()) {
		return nil, nil
	}

	orgID, err := uuid.Parse(pctx.OrgID)
	if err != nil {
		return nil, fmt.Errorf("invalid org id %q: %w", pctx.OrgID, err)
	}

	rule, err := models.GetAISessionAnalyzerRuleByConnection(models.DB, orgID, pctx.ConnectionName)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed obtaining ai session analyzer rule: %w", err)
	}

	provider, err := models.GetAIProvider(orgID, models.AISessionAnalyzerFeature)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.With("sid", pctx.SID, "connection", pctx.ConnectionName).
				Warnf("ai session analyzer rule %q is configured but no ai provider is set; skipping analysis", rule.Name)
			return nil, nil
		}
		return nil, fmt.Errorf("failed obtaining ai provider: %w", err)
	}
	// The agent cannot sign requests to the model Hoop hosts: no released
	// agent knows the hoop provider. The gateway paths use it; this one skips.
	if provider.Provider == models.AIProviderHoop {
		log.With("sid", pctx.SID, "connection", pctx.ConnectionName).
			Warnf("ai session analyzer rule %q is skipped on this connection: the agent cannot use the Hoop-hosted model", rule.Name)
		return nil, nil
	}

	params := &pb.AISessionAnalyzerParams{
		RuleName:         rule.Name,
		Provider:         provider.Provider,
		Model:            provider.Model,
		LowRiskAction:    string(rule.RiskEvaluation.Tier(models.RiskLevelKeyLow).Action),
		MediumRiskAction: string(rule.RiskEvaluation.Tier(models.RiskLevelKeyMedium).Action),
		HighRiskAction:   string(rule.RiskEvaluation.Tier(models.RiskLevelKeyHigh).Action),
	}
	if provider.ApiUrl != nil {
		params.APIURL = *provider.ApiUrl
	}
	if provider.ApiKey != nil {
		params.APIKey = *provider.ApiKey
	}
	if rule.CustomPrompt != nil {
		params.CustomPrompt = *rule.CustomPrompt
	}
	return params, nil
}

func (s *Server) processClientPacket(stream *streamclient.ProxyStream, pkt *pb.Packet, pctx plugintypes.Context) error {
	switch pb.PacketType(pkt.Type) {
	case pbagent.SessionOpen:
		dlpProvider := s.AppConfig.DlpProvider()
		spec := map[string][]byte{
			pb.SpecGatewaySessionID: []byte(pctx.SID),
			pb.SpecConnectionType:   pb.ToConnectionType(pctx.ConnectionType, pctx.ConnectionSubType).Bytes(),
		}

		// The injection of these credentials via spec item are DEPRECATED in flavor of
		// propagating these values in the AgentConnectionParams
		// It should be kept for compatibility with older agents (< 1.35.11)
		if jsonCred := s.AppConfig.GcpDLPJsonCredentials(); jsonCred != "" {
			spec[pb.SpecAgentGCPRawCredentialsKey] = []byte(jsonCred)
		}

		if dlpProvider != "" {
			spec[pb.SpecAgentDlpProvider] = []byte(dlpProvider)
		}

		if msPresidioAnalyzerURL := s.AppConfig.MSPresidioAnalyzerURL(); msPresidioAnalyzerURL != "" {
			spec[pb.SpecAgentMSPresidioAnalyzerURL] = []byte(msPresidioAnalyzerURL)
		}

		if msPresidioAnonymizerURL := s.AppConfig.MSPresidioAnomymizerURL(); msPresidioAnonymizerURL != "" {
			spec[pb.SpecAgentMSPresidioAnonymizerURL] = []byte(msPresidioAnonymizerURL)
		}

		if !stream.IsAgentOnline() {
			spec[pb.SpecClientExecArgsKey] = pkt.Spec[pb.SpecClientExecArgsKey]
			_ = stream.Send(&pb.Packet{
				Type: pbclient.SessionOpenAgentOffline,
				Spec: spec,
			})
			return pb.ErrAgentOffline
		}

		// Data-masking rule sets apply to providers that understand entity
		// type selections and custom entity types: mspresidio (service) and
		// alcatraz (in-process pattern engine).
		var entityTypesJsonData json.RawMessage
		if provider := dlpProvider; provider == "mspresidio" || provider == "alcatraz" {
			var err error
			entityTypesJsonData, err = services.GetDataMaskingRulesForConnection(pctx.OrgID, pctx.ConnectionName)
			if err != nil {
				log.With("sid", pctx.SID, "connection-id", pctx.ConnectionID).Errorf("failed getting data masking entity types, err=%v", err)
				return status.Errorf(codes.Internal, "failed obtaining data masking entity types, err=%v", err)
			}
		}

		// override the entrypoint of the connection command
		if pctx.ClientVerb == pb.ClientVerbPlainExec {
			connectionCommandJSON, ok := pkt.Spec[pb.SpecConnectionCommand]
			if ok {
				var connectionCommand []string
				if err := json.Unmarshal(connectionCommandJSON, &connectionCommand); err != nil {
					log.With("sid", pctx.SID).Errorf("failed decoding connection command override, err=%v", err)
					return status.Errorf(codes.Internal, "failed decoding connection command override, err=%v", err)
				}
				pctx.ConnectionCommand = connectionCommand
			}
		}

		infoTypes := stream.GetRedactInfoTypes()
		if pctx.ClientVerb == pb.ClientVerbPlainExec {
			infoTypes = nil // do not redact info types for plain exec
			entityTypesJsonData = nil
		}

		analyzerMetricsRulesJsonData, err := getAnalyzerMetricsRulesForConnection()
		if err != nil {
			log.With("sid", pctx.SID, "connection", pctx.ConnectionName).Errorf("failed getting analyzer metrics rules, err=%v", err)
			return status.Errorf(codes.Internal, "failed getting analyzer metrics rules, err=%v", err)
		}

		var guardRailRulesJsonData json.RawMessage
		if pctx.ClientVerb != pb.ClientVerbPlainExec {
			var err error
			guardRailRulesJsonData, err = getGuardRailsRulesForConnection(&pctx)

			if err != nil {
				log.With("sid", pctx.SID, "connection", pctx.ConnectionName).Errorf(err.Error())
				return err
			}

			// Guardrail rules are shipped to the agent, which enforces them
			// in-process (deny-word / RE2 via localguardrails; no DLP service
			// required) and fails closed at proxy construction for protocol
			// paths that cannot evaluate them — see libhoop's
			// CheckGuardRailEnforcement (DEP-48).
			//
			// ClientVerbPlainExec is intentionally exempt (the enclosing branch):
			// plain-exec is a gateway-internal verb gated by a per-process secret in
			// the auth interceptor (see interceptors/auth: plain-exec-key). It is
			// only used for gateway-generated introspection scripts (connection
			// test, database explorer, MCP schema) and never carries user-authored
			// input, so guardrail rules are not fetched nor enforced for it — the
			// same long-standing behavior as DLP redaction, which is also disabled
			// for plain-exec sessions.
			//
			// The rules are shipped as-is when the connection has them; there is no
			// gateway-side connection-type or feature-flag gate. libhoop is the sole
			// authority — it enforces the input rules in-process and fails closed at
			// proxy construction for protocol paths that cannot evaluate them.
		}

		// Resolve the AI session analyzer config for HTTP-family connections.
		// Fail-open: a resolution glitch must never break the session, so on
		// error we log and ship no analyzer config (analysis is skipped).
		aiAnalyzerParams, err := getAISessionAnalyzerParams(&pctx)
		if err != nil {
			log.With("sid", pctx.SID, "connection", pctx.ConnectionName).
				Warnf("failed resolving ai session analyzer params, skipping analysis: %v", err)
		}

		clientArgs := clientArgsDecode(pkt.Spec)

		// Federation resolution. Runs when a federation row exists for the
		// connection. Resolved env vars are merged into pctx.ConnectionSecret
		// in the format the agent's secretsmanager.Decode expects
		// (envvar:NAME → base64(plaintext)). Failure semantics are governed by
		// the per-connection fallback_policy: "deny" aborts the session with a
		// SessionOpenAgentOffline-style error packet so the client surfaces a
		// human-readable reason; "static" skips federation and lets the session
		// run on the connection's existing static credentials. Either path
		// writes audit metadata to sessions.metadata.federation so admins can
		// correlate sessions with the cloud-side identity used.
		if err := resolveFederationForSession(&pctx, stream); err != nil {
			return err
		}

		// MCP Gateway OAuth. An mcpproxy connection authorized against an
		// OAuth-protected remote carries a durable grant; renew it and
		// overwrite the frozen HEADER_AUTHORIZATION with the live credential.
		// Runs after federation so the two never fight over the same env var:
		// no federation provider emits HEADER_AUTHORIZATION today, and if one
		// ever does, the credential minted for this specific MCP resource is
		// the more specific answer.
		resolveMCPOAuthForSession(&pctx)

		connParams, err := pb.GobEncode(&pb.AgentConnectionParams{
			ConnectionName:             pctx.ConnectionName,
			ConnectionType:             pb.ToConnectionType(pctx.ConnectionType, pctx.ConnectionSubType).String(),
			ConnectionSubType:          pctx.ConnectionSubType,
			UserID:                     pctx.UserID,
			UserEmail:                  pctx.UserEmail,
			EnvVars:                    pctx.ConnectionSecret,
			CmdList:                    pctx.ConnectionCommand,
			ClientArgs:                 clientArgs,
			ClientVerb:                 pctx.ClientVerb,
			ClientOrigin:               pctx.ClientOrigin,
			DlpProvider:                dlpProvider,
			DlpMode:                    s.AppConfig.DlpMode(),
			DlpGcpRawCredentialsJSON:   s.AppConfig.GcpDLPJsonCredentials(),
			DlpPresidioAnalyzerURL:     s.AppConfig.MSPresidioAnalyzerURL(),
			DlpPresidioAnonymizerURL:   s.AppConfig.MSPresidioAnomymizerURL(),
			DLPInfoTypes:               infoTypes,
			DataMaskingEntityTypesData: entityTypesJsonData,
			GuardRailRules:             guardRailRulesJsonData,
			AnalyzerMetricsRules:       analyzerMetricsRulesJsonData,
			AISessionAnalyzer:          aiAnalyzerParams,
		})
		if err != nil {
			return fmt.Errorf("failed encoding connection params err=%v", err)
		}
		spec[pb.SpecAgentConnectionParamsKey] = connParams
		// Propagate client spec.
		// Do not allow replacing system ones
		for key, val := range pkt.Spec {
			if _, ok := spec[key]; ok {
				continue
			}
			spec[key] = val
		}

		err = stream.SendToAgent(&pb.Packet{Type: pbagent.SessionOpen, Spec: spec})
		log.With("sid", pctx.SID, "agent-name", pctx.AgentName).Infof("opening session with agent, sent=%v", err == nil)
		return err
	default:
		return stream.SendToAgent(pkt)
	}
}

// resolveFederationForSession looks up the federation config for the
// session's connection and, if one is present, calls
// services.ResolveFederation. On success it mutates pctx.ConnectionSecret in
// place to inject the resolved env vars and writes the audit metadata to the
// session row.
//
// Returning a non-nil error from this function aborts the session-open
// flow: the caller bails out before sending the AgentConnectionParams to
// the agent. Use this for "deny" semantics. For "static" semantics this
// function returns nil without mutating pctx.ConnectionSecret, leaving the
// connection's existing static credentials in place for the session.
func resolveFederationForSession(pctx *plugintypes.Context, stream *streamclient.ProxyStream) error {
	cfg, err := models.GetConnectionFederationConfig(models.DB, pctx.OrgID, pctx.ConnectionID)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil
		}
		log.With("sid", pctx.SID, "connection-id", pctx.ConnectionID).
			Errorf("federation: failed loading config: %v", err)
		return status.Errorf(codes.Internal, "failed loading federation config: %v", err)
	}

	in := services.FederationInput{
		OrgID:        pctx.OrgID,
		ConnectionID: pctx.ConnectionID,
		UserID:       pctx.UserID,
		UserEmail:    pctx.UserEmail,
	}
	ctx, cancel := context.WithTimeout(context.Background(), federationResolveTimeout)
	defer cancel()

	res, resolveErr := services.ResolveFederation(ctx, cfg, in)
	if resolveErr != nil {
		log.With("sid", pctx.SID, "connection-id", pctx.ConnectionID).
			Warnf("federation: primary resolve failed (policy=%s): %v", cfg.FallbackPolicy, resolveErr)
		switch cfg.FallbackPolicy {
		case models.FederationFallbackStatic:
			// Static fallback: do not federate this session. Leave the
			// connection's existing static credentials in pctx.ConnectionSecret
			// untouched (nothing injected, nothing superseded) so the session
			// runs the pre-federation flow. We still write an audit entry so
			// operators can see federation was attempted and fell back.
			log.With("sid", pctx.SID, "connection-id", pctx.ConnectionID).
				Infof("federation: primary resolve failed; falling back to static connection credentials (policy=static)")
			provider := cfg.HookSource
			if cfg.HookSource == models.FederationHookSourceBuiltin && cfg.BuiltinProvider != nil {
				provider = *cfg.BuiltinProvider
			}
			if auditErr := models.SetSessionFederationMetadata(pctx.OrgID, pctx.SID, models.SessionFederationMetadata{
				Provider:        provider,
				HookSource:      cfg.HookSource,
				FallbackApplied: true,
			}); auditErr != nil {
				log.With("sid", pctx.SID).Warnf("federation: failed writing static-fallback audit metadata: %v", auditErr)
			}
			return nil
		default:
			// deny is the secure default for any unrecognized policy too.
			// When the failure is specifically "the user has not connected a
			// per-user account" (e.g. gcp_oauth consent not completed), tag the
			// message with a stable, machine-readable code and the connection
			// name so clients can render an actionable "connect your account"
			// affordance instead of a raw error string.
			if errors.Is(resolveErr, federation.ErrUserNotConnected) {
				return status.Errorf(codes.FailedPrecondition,
					"federation failed %s: %v",
					federation.FormatOAuthNotConnected(pctx.ConnectionName), resolveErr)
			}
			return status.Errorf(codes.FailedPrecondition, "federation failed: %v", resolveErr)
		}
	}

	if pctx.ConnectionSecret == nil {
		pctx.ConnectionSecret = map[string]any{}
	}
	// Strip static envs the provider declared as superseded BEFORE the
	// overlay so the federated envs always win the final state. Both
	// "envvar:" and "filesystem:" prefixes are removed because connection
	// templates carry credential blobs under either form (e.g. the
	// BigQuery template persists GOOGLE_APPLICATION_CREDENTIALS as a
	// filesystem entry that materializes into a /tmp file on the agent).
	supersededRemoved := make([]string, 0, len(res.SupersededEnvVars))
	for _, name := range res.SupersededEnvVars {
		envKey := fmt.Sprintf("envvar:%s", name)
		fsKey := fmt.Sprintf("filesystem:%s", name)
		_, hadEnv := pctx.ConnectionSecret[envKey]
		_, hadFs := pctx.ConnectionSecret[fsKey]
		if hadEnv || hadFs {
			supersededRemoved = append(supersededRemoved, name)
		}
		delete(pctx.ConnectionSecret, envKey)
		delete(pctx.ConnectionSecret, fsKey)
	}
	for k, v := range res.EnvVars {
		// Wire contract: keys are "envvar:NAME" (or "filesystem:NAME"); values
		// are base64-encoded plaintext that the agent's NewEnvVarStore
		// base64-decodes once. Federation provider values are always
		// plaintext strings, so we always emit the envvar prefix and a
		// single base64 layer.
		pctx.ConnectionSecret[fmt.Sprintf("envvar:%s", k)] = base64.StdEncoding.EncodeToString([]byte(v))
	}

	// Best-effort audit write. The session row may not yet exist in some
	// flows (e.g. very early aborts); a missing row simply means no audit
	// metadata. We do not fail the session over an audit error.
	provider := cfg.HookSource
	if cfg.HookSource == models.FederationHookSourceBuiltin && cfg.BuiltinProvider != nil {
		provider = *cfg.BuiltinProvider
	}
	// Reaching here means the primary resolve succeeded; the static-fallback
	// path returns earlier without injecting anything, so FallbackApplied is
	// always false at this point.
	auditErr := models.SetSessionFederationMetadata(pctx.OrgID, pctx.SID, models.SessionFederationMetadata{
		Provider:          provider,
		HookSource:        cfg.HookSource,
		ResolvedPrincipal: res.ResolvedPrincipal,
		AdminPrincipal:    res.AdminPrincipal,
		TokenExpiresAt:    res.TokenExpiresAt,
		FallbackApplied:   false,
	})
	if auditErr != nil {
		log.With("sid", pctx.SID).Warnf("federation: failed writing session audit metadata: %v", auditErr)
	}

	log.With(
		"sid", pctx.SID,
		"connection-id", pctx.ConnectionID,
		"provider", provider,
		"principal", res.ResolvedPrincipal,
		"expires-at", res.TokenExpiresAt.Format(time.RFC3339),
		"superseded", supersededRemoved,
	).Infof("federation: injected %d env var(s) into session, superseded %d static env(s)",
		len(res.EnvVars), len(supersededRemoved))
	_ = stream // reserved for future stream-level acks; suppress unused param warning.
	return nil
}

// resolveMCPOAuthForSession injects a live Authorization header for an
// mcpproxy connection whose credential was brokered through the MCP OAuth
// login.
//
// The connection's stored HEADER_AUTHORIZATION is the token that login
// produced, frozen at create time. That value stops working the moment the
// provider's TTL elapses, which is why the gateway also keeps the grant: here
// the access token is renewed from its refresh token and the env var the agent
// reads is overwritten for this session. The agent is untouched by design — it
// still receives an ordinary static header and still refuses MCP_AUTH=oauth,
// because the credential is resolved before the session starts, exactly as
// federation resolves one.
//
// Renewal is therefore per session open, not mid-session: a session outliving
// the token still breaks at the TTL. Every new session gets a live credential
// instead of a permanently dead one, which is the whole difference.
//
// Failure is logged and the session proceeds on the frozen value. Refusing to
// open would take down a connection that, before grants existed, would at
// least have had a chance of working.
func resolveMCPOAuthForSession(pctx *plugintypes.Context) {
	if pctx.ConnectionSubType != services.MCPOAuthGrantSubType {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpOAuthResolveTimeout)
	defer cancel()

	header, err := services.ResolveMCPOAuthHeader(ctx, pctx.OrgID, pctx.ConnectionID)
	if err != nil {
		log.With("sid", pctx.SID, "connection-id", pctx.ConnectionID).
			Warnf("mcp oauth: failed resolving grant, session runs on the stored token: %v", err)
		return
	}
	if header == "" {
		// No grant for this connection: a static token or no credential at
		// all. Leave the connection's own env vars exactly as configured.
		return
	}
	if pctx.ConnectionSecret == nil {
		pctx.ConnectionSecret = map[string]any{}
	}
	// Same wire contract as federation: keys are "envvar:NAME", values are
	// base64 plaintext that the agent's env store decodes once.
	pctx.ConnectionSecret["envvar:HEADER_AUTHORIZATION"] =
		base64.StdEncoding.EncodeToString([]byte(header))
	log.With("sid", pctx.SID, "connection-id", pctx.ConnectionID).
		Infof("mcp oauth: resolved grant credential for session")
}

func clientArgsDecode(spec map[string][]byte) []string {
	var clientArgs []string
	if spec != nil {
		encArgs := spec[pb.SpecClientExecArgsKey]
		if len(encArgs) > 0 {
			if err := pb.GobDecodeInto(encArgs, &clientArgs); err != nil {
				log.Printf("failed decoding args, err=%v", err)
			}
		}
	}
	return clientArgs
}

// isExecPacket reports whether an exec client sends this packet type.
// Every hoop exec release and the gateway clientexec send only these.
func isExecPacket(pktType string) bool {
	switch pktType {
	case pbagent.SessionOpen, pbagent.ExecWriteStdin, pbagent.SessionClose:
		return true
	}
	return false
}

// isGatewayProxyStream reports whether a gateway proxy opened the stream.
// Only the gateway process knows the impersonation secret. The sshcertproxy
// sends terminal packets on exec streams and needs this exemption (ENG-766).
func isGatewayProxyStream(stream *streamclient.ProxyStream) bool {
	key := stream.GetMeta(grpckey.ImpersonateAuthKeyHeaderKey)
	return key != "" && key == grpckey.ImpersonateSecretKey
}

func handleSystemPacketRequests(pktType string) (handled bool) {
	if pktType == pbgateway.KeepAlive || strings.HasPrefix(pktType, "Sys") {
		handled = true
	}
	return
}

func (s *Server) ReleaseConnectionOnReview(orgID, sid, reviewOwnerSlackID, reviewStatus, rejectReason, rejectedBy string) {
	if reviewStatus == string(openapi.ReviewStatusApproved) {
		pluginslack.SendApprovedMessage(
			orgID,
			reviewOwnerSlackID,
			sid,
			s.AppConfig.ApiURL(),
		)
	}

	proxyStream := streamclient.GetProxyStream(sid)
	if proxyStream != nil {
		if reviewStatus == string(openapi.ReviewStatusRejected) {
			deniedMsg := buildReviewDeniedMessage(rejectReason, rejectedBy)
			// Deliver the denial (reason + reviewer) to the client BEFORE tearing
			// the stream down. Close cancels the stream context, so sending after
			// it can race the client's Recv and drop the payload, leaving the CLI
			// with a generic error instead of the reject details.
			if err := proxyStream.Send(&pb.Packet{
				Type:    pbclient.SessionClose,
				Spec:    map[string][]byte{pb.SpecGatewaySessionID: []byte(sid)},
				Payload: []byte(deniedMsg),
			}); err != nil {
				log.With("sid", sid).Warnf("failed sending session close to client on review rejection: %v", err)
			}
			proxyStream.Close(fmt.Errorf("%s", deniedMsg))
		} else {
			if err := proxyStream.Send(&pb.Packet{
				Type: pbclient.SessionOpenApproveOK,
				Spec: map[string][]byte{pb.SpecGatewaySessionID: []byte(sid)},
			}); err != nil {
				log.With("sid", sid).Warnf("failed sending approval to client: %v", err)
			}
		}
	}
	log.With("sid", sid, "has-stream", proxyStream != nil).Infof("review status change")
}

// buildReviewDeniedMessage formats the message shown to the CLI when a review
// is rejected. It mirrors the web UI's "Reject Details" panel: a denial line
// followed by the reviewer's reason and who rejected the request, whenever
// those are available. With neither, it degrades to the plain denial line.
func buildReviewDeniedMessage(rejectReason, rejectedBy string) string {
	msg := "Access to connection has been denied"
	if reason := sanitizeTerminalText(rejectReason); reason != "" {
		msg += "\n  Reason: " + reason
	}
	if by := sanitizeTerminalText(rejectedBy); by != "" {
		msg += "\n  Rejected by " + by
	}
	return msg
}

// sanitizeTerminalText neutralizes reviewer-provided text before it is embedded
// into the CLI-facing denial message (and the stream close error). Control
// characters (ANSI escapes, CR, LF, etc.) are replaced with spaces so a crafted
// rejection reason cannot spoof or corrupt terminal output, and the length is
// bounded to keep the payload small.
func sanitizeTerminalText(s string) string {
	const maxRunes = 500
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		out = append(out, r)
		if len(out) >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(string(out))
}

func validateConnectionType(clientVerb string, pctx plugintypes.Context) error {
	if clientVerb == pb.ClientVerbExec {
		connType := pb.ToConnectionType(pctx.ConnectionType, pctx.ConnectionSubType)
		switch connType {
		case pb.ConnectionTypeTCP, pb.ConnectionTypeSSH:
			return status.Errorf(codes.InvalidArgument,
				"exec is not allowed for %v type connections. Use 'hoop connect %s' instead", connType, pctx.ConnectionName)
		}
	}
	return nil
}
