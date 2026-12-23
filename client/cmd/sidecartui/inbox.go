package sidecartui

import (
	"slices"
	"sync"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
)

// maxReloads bounds the reload lines that wait for the screen.
const maxReloads = 256

// inbox is the bounded queue between what the daemon prints and the screen.
//
// Under traffic the screen takes fewer lines than the daemon prints, so a line
// waits behind thousands or finds no room. A line about a reload of the config
// file also goes ahead of them as a reloadMsg, for the open editor: it can say
// that a saved file needs a restart to apply.
type inbox struct {
	lines chan tea.Msg
	// dropped counts the lines that found no room.
	dropped atomic.Int64

	mu      sync.Mutex
	reloads []reloadMsg
	// reloaded wakes run when reloads grows.
	reloaded chan struct{}
}

func newInbox() *inbox {
	return &inbox{lines: make(chan tea.Msg, 8192), reloaded: make(chan struct{}, 1)}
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

// pushReload makes room by letting go of the oldest line about one listener: a
// reload can print hundreds of them, and one line that says how the file
// stands. With none of them, the oldest line goes.
func (b *inbox) pushReload(msg reloadMsg) {
	b.mu.Lock()
	b.reloads = append(b.reloads, msg)
	if len(b.reloads) > maxReloads {
		i := slices.IndexFunc(b.reloads, func(m reloadMsg) bool { return aboutListener(LogRecord(m)) })
		b.reloads = slices.Delete(b.reloads, max(i, 0), max(i, 0)+1)
	}
	b.mu.Unlock()
	select {
	case b.reloaded <- struct{}{}:
	default:
	}
}

// nextReload takes the oldest reload line that waits.
func (b *inbox) nextReload() (msg reloadMsg, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.reloads) == 0 {
		return msg, false
	}
	msg = b.reloads[0]
	b.reloads = slices.Delete(b.reloads, 0, 1)
	return msg, true
}

// run sends each message to the screen until done is closed.
func (b *inbox) run(send func(tea.Msg), done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		default:
		}
		if msg, ok := b.nextReload(); ok {
			send(msg)
			continue
		}
		select {
		case <-done:
			return
		case <-b.reloaded:
		case msg := <-b.lines:
			send(msg)
		}
	}
}
