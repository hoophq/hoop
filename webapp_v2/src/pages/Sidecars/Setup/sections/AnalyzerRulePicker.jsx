import { useState } from 'react'
import { Group, Stack, Text } from '@mantine/core'
import { ChevronDown, ChevronUp } from 'lucide-react'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import Checkbox from '@/components/Checkbox'
import Radio from '@/components/Radio'
import Select from '@/components/Select'
import { analyzerActionsFor } from '@/pages/sidecarRuleVocabulary'
import { ANALYZER_PROFILES, DEFAULT_PROFILE, findProfile } from '../presets'
import { analyzerSpec, ownRuleChoice, ownRuleOf, specSummary } from '../wizard'

const LEVELS = [
  { key: 'low', label: 'Low risk' },
  { key: 'medium', label: 'Medium risk' },
  { key: 'high', label: 'High risk' },
]
// Rego needs a policy the setup does not write.
const LEVEL_ACTIONS = analyzerActionsFor()
  .filter((a) => a.value !== 'defer')
  .map(({ value, label }) => ({ value, label }))
// The org's own rules shown before "Show all".
const FIRST_RULES = 3

function Heading({ children }) {
  return (
    <Text size="sm" fw={600}>
      {children}
    </Text>
  )
}

function Dimmed({ children }) {
  return (
    <Text size="sm" c="dimmed">
      {children}
    </Text>
  )
}

// The levels of a profile, prefilled, for a person who wants to change them.
function LevelSelects({ spec, onChange }) {
  return (
    <Group gap="md" grow align="flex-start">
      {LEVELS.map(({ key, label }) => (
        <Select
          key={key}
          label={label}
          data={LEVEL_ACTIONS}
          value={spec[key] ?? null}
          onChange={(v) => v && onChange(key, v)}
          allowDeselect={false}
        />
      ))}
    </Group>
  )
}

/**
 * The AI Analyzer rule of the Policies step, compact by default: a profile
 * from tight to open (the use case's caller decides what each can do), or one
 * of the org's own rules. "Customize levels" opens each level, prefilled.
 * "Applies to" picks the listeners; all of them by default.
 */
export default function AnalyzerRulePicker({ rule, lanes, offLanes, ownRules, onChange }) {
  const [open, setOpen] = useState(false)
  const [allRules, setAllRules] = useState(false)
  const own = ownRuleOf(rule.choice)
  const spec = own ? null : analyzerSpec(rule, 'preview')
  const shownRules = allRules ? ownRules : ownRules.slice(0, FIRST_RULES)
  const chosen = rule.lanes ?? lanes

  const pick = (choice) => {
    onChange({ ...rule, choice, levels: null })
    if (ownRuleOf(choice)) setOpen(false)
  }
  const setLevel = (key, value) => onChange({ ...rule, levels: { ...(rule.levels ?? {}), [key]: value } })
  const toggleLane = (name, on) => {
    const next = on ? [...chosen, name] : chosen.filter((l) => l !== name)
    onChange({ ...rule, lanes: next.length === lanes.length ? null : lanes.filter((l) => next.includes(l)) })
  }

  return (
    <Stack gap="lg">
      <Radio.Group value={rule.choice} onChange={pick} aria-label="AI Analyzer rule">
        <Stack gap="md">
          <Heading>Suggested</Heading>
          {ANALYZER_PROFILES.map((p) => {
            const customized = rule.choice === p.id && rule.levels
            return (
              <Radio
                key={p.id}
                value={p.id}
                label={
                  <Group gap="xs" component="span">
                    {customized ? `${p.label}, customized` : p.label}
                    {p.id === DEFAULT_PROFILE && (
                      <Badge color="indigo" variant="light" component="span">
                        Recommended
                      </Badge>
                    )}
                  </Group>
                }
                description={specSummary(
                  rule.choice === p.id ? spec : analyzerSpec({ ...rule, choice: p.id, levels: null }, 'preview'),
                )}
              />
            )
          })}
          {ownRules.length > 0 && <Heading>Your rules</Heading>}
          {shownRules.map((r) => (
            <Radio
              key={r.name}
              value={ownRuleChoice(r.name)}
              label={r.name}
              description={specSummary(r.sidecar_spec)}
            />
          ))}
          {ownRules.length > FIRST_RULES && (
            <Button variant="subtle" size="sm" w="fit-content" onClick={() => setAllRules(!allRules)}>
              {allRules ? 'Show fewer' : `Show all ${ownRules.length} rules`}
            </Button>
          )}
        </Stack>
      </Radio.Group>

      {own ? (
        <Dimmed>{`Change the levels of ${own} on the AI Analyzer page.`}</Dimmed>
      ) : (
        <Stack gap="sm">
          <Group gap="sm">
            <Button
              variant="secondary"
              size="sm"
              rightSection={
                open ? <ChevronUp size={14} aria-hidden="true" /> : <ChevronDown size={14} aria-hidden="true" />
              }
              onClick={() => setOpen(!open)}
              aria-expanded={open}
            >
              Customize levels
            </Button>
            {rule.levels && (
              <Button variant="subtle" size="sm" onClick={() => onChange({ ...rule, levels: null })}>
                {`Reset to ${findProfile(rule.choice)?.label ?? 'the profile'}`}
              </Button>
            )}
          </Group>
          {open && <LevelSelects spec={spec} onChange={setLevel} />}
        </Stack>
      )}

      <Stack gap="xs">
        <Heading>Applies to</Heading>
        <Group gap="lg">
          {lanes.map((name) => (
            <Checkbox
              key={name}
              label={name}
              checked={chosen.includes(name)}
              onChange={(e) => toggleLane(name, e.currentTarget.checked)}
            />
          ))}
        </Group>
        <Dimmed>
          {chosen.length === lanes.length
            ? 'Every listener of the sidecar that can run it.'
            : chosen.length === 0
              ? 'No listener. The AI Analyzer rates nothing.'
              : `${chosen.length} of ${lanes.length} listeners.`}
        </Dimmed>
        {offLanes.map((l) => (
          <Dimmed key={l.name}>{`${l.name}: off. ${l.reason}`}</Dimmed>
        ))}
      </Stack>
    </Stack>
  )
}
