// Package sidecardemo serves the demo API the first-run screen's "Demo"
// choice puts behind a sidecar: a small JSON API over fake users, so a person
// with no database at hand can watch the sidecar mask an email and refuse a
// DELETE. Every value in it is invented.
package sidecardemo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hoophq/hoop/sidecar/analyzer"
)

// Addr is where the demo API prefers to listen: loopback, beside the demo
// listener that fronts it. The setup screen moves both to free ports when
// another program holds these.
const Addr = "127.0.0.1:18081"

// ListenAddr is where the demo listener prefers to accept clients.
const ListenAddr = "127.0.0.1:18080"

// Ports are where one demo actually runs: the sidecar listener clients
// send to, and the upstream behind it (the HTTP API or the Postgres database).
type Ports struct{ Listen, API string }

// DefaultPorts are the preferred addresses for the HTTP demo.
var DefaultPorts = Ports{Listen: ListenAddr, API: Addr}

// Kind is which demo a config runs: the HTTP API, or the Postgres database.
// The two are the same idea over two protocols, so they share this package's
// users and the "Try it" machinery and differ only in the steps and the
// command each step is copied as.
type Kind string

const (
	KindHTTP     Kind = "http"
	KindPostgres Kind = "postgres"
)

// DefaultPortsFor are the preferred addresses for a demo of the given kind.
func DefaultPortsFor(kind Kind) Ports {
	if kind == KindPostgres {
		return PGDefaultPorts
	}
	return DefaultPorts
}

// StepsFor is the guided demo for the given kind.
func StepsFor(kind Kind) []Step {
	if kind == KindPostgres {
		return PGSteps
	}
	return Steps
}

// Step is one beat of the guided demo: a request, what to look for in the
// answer, and what the sidecar did to produce it.
type Step struct {
	Title string
	// Method, Path and Body describe an HTTP step; SQL holds the statement of
	// a Postgres step. A step carries one or the other, never both.
	Method, Path string
	Body         string
	SQL          string
	// Direct sends the request to the upstream itself, around the sidecar, so
	// the person can compare.
	Direct bool
	// Expect is what the answer shows; Why is what the sidecar did.
	Expect, Why string
	// SeenKind and SeenOp name the audit event the step produces, so a
	// request sent from another terminal ticks the step too. Empty for a
	// direct request, which the sidecar never sees.
	SeenKind, SeenOp string
	// SeenTable, when set, is a table the event must name too: two Postgres
	// steps are both a SELECT, and only the table tells them apart.
	SeenTable string
	// SeenRisk, when set, is the AI analyzer's risk level the event must
	// carry (metadata risk_level): the AI step is a read like the others.
	SeenRisk string
	// Approval marks the step the AI analyzer holds for the person at the
	// terminal: it waits for their decision, not for a quick answer.
	Approval bool
	// Agent marks the step the analyzer hands to an AI agent, which decides
	// without asking the person. The tour shows its decision and reason.
	Agent bool
}

// Command is the step as a shell command to paste into another terminal: curl
// for an HTTP step, psql for a Postgres one.
func (s Step) Command(kind Kind, p Ports) string {
	if kind == KindPostgres {
		return s.Psql(p)
	}
	return s.Curl(p)
}

// URL is where the step sends its request.
func (s Step) URL(p Ports) string {
	host := p.Listen
	if s.Direct {
		host = p.API
	}
	return "http://" + host + s.Path
}

// Curl is the step as a command to paste into another terminal.
func (s Step) Curl(p Ports) string {
	c := "curl -s"
	if s.Method != "GET" {
		c += " -X " + s.Method
	}
	if s.Body != "" {
		c += " -H 'content-type: application/json' -d '" + s.Body + "'"
	}
	return c + " " + s.URL(p)
}

// Steps is the guided demo, in the order a person should take it.
var Steps = []Step{
	{
		Title: "See masking", Method: "GET", Path: "/users",
		Expect:   "Emails, phone numbers and card numbers come back as [REDACTED:TYPE].",
		Why:      "The default masking rule \"hoop-default\" found each value in the response and rewrote it before the client saw it.",
		SeenKind: "masked", SeenOp: "get",
	},
	{
		Title: "See a guardrail", Method: "DELETE", Path: "/users/1",
		Expect:   "403: the request never reaches the API.",
		Why:      "The default guardrail \"no-deletes\" matched the DELETE operation and the sidecar answered for the API.",
		SeenKind: "violation", SeenOp: "delete",
	},
	{
		Title: "Ask for approval", Method: "GET", Path: "/users/export", Approval: true,
		Expect:   "Held: the AI rates the export high risk and asks you. Press enter to decide.",
		Why:      "The AI analyzer rated the request high risk, so the sidecar held it until you decided. Approved, it reaches the API and the answer is still masked; rejected, the client gets the reason.",
		SeenKind: "statement", SeenOp: "get", SeenRisk: "high",
	},
	{
		Title: "Let the AI decide", Method: "GET", Path: "/users/1/billing", Agent: true,
		Expect:   "An AI agent decides whether this medium risk request runs. You are not asked.",
		Why:      "The AI analyzer rated the request medium risk and handed it to an AI agent, which can allow it, allow it with a warning, block it or ask for approval.",
		SeenKind: "statement", SeenOp: "get", SeenRisk: "medium",
	},
	{
		Title: "Write through it", Method: "POST", Path: "/users",
		Body:     `{"name":"Ada Lovelace","email":"ada@example.com"}`,
		Expect:   "201 with the new user, its email masked on the way back.",
		Why:      "Allowed writes pass through and are recorded in the audit trail like every statement.",
		SeenKind: "statement", SeenOp: "post",
	},
	{
		Title: "Compare: no sidecar", Method: "GET", Path: "/users/2", Direct: true,
		Expect: "The real email, phone and card number, because this request went around the sidecar.",
		Why:    "This request went straight to the API. Only traffic sent to the sidecar listener is inspected.",
	},
}

