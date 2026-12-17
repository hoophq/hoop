package sidecartui

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hoophq/hoop/client/cmd/sidecardemo"
	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
)

// The "Try it" section: when the sidecar fronts the demo API, the dashboard
// opens on a guided list of requests. Each one runs from here (enter), opens
// in a browser (o), or is copied as curl (c); its answer is shown with what
// the sidecar did to it. A request sent from another terminal ticks its step
// too, from the audit trail, so the guide follows whatever the person does.

// DemoOptions turns the Try it section on.
type DemoOptions struct {
	// OpenURL opens a URL in the person's browser. Nil hides the key.
	OpenURL func(string) error
	// Ports are where this demo runs; the zero value means the defaults.
	Ports sidecardemo.Ports
	// Kind is which demo this is: HTTP or Postgres. The zero value is HTTP.
	Kind sidecardemo.Kind
	// Listeners are the demo's lanes. Only a hold on one of them is the AI
	// step's; empty takes any.
	Listeners []string
}

type tourResult struct {
	step   int
	status int
	body   string
	dur    time.Duration
	err    error
}

type tourResultMsg tourResult

type tour struct {
	kind    sidecardemo.Kind
	steps   []sidecardemo.Step
	cur     int
	done    []bool
	running int
	result  *tourResult
	open    func(string) error
	flash   string
	ports   sidecardemo.Ports
	// lastOp is each session's last recorded operation, which a masked
	// event (it names none) is matched by.
	lastOp map[string]string
	// lastRisk is each session's last analyzer verdict, matched the same way.
	lastRisk map[string]string
	// lastStmt is each session's last statement, matched the same way.
	lastStmt map[string]string
	// held is true while a statement waits at this terminal for approval:
	// the AI step's, or any other the analyzer held. sawHold is true once
	// the running step saw one.
	held, sawHold bool
	// agent is what the AI agent decided on the Agent step's last run, from
	// the audit trail. Nil until it decides.
	agent *agentDecision
	// listeners are the demo's lanes (DemoOptions.Listeners).
	listeners []string
}

// agentDecision is the action the AI agent selected, and its reason. On
// require_approval a second AI agent approves or rejects: approval is its
// decision, and approvalReason why.
type agentDecision struct{ action, reason, approval, approvalReason string }

// undecided reports that the agent gave no valid answer: the action is the
// sidecar's fail-safe.
func (d *agentDecision) undecided() bool { return d.reason == analyzer.HandoffUndecided }

// stepTimeout is the time a step may take: quick for most, and for the AI
// steps as long as the demo API waits for a held request
// (sidecardemo.HeaderWait). The AI agent's step is not meant to be held, but
// the person gets the time to decide if the model rates it high.
//
// quickWait outlasts the demo analyzer's own timeout (sidecardemo.AnalyzerTimeout):
// with the model unreachable the analyzer gives up and the demo lane refuses
// the read (fail closed) before the step times out. A read rated medium makes
// up to three calls, each with its own timeout: the rating, the AI agent it is
// handed to, and the AI approver of a hold that agent selects.
const quickWait = 3*sidecardemo.AnalyzerTimeout + 6*time.Second

// httpQuickWait is the HTTP demo's wait for a step that is not an AI step:
// those never go to the model (AnalyzerScope).
const httpQuickWait = 5 * time.Second

func stepTimeout(s sidecardemo.Step, quick time.Duration) time.Duration {
	if s.Approval || s.Agent {
		return sidecardemo.HeaderWait
	}
	return quick
}

func newTour(o *DemoOptions) *tour {
	kind := o.Kind
	if kind == "" {
		kind = sidecardemo.KindHTTP
	}
	p := o.Ports
	if p.Listen == "" || p.API == "" {
		p = sidecardemo.DefaultPortsFor(kind)
	}
	steps := sidecardemo.StepsFor(kind)
	return &tour{kind: kind, steps: steps, done: make([]bool, len(steps)), running: -1,
		open: o.OpenURL, ports: p, listeners: o.Listeners}
}

// pg reports whether this is the Postgres demo.
func (t *tour) pg() bool { return t.kind == sidecardemo.KindPostgres }

