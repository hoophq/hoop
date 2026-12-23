import { useEffect, useId, useRef } from 'react'
import { Box, Input } from '@mantine/core'
import { defaultKeymap, history, historyKeymap, indentWithTab } from '@codemirror/commands'
import { HighlightStyle, bracketMatching, indentOnInput, syntaxHighlighting } from '@codemirror/language'
import { yaml } from '@codemirror/lang-yaml'
import { lintGutter, setDiagnostics } from '@codemirror/lint'
import { Compartment, EditorState } from '@codemirror/state'
import {
  EditorView,
  drawSelection,
  highlightActiveLine,
  highlightActiveLineGutter,
  keymap,
  lineNumbers,
} from '@codemirror/view'
import { tags } from '@lezer/highlight'
import classes from './CodeEditor.module.css'
import { textEchoes } from './echoes'

// Colors are theme variables, so the editor follows the theme like any
// other component. The editor's own chrome (gutter, cursor, selection,
// problem marks) is styled in CodeEditor.module.css.
const highlight = HighlightStyle.define([
  { tag: [tags.propertyName, tags.definition(tags.propertyName)], color: 'var(--mantine-color-indigo-7)' },
  { tag: [tags.string, tags.special(tags.string)], color: 'var(--mantine-color-text)' },
  { tag: [tags.number, tags.bool, tags.null], color: 'var(--mantine-color-green-8)' },
  { tag: [tags.comment, tags.lineComment], color: 'var(--mantine-color-dimmed)', fontStyle: 'italic' },
  { tag: [tags.punctuation, tags.separator, tags.operator], color: 'var(--mantine-color-dimmed)' },
  { tag: [tags.labelName, tags.meta], color: 'var(--mantine-color-violet-7)' },
])

const LANGUAGES = { yaml }

// The problems as CodeMirror diagnostics: one per problem that has a line,
// spanning the whole line. A line past the end of the text is dropped: the
// text changed under a check that was still running.
function diagnostics(doc, problems) {
  return (problems ?? [])
    .filter((p) => Number.isInteger(p.line) && p.line >= 1 && p.line <= doc.lines)
    .map((p) => {
      const line = doc.line(p.line)
      // From the first character, so the indent is not underlined.
      const from = line.from + (line.text.length - line.text.trimStart().length)
      return { from: Math.min(from, line.to), to: line.to, severity: 'error', message: p.message }
    })
}

/**
 * A code editor: line numbers, syntax colors, undo, and a problem mark on
 * each line a problem names. CodeMirror 6 underneath; the page passes text
 * in and gets text out, and never sees an editor object.
 *
 * `value` is read once at mount and again whenever the page sets a text the
 * editor did not send, so a page can reset the text (after a save, a reload)
 * without remounting. `problems` is `[{ line, message }]`, line from 1.
 * `label` is shown above the editor, as a field's label, and names it.
 */
export default function CodeEditor({
  value,
  onChange,
  problems,
  language = 'yaml',
  readOnly = false,
  label,
  minHeight = 320,
  maxHeight,
}) {
  const host = useRef(null)
  const view = useRef(null)
  const onChangeRef = useRef(onChange)
  const editable = useRef(new Compartment())
  const echoes = useRef(textEchoes())
  const labelId = useId()

  useEffect(() => {
    onChangeRef.current = onChange
  }, [onChange])

  useEffect(() => {
    const lang = LANGUAGES[language]
    const state = EditorState.create({
      doc: value ?? '',
      extensions: [
        lineNumbers(),
        highlightActiveLineGutter(),
        highlightActiveLine(),
        drawSelection(),
        history(),
        indentOnInput(),
        bracketMatching(),
        lintGutter(),
        syntaxHighlighting(highlight),
        keymap.of([...defaultKeymap, ...historyKeymap, indentWithTab]),
        EditorState.tabSize.of(2),
        lang ? lang() : [],
        editable.current.of([EditorState.readOnly.of(readOnly), EditorView.editable.of(!readOnly)]),
        EditorView.contentAttributes.of(label ? { 'aria-labelledby': labelId } : {}),
        EditorView.updateListener.of((update) => {
          if (!update.docChanged) return
          const text = update.state.doc.toString()
          echoes.current.sent(text)
          onChangeRef.current?.(text)
        }),
      ],
    })
    view.current = new EditorView({ state, parent: host.current })
    return () => {
      view.current?.destroy()
      view.current = null
    }
    // The editor is built once; value, readOnly and problems are pushed below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [language])

  useEffect(() => {
    const v = view.current
    if (!v || value == null) return
    const current = v.state.doc.toString()
    if (current === value) {
      echoes.current.inSync()
      return
    }
    // An older text this editor sent: newer keys are already in it.
    if (echoes.current.isEcho(value)) return
    v.dispatch({ changes: { from: 0, to: current.length, insert: value } })
  }, [value])

  useEffect(() => {
    view.current?.dispatch({
      effects: editable.current.reconfigure([EditorState.readOnly.of(readOnly), EditorView.editable.of(!readOnly)]),
    })
  }, [readOnly])

  useEffect(() => {
    const v = view.current
    if (!v) return
    v.dispatch(setDiagnostics(v.state, diagnostics(v.state.doc, problems)))
  }, [problems, value])

  const box = (
    <Box ref={host} className={classes.root} mih={minHeight} mah={maxHeight} data-readonly={readOnly || undefined} />
  )
  if (!label) return box
  // The label is a div: a <label> names only a form control, and the text
  // is an editable element, named through aria-labelledby.
  return (
    <Input.Wrapper label={label} labelElement="div" labelProps={{ id: labelId }}>
      {box}
    </Input.Wrapper>
  )
}
