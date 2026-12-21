// The page passes the editor's own text back as `value`. React can deliver
// an older text after newer keys are already in the editor, so replacing the
// editor's text with it would undo those keys. textEchoes tells such an echo
// from a text the page set itself (after a save, a reload).
export function textEchoes(limit = 64) {
  let sent = []
  return {
    // sent records a text the editor gave the page.
    sent(text) {
      sent.push(text)
      if (sent.length > limit) sent = sent.slice(-limit)
    },
    // inSync forgets every text sent: the page shows what the editor holds.
    inSync() {
      sent = []
    },
    // isEcho reports whether value is a text the editor sent and the page has
    // not passed back yet. It forgets that text and every one sent before it.
    isEcho(value) {
      const at = sent.indexOf(value)
      if (at < 0) {
        sent = []
        return false
      }
      sent = sent.slice(at + 1)
      return true
    },
  }
}
