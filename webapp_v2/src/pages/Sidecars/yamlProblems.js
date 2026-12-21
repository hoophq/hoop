// Where each problem the gateway returns sits in the YAML text (YED-17). The
// gateway checks the decoded document, so its messages name keys and
// listeners, not lines; the editor finds the line from the text it holds.
//
// Four rules, first match wins:
//   1. a YAML syntax error names its line ("yaml: line 7: ...");
//   2. an unknown key goes to the first line that sets that key;
//   3. a problem that starts with a listener's name, bare ("pg: ...") or as
//      the gateway quotes it ('listener "pg": ...'), goes to that listener's
//      `name:` line;
//   4. anything else has no line and shows above the text.

const SYNTAX_LINE = /\byaml: line (\d+):/
const UNKNOWN_FIELD = /unknown field "([^"]+)"/

const escape = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

// A line that sets `key`: optional indent, an optional list dash, the key bare
// or quoted, then a colon.
function keyLine(lines, key) {
  const re = new RegExp(`^\\s*(?:-\\s+)?(?:${escape(key)}|"${escape(key)}"|'${escape(key)}')\\s*:`)
  const i = lines.findIndex((l) => re.test(l))
  return i === -1 ? null : i + 1
}

const indentOf = (line) => line.length - line.trimStart().length
const blank = (line) => line.trim() === '' || line.trimStart().startsWith('#')
const unquote = (v) => v.trim().replace(/^(["'])(.*)\1$/, '$2')

// The `name:` line of each listener under the top-level `listeners:` key, by
// name. A listener's keys sit one level under its dash, so a `name:` deeper
// down (a guardrail rule, a mask rule) is not the listener's.
export function listenerNameLines(text) {
  const lines = text.split('\n')
  const start = lines.findIndex((l) => /^listeners\s*:\s*$/.test(l))
  const out = new Map()
  if (start === -1) return out
  // Set by the first item: the column of its dash, and the column its keys
  // start at ("  - name: pg" is 2 and 4).
  let dashCol = null
  let keyCol = null
  for (let i = start + 1; i < lines.length; i++) {
    const line = lines[i]
    if (blank(line)) continue
    if (indentOf(line) === 0) break
    const dash = line.match(/^(\s*)-(\s+)(.*)$/)
    if (dash && dashCol === null) {
      dashCol = dash[1].length
      keyCol = dashCol + 1 + dash[2].length
    }
    let entry = null
    if (dash && dash[1].length === dashCol) entry = dash[3]
    else if (indentOf(line) === keyCol) entry = line.trim()
    const name = entry?.match(/^name\s*:\s*(.+)$/)
    if (name && !out.has(unquote(name[1]))) out.set(unquote(name[1]), i + 1)
  }
  return out
}

/**
 * Splits the gateway's problems into those with a line and those without.
 * `problems` is a list of strings. Returns `{ lined: [{ line, message }],
 * unlined: [message] }`, each in the order the gateway gave.
 */
export function placeProblems(text, problems) {
  const lines = (text ?? '').split('\n')
  const names = listenerNameLines(text ?? '')
  const lined = []
  const unlined = []
  for (const message of problems ?? []) {
    let line = null
    const syntax = message.match(SYNTAX_LINE)
    const unknown = message.match(UNKNOWN_FIELD)
    if (syntax) {
      line = Number(syntax[1])
    } else if (unknown) {
      line = keyLine(lines, unknown[1])
    } else {
      // The longest name first, so "pg-replica" is not read as "pg".
      const owner = [...names.keys()]
        .sort((a, b) => b.length - a.length)
        .find(
          (name) =>
            message.startsWith(`${name}:`) ||
            message.startsWith(`${name} `) ||
            message.startsWith(`listener "${name}"`),
        )
      if (owner) line = names.get(owner)
    }
    if (line && line >= 1 && line <= lines.length) lined.push({ line, message })
    else unlined.push(message)
  }
  return { lined, unlined }
}
