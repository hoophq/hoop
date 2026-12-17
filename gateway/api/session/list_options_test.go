package sessionapi

import (
	"net/url"
	"strings"
	"testing"

	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What a request without ?count= gets is the API contract, so it is asserted
// against a literal rather than against NewSessionOption() — the table case for
// "an empty query string yields the defaults" compares to the constructor and
// would follow it silently wherever it moved.
func TestParseSessionListOptionsDefaultsToCappedCount(t *testing.T) {
	got, err := parseSessionListOptions(url.Values{})
	require.NoError(t, err)
	assert.Equal(t, models.SessionCountMode("capped"), got.CountMode,
		"GET /api/sessions without ?count= must not pay for an exact count")

	// And an explicit request for the expensive mode is still honoured.
	got, err = parseSessionListOptions(url.Values{"count": []string{"exact"}})
	require.NoError(t, err)
	assert.Equal(t, models.SessionCountExact, got.CountMode)
}

func TestParseSessionListOptions(t *testing.T) {
	for _, tt := range []struct {
		msg     string
		qs      string
		want    func(models.SessionOption) models.SessionOption
		wantErr string
	}{
		{
			msg:  "an empty query string yields the defaults",
			qs:   "",
			want: func(o models.SessionOption) models.SessionOption { return o },
		},
		{
			msg: "it accepts every filter",
			qs:  "user=alice&connection=pg-prod&type=database&review.status=PENDING&review.approver=a@b.c&batch_id=b1&correlation_id=c1",
			want: func(o models.SessionOption) models.SessionOption {
				approver, batch, correlation := "a@b.c", "b1", "c1"
				o.User, o.ConnectionName, o.ConnectionType, o.ReviewStatus = "alice", "pg-prod", "database", "PENDING"
				o.ReviewApproverEmail, o.BatchID, o.CorrelationID = &approver, &batch, &correlation
				return o
			},
		},
		{
			msg: "it accepts the live filter and an input pattern",
			qs:  "status=open&verb=connect&input=delete%25orders",
			want: func(o models.SessionOption) models.SessionOption {
				o.Status, o.Verb, o.Input = "open", "connect", "delete%orders"
				return o
			},
		},
		{
			msg: "it accepts a tag selector and a connection pattern",
			qs:  "tag_selector=env%3Dprd%2Cteam!%3Ddata&connection=%25-prd-%25",
			want: func(o models.SessionOption) models.SessionOption {
				o.TagSelector, o.ConnectionName = "env=prd,team!=data", "%-prd-%"
				return o
			},
		},
		{
			msg: "blank segments do not count toward the condition cap",
			qs:  "tag_selector=" + strings.Repeat("a%3D1%2C", 16),
			want: func(o models.SessionOption) models.SessionOption {
				o.TagSelector = strings.Repeat("a=1,", 16)
				return o
			},
		},
		{
			msg:  "a blank tag selector is unset",
			qs:   "tag_selector=",
			want: func(o models.SessionOption) models.SessionOption { return o },
		},
		{
			msg:  "a blank status, verb or input is unset",
			qs:   "status=&verb=&input=",
			want: func(o models.SessionOption) models.SessionOption { return o },
		},
		{
			msg: "jira issue keys are split, trimmed and lowercased",
			qs:  "jira_issue_key=%20ABC-1%20,def-2",
			want: func(o models.SessionOption) models.SessionOption {
				o.JiraIssueKey = []string{"abc-1", "def-2"}
				return o
			},
		},
		{
			msg: "it accepts pagination within bounds",
			qs:  "limit=50&offset=10000",
			want: func(o models.SessionOption) models.SessionOption {
				o.Limit, o.Offset = 50, models.MaxSessionListOffset
				return o
			},
		},
		{
			msg: "a limit above the maximum is clamped, not rejected",
			qs:  "limit=5000",
			want: func(o models.SessionOption) models.SessionOption {
				o.Limit = models.MaxSessionListLimit
				return o
			},
		},
		{
			msg: "it accepts every count mode",
			qs:  "count=capped",
			want: func(o models.SessionOption) models.SessionOption {
				o.CountMode = models.SessionCountCapped
				return o
			},
		},
		{
			msg: "an end_date defaults to now when only start_date is given",
			qs:  "start_date=2026-01-01T00:00:00Z",
			want: func(o models.SessionOption) models.SessionOption {
				o.StartDate.String, o.StartDate.Valid = "2026-01-01T00:00:00Z", true
				// EndDate is time.Now(); asserted separately below.
				return o
			},
		},
		{
			msg: "a date with an offset is compared in UTC",
			qs:  "start_date=2026-01-01T00:00:00-03:00&end_date=2026-01-01T12:00:00-03:00",
			want: func(o models.SessionOption) models.SessionOption {
				o.StartDate.String, o.StartDate.Valid = "2026-01-01T03:00:00Z", true
				o.EndDate.String, o.EndDate.Valid = "2026-01-01T15:00:00Z", true
				return o
			},
		},
		{
			msg: "a start_date defaults to the epoch when only end_date is given",
			qs:  "end_date=2026-01-02T00:00:00Z",
			want: func(o models.SessionOption) models.SessionOption {
				o.StartDate.String, o.StartDate.Valid = "1970-01-01T00:00:00Z", true
				o.EndDate.String, o.EndDate.Valid = "2026-01-02T00:00:00Z", true
				return o
			},
		},
		{
			msg: "an unset review status keeps the wildcard sentinel",
			qs:  "user=alice",
			want: func(o models.SessionOption) models.SessionOption {
				o.User = "alice"
				return o
			},
		},
		{
			msg: "an explicitly empty review status is a real filter, not the sentinel",
			qs:  "review.status=",
			want: func(o models.SessionOption) models.SessionOption {
				o.ReviewStatus = ""
				return o
			},
		},

		// A discarded strconv error used to make these silently mean 0, which
		// returned an empty page with has_next_page=true.
		{msg: "a non-numeric limit is rejected", qs: "limit=abc", wantErr: `invalid "limit" option: "abc" is not a number`},
		{msg: "a zero limit is rejected", qs: "limit=0", wantErr: `invalid "limit" option: must be at least 1`},
		{msg: "a negative limit is rejected", qs: "limit=-1", wantErr: `invalid "limit" option: must be at least 1`},
		{msg: "a non-numeric offset is rejected", qs: "offset=abc", wantErr: `invalid "offset" option: "abc" is not a number`},
		{msg: "a negative offset is rejected", qs: "offset=-1", wantErr: `invalid "offset" option: must not be negative`},
		{msg: "an offset past the maximum is rejected", qs: "offset=10001", wantErr: `invalid "offset" option: must not be greater than 10000`},
		{msg: "an unknown count mode is rejected", qs: "count=all", wantErr: `invalid "count" option: invalid count value "all"`},
		{msg: "a malformed start_date is rejected", qs: "start_date=yesterday", wantErr: `invalid "start_date" option`},
		{msg: "a malformed end_date is rejected", qs: "end_date=tomorrow", wantErr: `invalid "end_date" option`},
		{msg: "an unknown status is rejected", qs: "status=running", wantErr: `invalid "status" option: "running" is not one of open, ready, done`},
		{msg: "an unknown verb is rejected", qs: "verb=plain-exec", wantErr: `invalid "verb" option: "plain-exec" is not one of connect, exec`},
		// The scan cost grows with the pattern length; Postgres rejects NUL and
		// invalid UTF-8 with an error the handler would turn into a 500.
		{msg: "a tag selector without an operator is rejected", qs: "tag_selector=env", wantErr: `invalid "tag_selector" option: invalid tag selector "env"`},
		{msg: "a tag selector without a key is rejected", qs: "tag_selector=%3Dprd", wantErr: `invalid "tag_selector" option: invalid tag selector "=prd", the key must not be empty`},
		{msg: "a tag selector with a NUL byte is rejected", qs: "tag_selector=env%3D%00", wantErr: `invalid "tag_selector" option: must be valid UTF-8 without NUL bytes`},
		{msg: "a tag selector over the length cap is rejected", qs: "tag_selector=env%3D" + strings.Repeat("a", 1021), wantErr: `invalid "tag_selector" option: must be at most 1024 bytes, got 1025`},
		{msg: "a tag selector over the condition cap is rejected", qs: "tag_selector=" + strings.Repeat("a%3D1%2C", 16) + "a%3D1", wantErr: `invalid "tag_selector" option: must have at most 16 conditions, got 17`},
		{msg: "an input over the cap is rejected", qs: "input=" + strings.Repeat("a", 257), wantErr: `invalid "input" option: must be at most 256 bytes, got 257`},
		{msg: "an input with a NUL byte is rejected", qs: "input=%00", wantErr: `invalid "input" option: must be valid UTF-8 without NUL bytes`},
		{msg: "an input that is not UTF-8 is rejected", qs: "input=%FF", wantErr: `invalid "input" option: must be valid UTF-8 without NUL bytes`},
	} {
		t.Run(tt.msg, func(t *testing.T) {
			qs, err := url.ParseQuery(tt.qs)
			require.NoError(t, err)

			got, err := parseSessionListOptions(qs)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)

			want := tt.want(models.NewSessionOption())
			if want.StartDate.Valid && !want.EndDate.Valid {
				assert.True(t, got.EndDate.Valid, "end_date must default to now when start_date is set")
				want.EndDate = got.EndDate
			}
			assert.Equal(t, want, got)
		})
	}
}