// see ticks the step an audit event shows happened.
//
// A masked event names no operation: it is the response's, and the request
// it answers was recorded just before it on the same session. Its operation
// is that statement's, so the POST step's masked reply does not pass for
// the GET that "See masking" asks for.
//
// Only a statement the client sent sets that operation. The Postgres lane also
// records the server's CommandComplete as a statement ("SELECT 4", operation
// unknown) between the query and its masked rows; letting it count would leave
// the masked event matched to "unknown" and "See masking" never ticked.
//
// The analyzer's verdict is carried the same way: the AI step's approved
// export is masked too, and that masked reply is not "See masking".
func (t *tour) see(ev audit.Event) {
	op, risk, stmt := string(ev.Operation), ev.Metadata["risk_level"], ev.Statement
	if (ev.Kind == audit.KindStatement || ev.Kind == "violation") && ev.Direction != inspect.FromServer {
		if t.lastOp == nil {
			t.lastOp, t.lastRisk, t.lastStmt = map[string]string{}, map[string]string{}, map[string]string{}
		}
		t.lastOp[string(ev.SessionID)] = op
		t.lastRisk[string(ev.SessionID)] = risk
		t.lastStmt[string(ev.SessionID)] = stmt
	}
	if op == "" {
		op = t.lastOp[string(ev.SessionID)]
	}
	if risk == "" {
		risk = t.lastRisk[string(ev.SessionID)]
	}
	if stmt == "" {
		stmt = t.lastStmt[string(ev.SessionID)]
	}
	// An AI step's verdict keeps its reply off the other steps. Another
	// statement the model rated high and the person approved (the masking
	// query, say) still ticks its own step. Without the statement, the
	// verdict alone decides.
	ai := t.aiStep(stmt)
	aiReply := slices.ContainsFunc(t.steps, func(s sidecardemo.Step) bool {
		return s.SeenRisk != "" && strings.EqualFold(risk, s.SeenRisk)
	}) && (stmt == "" || ai >= 0)
	for i, s := range t.steps {
		if s.SeenRisk == "" && aiReply {
			continue
		}
		// Only an AI step's own statement ticks it: another high-risk
		// read the person approved (the masking query) does not.
		if s.SeenRisk != "" && stmt != "" && ai != i {
			continue
		}
		// The Agent step is done once the AI agent decided, whatever it
		// decided: a block is a violation.
		if s.Agent {
			if d := ev.Metadata[analyzer.MetadataHandoffDecision]; d != "" {
				t.agent = &agentDecision{d, ev.Metadata[analyzer.MetadataHandoffReason],
					ev.Metadata[analyzer.MetadataApprovalDecision], ev.Metadata[analyzer.MetadataApprovalReason]}
				if !t.agent.undecided() {
					t.done[i] = true
				}
			}
			continue
		}
		// The approval step is done whichever way the person decided: approved,
		// it is a statement; rejected, a violation with the same verdict,
		// the review's id and the rejection. A block has no review, and an
		// expired approval was not decided: neither is done.
		rejected := s.SeenRisk != "" && ev.Kind == audit.KindViolation && ev.Metadata[metaReviewID] != "" &&
			strings.Contains(ev.Message, analyzer.RejectedReason)
		if s.SeenKind == "" || (string(ev.Kind) != s.SeenKind && !rejected) {
			continue
		}
		if s.SeenTable != "" && !slices.ContainsFunc(ev.Tables, func(tb string) bool { return strings.EqualFold(tb, s.SeenTable) }) {
			continue
		}
		if s.SeenRisk != "" && !strings.EqualFold(ev.Metadata["risk_level"], s.SeenRisk) {
			continue
		}
		if s.SeenOp == "" || strings.EqualFold(op, s.SeenOp) {
			t.done[i] = true
		}
	}
}

// aiStep is the AI step a statement belongs to, by its SQL or its path, or -1.
func (t *tour) aiStep(stmt string) int {
	norm := func(s string) string { return strings.TrimSuffix(strings.TrimSpace(s), ";") }
	for i, s := range t.steps {
		switch {
		case s.SeenRisk == "":
		case s.SQL != "" && strings.EqualFold(norm(stmt), norm(s.SQL)):
			return i
		case s.Path != "" && strings.Contains(stmt, s.Path):
			return i
		}
	}
	return -1
}

// run sends step i's request off the UI goroutine, over the demo's protocol.
func (t *tour) run(i int) tea.Cmd {
	t.running, t.flash, t.sawHold = i, "", false
	if t.steps[i].Agent {
		t.agent = nil
	}
	if t.pg() {
		return t.runPG(i)
	}
	return t.runHTTP(i)
}

