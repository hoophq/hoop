package krb5

import (
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// keptWait bounds the wait for the KDC when a kept ticket exists: a login
// runs under the relay's 10 s dial timeout (proxy.runLogin), and gokrb5
// waits 5 s for each KDC address that does not answer.
const keptWait = 3 * time.Second

// ticketKey names one kept ticket: the ccache or keytab file, the client
// principal it gave, and the service the ticket is for.
type ticketKey struct{ file, principal, spn string }

type keptTicket struct {
	ticket
	down bool
}

// tickets keeps the last service ticket of each identity and service, in
// memory, and presents it while the KDC is down.
type tickets struct {
	log  *slog.Logger
	wait time.Duration
	now  func() time.Time

	mu   sync.Mutex
	kept map[ticketKey]*keptTicket
}

func newTickets() *tickets {
	return &tickets{
		log:  slog.Default().With("source", SourceName),
		wait: keptWait,
		now:  time.Now,
		kept: map[ticketKey]*keptTicket{},
	}
}

// valid returns the kept ticket of key while it is before its end time.
// At the end time the ticket is dropped and never presented again. The
// entry stays, so the end of an outage is still logged. The caller holds
// mu.
func (t *tickets) valid(key ticketKey) *keptTicket {
	k := t.kept[key]
	if k == nil {
		return nil
	}

	if !t.now().Before(k.end) {
		k.ticket = ticket{}

		return nil
	}

	return k
}

func (t *tickets) holds(key ticketKey) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.valid(key) != nil
}

// record applies the outcome of a ticket request, also of one whose login
// waits for it no more. A ticket is kept and an outage changes nothing.
// Any other failure forgets the kept ticket: the KDC answered with an
// error, or the material gives no ticket now.
func (t *tickets) record(key ticketKey, name string, tk ticket, err error) {
	switch {
	case err == nil:
		t.keep(key, name, tk)

	case !kdcDown(err):
		t.mu.Lock()
		delete(t.kept, key)
		t.mu.Unlock()
	}
}

func (t *tickets) keep(key ticketKey, name string, tk ticket) {
	t.mu.Lock()
	prev := t.kept[key]
	t.kept[key] = &keptTicket{ticket: tk}
	t.mu.Unlock()

	if prev != nil && prev.down {
		t.log.Info("the KDC answers again", "credential", name)
	}
}

// present returns the kept ticket of key for a login the KDC did not
// answer. The first such login of an outage is logged.
func (t *tickets) present(key ticketKey, name string, cause error) (ticket, bool) {
	t.mu.Lock()
	k := t.valid(key)
	if k == nil {
		t.mu.Unlock()

		return ticket{}, false
	}

	first := !k.down
	k.down = true
	last := k.ticket
	t.mu.Unlock()

	if first {
		t.log.Warn("the KDC is down; the last service ticket stays in use", "credential", name, "error", cause)
	}

	return last, true
}

// noAnswer is the cause logged when the bounded wait ends first.
func (t *tickets) noAnswer() error {
	return fmt.Errorf("the KDC did not answer in %s", t.wait)
}
