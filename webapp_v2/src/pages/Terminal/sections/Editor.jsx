import { useEffect, useMemo, useRef } from 'react'
import { Box, VisuallyHidden } from '@mantine/core'
import CodeMirror from '@uiw/react-codemirror'
import {
  copyLineDown,
  copyLineUp,
  cursorMatchingBracket,
  cursorSyntaxLeft,
  cursorSyntaxRight,
  deleteLine,
  indentLess,
  indentMore,
  indentSelection,
  insertNewlineAndIndent,
  moveLineDown,
  moveLineUp,
  selectLine,
  selectParentSyntax,
  selectSyntaxLeft,
  selectSyntaxRight,
  simplifySelection,
  toggleBlockComment,
  toggleComment,
} from '@codemirror/commands'
import { Prec } from '@codemirror/state'
import { EditorView, keymap } from '@codemirror/view'
import { materialDark, materialLight } from '@uiw/codemirror-theme-material'
import { showSnackbar } from '@/utils/snackbar'
import { modKey } from '../helpers'
import { languageExtension } from '../languages'
import classes from '../Terminal.module.css'

const BASIC_SETUP = { defaultKeymap: false, highlightSelectionMatches: false }
const CLIPBOARD_BLOCKED = 'Copy and cut are disabled by your administrator.'

// The first output tab carries data-focus-after-editor.
function leaveEditor(view) {
  const simple = view.state.selection.ranges.every((r) => r.from === r.to)
  if (!simple) return simplifySelection(view)
  view.contentDOM.blur()
  document.querySelector('[data-focus-after-editor]')?.focus()
  return true
}

const RUN_EVENT = 'terminal-run'

// The key commands live outside React: they hand the script to the editor wrapper.
const run = (pick) => (view) => {
  const script = pick(view)
  if (script === null) return true
  view.dom.dispatchEvent(new CustomEvent(RUN_EVENT, { bubbles: true, detail: script }))
  return true
}

const EDITOR_KEYMAP = [
  {
    key: 'Mod-Enter',
    preventDefault: true,
    run: run((view) => view.state.doc.toString()),
  },
  {
    key: 'Mod-Shift-Enter',
    preventDefault: true,
    run: run((view) => {
      const { from, to } = view.state.selection.main
      return from === to ? null : view.state.doc.sliceString(from, to)
    }),
  },
  { key: 'Alt-ArrowLeft', mac: 'Ctrl-ArrowLeft', run: cursorSyntaxLeft, shift: selectSyntaxLeft },
  { key: 'Alt-ArrowRight', mac: 'Ctrl-ArrowRight', run: cursorSyntaxRight, shift: selectSyntaxRight },
  { key: 'Alt-ArrowUp', run: moveLineUp },
  { key: 'Shift-Alt-ArrowUp', run: copyLineUp },
  { key: 'Alt-ArrowDown', run: moveLineDown },
  { key: 'Shift-Alt-ArrowDown', run: copyLineDown },
  { key: 'Escape', run: leaveEditor },
  { key: 'Enter', run: insertNewlineAndIndent },
  { key: 'Alt-l', mac: 'Ctrl-l', run: selectLine },
  { key: 'Mod-i', run: selectParentSyntax, preventDefault: true },
  { key: 'Mod-[', run: indentLess, preventDefault: true },
  { key: 'Mod-]', run: indentMore, preventDefault: true },
  { key: 'Mod-Alt-\\', run: indentSelection },
  { key: 'Shift-Mod-k', run: deleteLine },
  { key: 'Shift-Mod-\\', run: cursorMatchingBracket },
  { key: 'Mod-/', run: toggleComment },
  { key: 'Alt-A', run: toggleBlockComment },
]

const blockClipboard = () => {
  showSnackbar({ level: 'error', text: CLIPBOARD_BLOCKED })
  return true
}

const CLIPBOARD_KEYMAP = [
  { key: 'Mod-c', run: blockClipboard },
  { key: 'Mod-x', run: blockClipboard },
]

// CodeMirror writes the clipboard in its own copy handler (menu, context menu), before the page-wide block runs.
const swallow = (event) => {
  event.preventDefault()
  return true
}
const CLIPBOARD_EVENTS = Prec.highest(EditorView.domEventHandlers({ copy: swallow, cut: swallow }))

// onRun receives the whole script (Mod-Enter) or the selection (Mod-Shift-Enter).
export default function Editor({ value, onChange, language, dark, clipboardDisabled, onRun }) {
  const wrapper = useRef(null)
  useEffect(() => {
    const node = wrapper.current
    const handler = (e) => onRun(e.detail)
    node.addEventListener(RUN_EVENT, handler)
    return () => node.removeEventListener(RUN_EVENT, handler)
  }, [onRun])

  const extensions = useMemo(
    () => [
      Prec.highest(keymap.of(EDITOR_KEYMAP)),
      ...(clipboardDisabled ? [Prec.highest(keymap.of(CLIPBOARD_KEYMAP)), CLIPBOARD_EVENTS] : []),
      languageExtension(language),
    ],
    [language, clipboardDisabled],
  )

  return (
    <Box
      ref={wrapper}
      flex={1}
      mih={0}
      className={classes.editor}
      data-terminal-editor
      tabIndex={0}
      aria-label="Script editor. Press Escape to exit editor"
      aria-describedby="terminal-editor-instructions"
      onFocus={(e) => {
        if (e.target === e.currentTarget) e.currentTarget.querySelector('.cm-content')?.focus()
      }}
    >
      <VisuallyHidden id="terminal-editor-instructions">
        {`Script editor. Use Tab key to indent code. Press Escape to exit editor and move to output tabs. Press ${modKey()}+Enter to run script, ${modKey()}+Shift+Enter to run selected text.`}
      </VisuallyHidden>
      <CodeMirror
        value={value}
        height="100%"
        className={classes.codemirror}
        theme={dark ? materialDark : materialLight}
        basicSetup={BASIC_SETUP}
        extensions={extensions}
        onChange={onChange}
      />
    </Box>
  )
}