func (t *tour) runHTTP(i int) tea.Cmd {
	s := t.steps[i]
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), stepTimeout(s, httpQuickWait))
		defer cancel()
		var body io.Reader
		if s.Body != "" {
			body = strings.NewReader(s.Body)
		}
		req, err := http.NewRequestWithContext(ctx, s.Method, s.URL(t.ports), body)
		if err != nil {
			return tourResultMsg{step: i, err: err}
		}
		if s.Body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return tourResultMsg{step: i, err: err}
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return tourResultMsg{step: i, status: resp.StatusCode, body: string(b), dur: time.Since(start)}
	}
}

// runPG runs step i's statement as the demo's read-only role. Through the
// sidecar it connects to the loopback listener in plaintext, the way the
// listener serves; the comparison step connects to the database itself over
// TLS, verified against the RDS roots the demo carries.
func (t *tour) runPG(i int) tea.Cmd {
	s := t.steps[i]
	target := pgTarget{addr: t.ports.Listen}
	return func() tea.Msg {
		if s.Direct {
			roots, err := sidecardemo.RDSRoots()
			if err != nil {
				return tourResultMsg{step: i, err: err}
			}
			host, _, _ := net.SplitHostPort(t.ports.API)
			target = pgTarget{addr: t.ports.API, tls: &tls.Config{RootCAs: roots, ServerName: host, MinVersion: tls.VersionTLS12}}
		}
		start := time.Now()
		res, err := pgQuery(target, s.SQL, stepTimeout(s, quickWait))
		if err != nil {
			return tourResultMsg{step: i, err: err}
		}
		res.step, res.dur = i, time.Since(start)
		return tourResultMsg(res)
	}
}

func (t *tour) apply(r tourResult) {
	t.running = -1
	switch {
	case r.err != nil:
	case strings.Contains(r.body, analyzer.UnavailableMessage):
		// The demo lane holds for approval, so a read the model could
		// not rate is refused. Say why, not the step's usual answer.
		what := "the users export and billing"
		if t.pg() {
			what = "customer reads"
		}
		r.err = fmt.Errorf("refused: the AI analyzer could not reach the model Hoop hosts, and this demo "+
			"holds %s for approval, so it refuses what it cannot rate. Check the network; see Logs (6)", what)
	case t.steps[r.step].Approval && t.sawHold && r.status == 403 && !strings.Contains(r.body, analyzer.RejectedReason):
		// Held, then refused without a decision: the approval expired.
		r.err = fmt.Errorf("not decided: %s. Run the step again", r.body)
	case t.steps[r.step].Approval && !t.sawHold && r.status == 403:
		// Refused without a hold: High risk is set to block, or the model
		// rated it medium and the AI agent refused it.
		r.err = errBlocked
	case t.steps[r.step].Approval && !t.sawHold:
		// Answered without a hold: the model rated it below high.
		r.err = errNoHold
	}
	t.result = &r
	// The answer alone does not show that the AI agent decided: see ticks
	// the Agent step.
	if r.err == nil && !t.steps[r.step].Agent {
		t.done[r.step] = true
	}
}

// setHeld records whether a statement waits at this terminal, and that the
// running step saw one.
func (t *tour) setHeld(held bool) {
	t.held = held
	if held && t.running >= 0 {
		t.sawHold = true
	}
}

var errBlocked = errors.New("refused without asking you: High risk is set to block, not hold " +
	"for approval, an AI agent refused a medium risk, or a rule refused it. See Wire (1)")

var errNoHold = errors.New("the AI analyzer did not hold it: the model rated it below high risk. See Wire (1)")

// summary is the one-line "what runs" for a step: the HTTP method and path, or
// the SQL statement.
func (t *tour) summary(s sidecardemo.Step) string {
	if t.pg() {
		return s.SQL
	}
	return s.Method + " " + s.Path
}

// statusText names a result's status the way the view reads it. HTTP uses its
// own phrases; Postgres has only an answer or a refusal.
func (t *tour) statusText(status int) string {
	if t.pg() {
		switch {
		case status == 403:
			return "refused"
		case status >= 400:
			return "error"
		}
		return "ok"
	}
	return http.StatusText(status)
}