// Every key the handler advertises has to actually be handled, otherwise it is
// accepted on the wire and silently ignored.
func TestParseSessionListOptionsCoversEveryAdvertisedOption(t *testing.T) {
	sampleValues := map[openapi.SessionOptionKey]string{
		openapi.SessionOptionUser:                "alice",
		openapi.SessionOptionType:                "database",
		openapi.SessionOptionConnection:          "pg-prod",
		openapi.SessionOptionReviewStatus:        "PENDING",
		openapi.SessionOptionReviewApproverEmail: "a@b.c",
		openapi.SessionOptionBatchID:             "batch-1",
		openapi.SessionOptionCorrelationID:       "corr-1",
		openapi.SessionOptionStartDate:           "2026-01-01T00:00:00Z",
		openapi.SessionOptionEndDate:             "2026-01-02T00:00:00Z",
		openapi.SessionOptionLimit:               "50",
		openapi.SessionOptionOffset:              "5",
		openapi.SessionOptionJiraIssueKey:        "ABC-1",
		openapi.SessionOptionCount:               "none",
		openapi.SessionOptionStatus:              "open",
		openapi.SessionOptionVerb:                "connect",
		openapi.SessionOptionInput:               "delete",
		openapi.SessionOptionTagSelector:         "env=prd",
	}

	baseline := models.NewSessionOption()
	for _, optKey := range openapi.AvailableSessionOptions {
		t.Run(string(optKey), func(t *testing.T) {
			sample, ok := sampleValues[optKey]
			require.True(t, ok, "no sample value for advertised option %q", optKey)

			got, err := parseSessionListOptions(url.Values{string(optKey): []string{sample}})
			require.NoError(t, err)
			assert.NotEqual(t, baseline, got, "option %q is advertised but changes nothing", optKey)
		})
	}
}
