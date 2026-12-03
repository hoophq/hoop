package controller

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"github.com/hoophq/libhoop"
	"strings"

	"github.com/hoophq/hoop/common/log"
	pb "github.com/hoophq/hoop/common/proto"
	pbclient "github.com/hoophq/hoop/common/proto/client"
)

// postgresFastMaskingFlag lets libhoop skip masking for the object names and
// definitions that a catalog query reads from system tables.
const postgresFastMaskingFlag = "experimental.postgres_fast_masking"

// postgresMaskedTypedPlaceholderFlag lets libhoop send a masked cell of a
// non-text column as a fixed value of the column type, and as NULL only when
// the type has none, so clients that parse values by type can read it
// (ENG-1233).
const postgresMaskedTypedPlaceholderFlag = "experimental.postgres_masked_typed_placeholder"

// postgresConnectionCheckFlag makes Postgres end a statement once its psql
// client is gone, at any depth under the session process (ENG-1366).
const postgresConnectionCheckFlag = "experimental.postgres_connection_check"

// postgresConnectionCheckOption makes the server poll the client socket every
// second while a statement runs. PostgreSQL 13 and older refuse it at connect.
const postgresConnectionCheckOption = "-c client_connection_check_interval=1000"

// setPostgresConnectionCheck appends postgresConnectionCheckOption to the
// session's PGOPTIONS when the flag is on. A kill closes the psql socket, and
// the server then ends the statement, which the SIGINT path of ENG-1143 does
// not reach when psql runs under bash or in the interactive console.
func (a *Agent) setPostgresConnectionCheck(connType pb.ConnectionType, envVars map[string]any) {
	if envVars == nil || (connType != pb.ConnectionTypePostgres && connType != pb.ConnectionTypeCommandLine) {
		return
	}
	if !a.flags.IsEnabled(postgresConnectionCheckFlag) {
		return
	}
	value := postgresConnectionCheckOption
	if enc, ok := envVars["envvar:PGOPTIONS"]; ok {
		current, err := base64.StdEncoding.DecodeString(fmt.Sprintf("%v", enc))
		if err != nil {
			// Keep a value we cannot read rather than drop the user's options.
			log.Warnf("PGOPTIONS is not base64, not adding %v: %v", postgresConnectionCheckOption, err)
			return
		}
		if trimmed := strings.TrimSpace(string(current)); trimmed != "" {
			value = trimmed + " " + postgresConnectionCheckOption
		}
	}
	envVars["envvar:PGOPTIONS"] = b64Enc([]byte(value))
}

func (a *Agent) processPGProtocol(pkt *pb.Packet) {
	sessionID := string(pkt.Spec[pb.SpecGatewaySessionID])
	streamClient := pb.NewStreamWriter(a.client, pbclient.PGConnectionWrite, pkt.Spec)
	connParams := a.connectionParams(sessionID)
	if connParams == nil {
		log.Errorf("session=%s - connection params not found", sessionID)
		a.sendClientSessionClose(sessionID, "connection params not found, contact the administrator")
		return
	}

	clientConnectionID := string(pkt.Spec[pb.SpecClientConnectionID])
	if clientConnectionID == "" {
		log.Println("connection id not found in memory")
		a.sendClientSessionClose(sessionID, "connection id not found, contact the administrator")
		return
	}

	clientConnectionIDKey := fmt.Sprintf("%s:%s", sessionID, string(clientConnectionID))
	clientObj := a.connStore.Get(clientConnectionIDKey)
	if serverWriter, ok := clientObj.(io.WriteCloser); ok {
		if _, err := serverWriter.Write(pkt.Payload); err != nil {
			log.Errorf("failed sending packet, err=%v", err)
			a.sendClientSessionClose(sessionID, "fail to write packet")
			_ = serverWriter.Close()
		}
		return
	}

	connenv, err := parseConnectionEnvVars(connParams.EnvVars, pb.ConnectionTypePostgres)
	if err != nil {
		log.Error("postgres credentials not found in memory, err=%v", err)
		a.sendClientSessionClose(sessionID, "credentials are empty, contact the administrator")
		return
	}

	log.Infof("session=%v - starting postgres connection at %v:%v", sessionID, connenv.host, connenv.port)

	var dataMaskingEntityTypesData string
	if connParams.DataMaskingEntityTypesData != nil {
		dataMaskingEntityTypesData = string(connParams.DataMaskingEntityTypesData)
	}
	var guardRailRules string
	if connParams.GuardRailRules != nil {
		guardRailRules = string(connParams.GuardRailRules)
	}
	// var analyzerMetricsRules string
	// if connParams.AnalyzerMetricsRules != nil {
	// 	analyzerMetricsRules = string(connParams.AnalyzerMetricsRules)
	// }

	opts := map[string]string{
		"sid":                          sessionID,
		"hostname":                     connenv.host,
		"port":                         connenv.port,
		"username":                     connenv.user,
		"password":                     connenv.pass,
		"sslmode":                      connenv.postgresSSLMode,
		"dlp_provider":                 connParams.DlpProvider,
		"dlp_mode":                     connParams.DlpMode,
		"mspresidio_analyzer_url":      connParams.DlpPresidioAnalyzerURL,
		"mspresidio_anonymizer_url":    connParams.DlpPresidioAnonymizerURL,
		"dlp_gcp_credentials":          connParams.DlpGcpRawCredentialsJSON,
		"dlp_info_types":               strings.Join(connParams.DLPInfoTypes, ","),
		"dlp_masking_character":        "#",
		"data_masking_entity_data":     dataMaskingEntityTypesData,
		"dlp_experimental_redact_rows": connenv.experimentalRedactRows,
		"guard_rail_rules":             guardRailRules,
		// TODO: make it disable for now, it consumes too much resources only for collecting metrics
		// on more intensive environments this is a problem, we can enable it later based on specific rules
		// "analyzer_metrics_rules":    analyzerMetricsRules,
	}
	a.setPostgresFastMasking(opts)
	a.setPostgresMaskedTypedPlaceholder(opts)
	serverWriter, err := libhoop.NewDBCore(context.Background(), streamClient, opts).Postgres()
	if err != nil {
		errMsg := fmt.Sprintf("failed connecting with postgres server, err=%v", err)
		log.Errorf(errMsg)
		a.sendClientSessionClose(sessionID, errMsg)
		return
	}
	serverWriter.Run(func(_ int, errMsg string) {
		a.sendClientSessionClose(sessionID, errMsg)
	})
	// write the first packet when establishing the connection
	_, _ = serverWriter.Write(pkt.Payload)
	a.connStore.Set(clientConnectionIDKey, serverWriter)
}

// setPostgresFastMasking sets the libhoop option when the flag is on. An
// absent option keeps the old masking path.
func (a *Agent) setPostgresFastMasking(opts map[string]string) {
	if a.flags.IsEnabled(postgresFastMaskingFlag) {
		opts["postgres_fast_masking"] = "true"
	}
}

// setPostgresMaskedTypedPlaceholder sets the libhoop option when the flag is
// on. An absent option keeps the masked text in every column.
func (a *Agent) setPostgresMaskedTypedPlaceholder(opts map[string]string) {
	if a.flags.IsEnabled(postgresMaskedTypedPlaceholderFlag) {
		opts[libhoop.OptPostgresMaskedTypedPlaceholders] = "true"
	}
}
