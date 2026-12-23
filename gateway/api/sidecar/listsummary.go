package apisidecar

import (
	"encoding/json"
	"time"

	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
)

// listViewSummary is the value of the view query parameter of GET /sidecars
// that answers SidecarListItem instead of SidecarResponse.
const listViewSummary = "summary"

// toListItem builds one entry of GET /sidecars?view=summary. The database
// stores both documents projected (models.ListSidecarRows); they pass
// through.
func toListItem(row models.SidecarListRow, now time.Time) openapi.SidecarListItem {
	s := row.Sidecar
	item := openapi.SidecarListItem{
		ID:            s.ID,
		Name:          s.Name,
		Configuration: json.RawMessage(row.ConfigurationSummary),
		Version:       derefOrEmpty(s.ReportedVersion),
		LastSeenAt:    s.LastSeenAt,
		LastError:     derefOrEmpty(s.LastError),
		ConfigState:   configState(s, now),
	}
	if row.ReportedSummary != nil {
		item.ReportedConfiguration = json.RawMessage(*row.ReportedSummary)
	}
	return item
}