// key handles the section's own keys and reports whether it used k.
func (t *tour) key(k tea.KeyPressMsg) (tea.Cmd, bool) {
	switch k.String() {
	case "up", "k":
		t.cur = max(t.cur-1, 0)
	case "down", "j":
		t.cur = min(t.cur+1, len(t.steps)-1)
	case "enter", "space", "r":
		if t.running < 0 {
			return t.run(t.cur), true
		}
	case "o":
		if t.pg() {
			t.flash = "the Postgres demo has no browser step; copy the psql command with c"
			break
		}
		s := t.steps[t.cur]
		switch {
		case t.open == nil:
			t.flash = "no browser opener on this system; copy the curl instead"
		case s.Method != "GET":
			t.flash = "a browser can only send GET; run this one with enter or curl"
		default:
			if err := t.open(s.URL(t.ports)); err != nil {
				t.flash = "could not open a browser: " + err.Error()
			} else {
				t.flash = "opened " + s.URL(t.ports) + " in your browser"
			}
		}
	case "c":
		label := "curl"
		if t.pg() {
			label = "psql"
		}
		t.flash = "copied the " + label + " command"
		return tea.SetClipboard(t.steps[t.cur].Command(t.kind, t.ports)), true
	default:
		return nil, false
	}
	return nil, true
}

func (t *tour) hints() []keyHint {
	keys := []keyHint{{"↑↓", "step"}, {"enter", "run it here"}}
	if t.held {
		keys = []keyHint{{"enter", "approve or reject"}, {"↑↓", "step"}}
	}
	copyLabel := "copy curl"
	if t.pg() {
		copyLabel = "copy psql"
	} else if t.open != nil && t.steps[t.cur].Method == "GET" {
		keys = append(keys, keyHint{"o", "open in browser"})
	}
	return append(keys, keyHint{"c", copyLabel}, keyHint{"1", "see it in Wire"}, keyHint{"q", "quit"})
}

// introHeight is the least height that shows the introduction.
const introHeight = 26

func (t *tour) view(w, h int, now time.Time) string {
	done := 0
	for _, d := range t.done {
		if d {
			done++
		}
	}
	text := lipgloss.NewStyle().Width(w)
	intro := "Requests to " + t.ports.Listen + " go through the sidecar to an invented API. " +
		"Run each step here, or paste its curl into another terminal, then open Wire to see what the sidecar recorded."
	if t.pg() {
		intro = "Statements sent to " + t.ports.Listen + " go through the sidecar to hoop's demo database, " +
			"a read-only copy of the dellstore sample shop. " +
			"Run each step here, or paste its psql into another terminal, then open Wire to see what the sidecar recorded."
	}
	lines := []string{
		stStrong.Render("Try the demo") + stFaint.Render(fmt.Sprintf("   %d of %d done", done, len(t.steps))),
	}
	// In a small terminal the answer matters more than the introduction.
	if h >= introHeight {
		lines = append(lines, text.Inherit(stText).Render(intro))
	}
	lines = append(lines, "")
	titleW := 0
	for _, s := range t.steps {
		titleW = max(titleW, ansi.StringWidth(s.Title))
	}
	for i, s := range t.steps {
		mark := badge(fmt.Sprint(i+1), colPrimary)
		if t.done[i] {
			mark = stPrimary.Render(" ✓ ")
		}
		cursor, title := "  ", stText.Render(fmt.Sprintf("%-*s", titleW, s.Title))
		if i == t.cur {
			cursor, title = stPrimary.Render("› "), stStrong.Render(fmt.Sprintf("%-*s", titleW, s.Title))
		}
		target := t.summary(s)
		if s.Direct {
			target += stFaint.Render("  (" + t.ports.API + ", no sidecar)")
		}
		row := cursor + mark + "  " + title + "  " + stFaint.Render(target)
		if i == t.cur {
			row = withBackground(ansi.Truncate(row, w, "…"), w)
		}
		lines = append(lines, ansi.Truncate(row, w, "…"))
	}

	s := t.steps[t.cur]
	lines = append(lines, "", stLabel.Render(strings.ToUpper(s.Title)),
		text.Inherit(stText).Render("Expect: "+s.Expect),
		stFaint.Render("$ ")+stKey.Render(ansi.Truncate(s.Command(t.kind, t.ports), w-2, "…")))
	if t.flash != "" {
		lines = append(lines, stPrimary.Render(t.flash))
	}
	lines = append(lines, "")

	switch r := t.result; {
	case t.held:
		lines = append(lines, shimmer("⧗ Waiting for your approval…", now),
			ansi.Truncate(stText.Render("The AI analyzer held it. Press ")+stKey.Render("enter")+
				stText.Render(" to read why, then approve or reject it."), w, "…"))
	case t.running == t.cur:
		verb := "sending "
		if t.pg() {
			verb = "running "
		}
		lines = append(lines, shimmer(verb+t.summary(s)+"…", now))
	case r != nil && r.step == t.cur && r.err != nil:
		lines = append(lines, stDanger.Bold(true).Render("✕ "+r.err.Error()))
	case r != nil && r.step == t.cur:
		st := stPrimary
		if r.status >= 400 {
			st = stDanger.Bold(true)
		}
		lines = append(lines, st.Render(fmt.Sprintf("%d %s", r.status, t.statusText(r.status)))+
			stFaint.Render("  ·  "+short(r.dur)))
		if s.Agent {
			lines = append(lines, t.agentLines(text)...)
		}
		// Why says the AI agent was asked, which is not true with no decision.
		if !s.Agent || t.agent != nil {
			lines = append(lines, text.Inherit(stFaint).Render(s.Why))
		}
		lines = append(lines, t.next(), "")
		room := max(h-len(lines)-1, 3)
		body := strings.Split(strings.TrimRight(r.body, "\n"), "\n")
		for i, l := range body {
			if i == room {
				lines = append(lines, stFaint.Render(fmt.Sprintf("  … %d more lines", len(body)-room)))
				break
			}
			lines = append(lines, "  "+highlightMasked(ansi.Truncate(l, w-2, "…")))
		}
	default:
		lines = append(lines, stFaint.Render("Press enter to send it and see the answer here."))
	}
	if len(lines) > h {
		lines = lines[:h]
	}
	return strings.Join(lines, "\n")
}

