import { MSSQL, MySQL, PLSQL, PostgreSQL, sql } from '@codemirror/lang-sql'
import { StreamLanguage } from '@codemirror/language'
import { clojure } from '@codemirror/legacy-modes/mode/clojure'
import { javascript } from '@codemirror/legacy-modes/mode/javascript'
import { python } from '@codemirror/legacy-modes/mode/python'
import { ruby } from '@codemirror/legacy-modes/mode/ruby'
import { shell } from '@codemirror/legacy-modes/mode/shell'
import { elixir } from 'codemirror-lang-elixir'

const stream = (mode) => () => StreamLanguage.define(mode)

// The 12 editor languages of the CLJS Terminal; anything else is shell.
const LANGUAGES = {
  postgres: () => sql({ dialect: PostgreSQL }),
  mysql: () => sql({ dialect: MySQL }),
  mssql: () => sql({ dialect: MSSQL }),
  oracledb: () => sql({ dialect: PLSQL }),
  'command-line': stream(shell),
  javascript: stream(javascript),
  nodejs: stream(javascript),
  mongodb: stream(javascript),
  'ruby-on-rails': stream(ruby),
  python: stream(python),
  clojure: stream(clojure),
  elixir: () => elixir(),
}

export const EDITOR_LANGUAGES = Object.keys(LANGUAGES)

export const languageExtension = (language) => (LANGUAGES[language] || LANGUAGES['command-line'])()
