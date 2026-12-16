import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { describe, expect, it } from 'vitest'

// SimpleTable is for plain values inside a Table, never a table of its own
// (components/SimpleTable). These pages used the old data table as their
// own table before Table existed, and pass `legacyStandalone` to keep it.
// The list only shrinks: move a page to Table, then take it off. A new file
// that needs a table uses Table.

const LEGACY = [
  'src/pages/Agents/Create/DeploymentInstructions.jsx',
  'src/pages/AiAgentsIdentities/index.jsx',
  'src/pages/Features/AiSessionAnalyzer/sections/SidecarAnalyzers.jsx',
  'src/pages/Integrations/AwsConnect/Setup/sections/ResourcesStep.jsx',
  'src/pages/Integrations/AwsConnect/components/TreeTable.jsx',
  'src/pages/Integrations/Slack/SidecarSlackChannelsTab.jsx',
  'src/pages/JiraTemplates/Form/sections/AutomatedMappingTable.jsx',
  'src/pages/JiraTemplates/Form/sections/CmdbTable.jsx',
  'src/pages/JiraTemplates/Form/sections/PresetMappingTable.jsx',
  'src/pages/JiraTemplates/Form/sections/PromptsTable.jsx',
  'src/pages/Organization/Users/index.jsx',
  'src/pages/Reviews/sections/ReviewsTable.jsx',
  'src/pages/Rulepacks/Detail/RolesTab.jsx',
  'src/pages/Sessions/sections/SessionsTable.jsx',
  'src/pages/Settings/ApiKeys/index.jsx',
  'src/pages/Settings/AuditLogs/index.jsx',
  'src/pages/Settings/Experimental/index.jsx',
  'src/pages/Settings/License/index.jsx',
  'src/pages/Sidecars/sections/ListenersTable.jsx',
  'src/pages/Sidecars/sections/SidecarsTable.jsx',
]

const ROOT = join(import.meta.dirname, '..')

function files(dir) {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) return files(path)
    return /\.jsx?$/.test(name) ? [path] : []
  })
}

describe('SimpleTable legacyStandalone', () => {
  it('is passed only by the legacy pages', () => {
    const users = [...files(join(ROOT, 'src')), ...files(join(ROOT, 'design-system'))]
      .filter((file) => /<SimpleTable\b[^>]*\blegacyStandalone\b/.test(readFileSync(file, 'utf8')))
      .map((file) => relative(ROOT, file))
      .filter((file) => !file.startsWith('src/components/SimpleTable/'))
      .sort()
    expect(users).toEqual([...LEGACY].sort())
  })
})
