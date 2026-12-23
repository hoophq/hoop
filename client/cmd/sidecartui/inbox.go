package sidecartui

import (
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
)

// inbox is the bounded queue between what the daemon prints and the screen.
//
// Under traffic the screen takes fewer lines than the daemon prints, so a line
// waits behind thousands or finds no room. A line about a reload of the config
// file also goes ahead of them as a reloadMsg, for the open editor: it can say
// that a saved file needs a restart to apply.
type inbox struct {
	lines, reloads chan tea.Msg
	// dropped counts the lines that found no room.
	dropped atomic.Int64
}

func newInbox() *inbox {
	return &inbox{lines: make(chan tea.Msg, 8192), reloads: make(chan tea.Msg, 256)}
}

// push never blocks: the daemon does not wait for the screen.
func (b *inbox) push(msg tea.Msg) {
	if l, ok := msg.(logMsg); ok && aboutReload(LogRecord(l)) {
		b.pushReload(reloadMsg(l))
	}
	select {
	case b.lines <- msg:
	default:
		b.dropped.Add(1)
	}
}

// pushReload makes room by letting the oldest go: the last one is how the
// file stands.
func (b *inbox) pushReload(msg reloadMsg) {
	for {
		select {
		case b.reloads <- msg:
			return
		default:
		}
		select {
		case <-b.reloads:
		default:
		}
	}
}

// run sends each message to the screen until done is closed.
func (b *inbox) run(send func(tea.Msg), done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case msg := <-b.reloads:
			send(msg)
			continue
		default:
		}
		select {
		case <-done:
			return
		case msg := <-b.reloads:
			send(msg)
		case msg := <-b.lines:
			send(msg)
		}
	}
}