// agentLabel says in words what each AI agent decision did.
var agentLabel = map[string]string{
	"allow":            "allow it",
	"warn":             "allow it with a warning",
	"block":            "block it",
	"require_approval": "ask for approval",
}

// agentLines is what the AI agent decided and why, and what a second AI agent
// decided when the first asked for approval. With no decision, it says so.
func (t *tour) agentLines(text lipgloss.Style) []string {
	if t.agent == nil {
		return []string{text.Inherit(stDanger).Render("No AI agent decided this one: the model did not rate it medium risk, " +
			"or this config does not hand medium risk off. See Wire (1). A demo config from an older version " +
			"does not have this step: set the demo up again to see it.")}
	}
	if t.agent.undecided() {
		return []string{text.Inherit(stDanger).Render("The AI agent did not answer, so the sidecar took the safe action: " +
			agentLabel[t.agent.action] + ". Run the step again.")}
	}
	label := agentLabel[t.agent.action]
	if label == "" {
		label = t.agent.action
	}
	lines := []string{stStrong.Render("The AI agent decided: ") + stPrimary.Bold(true).Render(label)}
	if t.agent.reason != "" {
		lines = append(lines, text.Inherit(stText).Render("Its reason: "+t.agent.reason))
	}
	if t.agent.approval != "" {
		lines = append(lines, stStrong.Render("A second AI agent decided: ")+stPrimary.Bold(true).Render(t.agent.approval))
		if t.agent.approvalReason != "" {
			lines = append(lines, text.Inherit(stText).Render("Its reason: "+t.agent.approvalReason))
		}
	}
	return lines
}

// next points at the first step not done yet, or at Wire once all are.
func (t *tour) next() string {
	for i, d := range t.done {
		if !d && i != t.cur {
			arrow := "↓"
			if i < t.cur {
				arrow = "↑"
			}
			return stText.Render("Next: ") + stKey.Render(arrow) + " " + stStrong.Render(t.steps[i].Title)
		}
	}
	return stPrimary.Render("✓ All done. ") + stText.Render("Press ") + stKey.Render("1") +
		stText.Render(" for Wire: every request above, as the sidecar recorded it.")
}

// pgTarget is where a tour statement goes: an address, and the TLS to speak
// there (nil for plaintext).
type pgTarget struct {
	addr string
	tls  *tls.Config
}

// sqlstateRefused is the SQLSTATE the sidecar's Postgres denial carries
// (proxy.PostgresError: 42501 insufficient_privilege, severity FATAL).
const sqlstateRefused = "42501"

