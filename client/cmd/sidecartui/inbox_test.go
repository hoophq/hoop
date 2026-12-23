package sidecartui

import (
	"fmt"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// Under traffic the inbox is full of session lines. The sidecar's answer to a
// save still reaches the screen, ahead of them and in its own order.
func TestTheAnswerToASaveIsNotDroppedUnderTraffic(t *testing.T) {
	b := newInbox()
	for i := range 10_000 {
		b.push(logMsg{Level: "INFO", Msg: "session opened", Attrs: []Attr{{Key: "session", Value: fmt.Sprint(i)}}})
	}
	dropped := b.dropped.Load()
	if dropped == 0 {
		t.Fatal("the inbox is not full")
	}
	answers := []string{
		"listener started",
		"the config file changed the configuration beyond the rules; restart to apply it",
		"detector rebuild failed; keeping the running rules",
		"config file configuration applied",
	}
	for _, a := range answers {
		b.push(logMsg{Level: "WARN", Msg: a})
	}
	if n := b.dropped.Load(); n != dropped {
		t.Errorf("%d answers dropped", n-dropped)
	}
	done := make(chan struct{})
	var got []string
	b.run(func(m tea.Msg) {
		if got = append(got, m.(logMsg).Msg); len(got) == len(answers)+1 {
			close(done)
		}
	}, done)
	if want := append(answers, "session opened"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the screen got %q, want %q", got, want)
	}
}

// More reloads than their room fall back to the common one, and push never
// blocks.
func TestTheInboxNeverBlocks(t *testing.T) {
	b := newInbox()
	n := cap(b.reloads) + cap(b.lines)
	for range n + 5 {
		b.push(logMsg{Msg: "listener started"})
	}
	if got := b.dropped.Load(); got != 5 {
		t.Errorf("dropped %d of %d, want 5", got, n+5)
	}
}
