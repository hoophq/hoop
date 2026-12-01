package controller

import (
	"context"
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

// postgresMaskedTypedNullFlag lets libhoop send a masked cell of a non-text
// column as NULL, so clients that parse values by type can read it (ENG-1233).
const postgresMaskedTypedNullFlag = "experimental.postgres_masked_typed_null"

// postgresMaskedTypedPlaceholderFlag lets libhoop send a masked cell of a
// non-text column as a fixed value of the column type, and as NULL only when
// the type has none. It wins over postgresMaskedTypedNullFlag (ENG-1233).
const postgresMaskedTypedPlaceholderFlag = "experimental.postgres_masked_typed_placeholder"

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
	a.setPostgresMaskedTypedNull(opts)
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

// setPostgresMaskedTypedNull sets the libhoop option when the flag is on. An
// absent option keeps the masked text in every column.
func (a *Agent) setPostgresMaskedTypedNull(opts map[string]string) {
	if a.flags.IsEnabled(postgresMaskedTypedNullFlag) {
		opts[libhoop.OptPostgresNullMaskedTypedCells] = "true"
	}
}

// setPostgresMaskedTypedPlaceholder sets the libhoop option when the flag is
// on. An absent option leaves the choice to setPostgresMaskedTypedNull.
func (a *Agent) setPostgresMaskedTypedPlaceholder(opts map[string]string) {
	if a.flags.IsEnabled(postgresMaskedTypedPlaceholderFlag) {
		opts[libhoop.OptPostgresMaskedTypedPlaceholders] = "true"
	}
}