// pgQuery runs one statement, over the simple query protocol the way psql
// does, as the demo's read-only role, and returns the result as the tour shows
// it: rows rendered as text, or a command tag. A Postgres error is an answer
// too, not a failure of the step: the sidecar's refusal is a 403 the view
// styles like a refused HTTP request, and any other (a mistyped column, a
// failed login) a 400 that carries the database's own message. Only a
// connection that never answered is the returned error.
func pgQuery(t pgTarget, sql string, timeout time.Duration) (tourResult, error) {
	host, port, err := net.SplitHostPort(t.addr)
	if err != nil {
		return tourResult{}, err
	}
	// pgx reads every PG* variable before it reads the connection string,
	// and has no way to skip them. So every setting one of them could feed
	// is given here, and a stray PGPORT or PGSSLMODE in the person's shell
	// cannot break the step or send it elsewhere. TLS is set below, after
	// parsing, so sslmode=disable only keeps the file settings unread.
	// PGSERVICE is the one a connection string cannot clear: a broken
	// service file fails the step with pgx's own message.
	cfg, err := pgx.ParseConfig(sidecardemo.ConnString([][2]string{
		{"host", host}, {"port", port},
		{"user", sidecardemo.PGUser}, {"password", sidecardemo.PGPassword}, {"passfile", ""},
		{"dbname", sidecardemo.PGDatabase},
		{"sslmode", "disable"}, {"sslrootcert", ""}, {"sslcert", ""}, {"sslkey", ""},
		{"sslpassword", ""}, {"sslsni", "1"}, {"sslnegotiation", "postgres"},
		{"connect_timeout", "10"}, {"target_session_attrs", "any"},
		{"min_protocol_version", "3.0"}, {"max_protocol_version", "3.0"},
	}...))
	if err != nil {
		return tourResult{}, err
	}
	cfg.TLSConfig, cfg.Fallbacks = t.tls, nil
	cfg.RuntimeParams = map[string]string{"application_name": "hoop sidecar demo"}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return pgAnswer(err)
	}
	// Close only sends Terminate. The answer is read in full before it runs,
	// so a close that fails cannot change it; its error is dropped on purpose.
	defer func() { _ = conn.Close(context.Background()) }()

	rows, err := conn.Query(ctx, sql)
	if err != nil {
		return pgAnswer(err)
	}
	var cols []string
	for _, f := range rows.FieldDescriptions() {
		cols = append(cols, f.Name)
	}
	var out [][]string
	for rows.Next() {
		raw := rows.RawValues()
		row := make([]string, len(raw))
		for i, v := range raw {
			if v == nil {
				row[i] = "NULL"
			} else {
				row[i] = string(v)
			}
		}
		out = append(out, row)
	}
	// rows.Close returns nothing; rows.Err reports what the read and the
	// close ran into, the server's own error frame included.
	rows.Close()
	if err := rows.Err(); err != nil {
		return pgAnswer(err)
	}
	if len(cols) == 0 {
		return tourResult{status: 200, body: rows.CommandTag().String()}, nil
	}
	return tourResult{status: 200, body: renderTable(cols, out)}, nil
}

// pgAnswer turns a Postgres error into the step's answer, and passes any other
// error through as the step's failure.
func pgAnswer(err error) (tourResult, error) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return tourResult{}, err
	}
	status := 400
	if pgErr.Code == sqlstateRefused && pgErr.Severity == "FATAL" {
		status = 403
	}
	return tourResult{status: status, body: pgErr.Message}, nil
}

// renderTable lays rows out as a simple fixed-width table, header first. The
// values are the ones the sidecar let through, so a masked column already
// reads [REDACTED:…] here and highlightMasked colors it.
func renderTable(cols []string, rows [][]string) string {
	width := make([]int, len(cols))
	for i, c := range cols {
		width[i] = ansi.StringWidth(c)
	}
	for _, r := range rows {
		for i, v := range r {
			if i < len(width) && ansi.StringWidth(v) > width[i] {
				width[i] = ansi.StringWidth(v)
			}
		}
	}
	pad := func(cells []string) string {
		parts := make([]string, len(cells))
		for i, v := range cells {
			n := 0
			if i < len(width) {
				n = width[i]
			}
			parts[i] = v + strings.Repeat(" ", max(n-ansi.StringWidth(v), 0))
		}
		return strings.TrimRight(strings.Join(parts, "  "), " ")
	}
	lines := []string{pad(cols)}
	sep := make([]string, len(cols))
	for i := range sep {
		sep[i] = strings.Repeat("-", width[i])
	}
	lines = append(lines, pad(sep))
	for _, r := range rows {
		lines = append(lines, pad(r))
	}
	return strings.Join(lines, "\n")
}

// highlightMasked draws a masked value in the brand blue, so the eye finds
// what the sidecar changed.
func highlightMasked(line string) string {
	i := strings.Index(line, "[REDACTED")
	if i < 0 {
		return stText.Render(line)
	}
	j := strings.Index(line[i:], "]")
	if j < 0 {
		return stText.Render(line)
	}
	return stText.Render(line[:i]) + stPrimary.Render(line[i:i+j+1]) + highlightMasked(line[i+j+1:])
}