// TryCommands are the steps as commands, for the config header and the
// dashboard notes.
func TryCommands(kind Kind, p Ports) []string {
	steps := StepsFor(kind)
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, s.Command(kind, p))
	}
	return out
}

type user struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Phone string `json:"phone,omitempty"`
	Card  string `json:"card,omitempty"`
	Plan  string `json:"plan"`
}

// billing is what a user pays, invented like the user.
type billing struct {
	UserID     int    `json:"user_id"`
	Name       string `json:"name"`
	Plan       string `json:"plan"`
	MonthlyUSD int    `json:"monthly_usd"`
}

func billingOf(u user) billing {
	return billing{u.ID, u.Name, u.Plan, map[string]int{"enterprise": 900, "team": 120}[u.Plan]}
}

func seed() []user {
	return []user{
		{1, "Grace Hopper", "grace.hopper@example.com", "+1 202 555 0143", "4111 1111 1111 1111", "enterprise"},
		{2, "Alan Turing", "alan.turing@example.org", "+44 20 7946 0958", "5500 0000 0000 0004", "team"},
		{3, "Katherine Johnson", "kjohnson@example.net", "+1 757 555 0199", "3400 0000 0000 009", "free"},
		{4, "Linus Torvalds", "linus@example.com", "+358 40 555 0175", "", "free"},
	}
}

// Server is the demo API. Its state lives in memory and resets per process.
type Server struct {
	mu    sync.Mutex
	users []user
	next  int
}

// NewServer returns a demo API holding the seed users.
func NewServer() *Server {
	s := &Server{users: seed()}
	s.next = len(s.users) + 1
	return s
}

// HeaderWait is how long the demo API waits for a request's headers: the
// time a held request waits for its approval, and a margin.
const HeaderWait = analyzer.ReviewWait + time.Minute

// Serve listens on addr until ctx ends. A port already taken is returned at
// once: booting a demo whose upstream is someone else's server would show
// that server's data under the demo's name.
func Serve(ctx context.Context, addr string) (<-chan error, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("the demo API cannot listen on %s: %w", addr, err)
	}
	// The sidecar opens its upstream connection when the client connects,
	// then holds the AI step's request until a person decides. The API
	// waits for the request as long as a hold waits (analyzer.ReviewWait),
	// or the approved request finds the connection closed.
	srv := &http.Server{Handler: NewServer().Handler(), ReadHeaderTimeout: HeaderWait}
	done := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		done <- err
	}()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	return done, nil
}

// Handler routes the demo API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"about": "hoop sidecar demo API: invented users behind an inspecting sidecar",
			"try":   "send requests through the sidecar listener in front of this API",
		})
	})
	mux.HandleFunc("GET /users", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		writeJSON(w, http.StatusOK, s.users)
	})
	mux.HandleFunc("GET /users/export", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Disposition", `attachment; filename="users.json"`)
		writeJSON(w, http.StatusOK, s.users)
	})
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if i := s.find(r.PathValue("id")); i >= 0 {
			writeJSON(w, http.StatusOK, s.users[i])
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such user"})
	})
	mux.HandleFunc("GET /users/{id}/billing", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if i := s.find(r.PathValue("id")); i >= 0 {
			writeJSON(w, http.StatusOK, billingOf(s.users[i]))
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such user"})
	})
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, r *http.Request) {
		var u user
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&u); err != nil || strings.TrimSpace(u.Name) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": `send {"name": "...", "email": "..."}`})
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		u.ID, u.Plan = s.next, "free"
		s.next++
		s.users = append(s.users, u)
		writeJSON(w, http.StatusCreated, u)
	})
	mux.HandleFunc("DELETE /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		i := s.find(r.PathValue("id"))
		if i < 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such user"})
			return
		}
		s.users = append(s.users[:i], s.users[i+1:]...)
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func (s *Server) find(id string) int {
	n, err := strconv.Atoi(id)
	if err != nil {
		return -1
	}
	for i, u := range s.users {
		if u.ID == n {
			return i
		}
	}
	return -1
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
