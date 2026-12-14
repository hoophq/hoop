import { Bot, Server, SlidersHorizontal, Users } from 'lucide-react'
import { recommendedForm } from '@/pages/Features/AiSessionAnalyzer/Create/useSidecarAiAnalyzerEditor'
import { HANDOFF_ACTION, REVIEW_ACTION } from '@/pages/sidecarRuleVocabulary'

/**
 * The use cases of the Policies step (presets in code), named by who
 * connects through the sidecar. A use case sets what the AI Analyzer profiles
 * can do (whether the caller can wait) and the
 * Guardrail templates to suggest beside each protocol's default. The analyzer
 * follows the caller, not the protocol: who calls decides whether a request
 * can wait for a person. Any edit moves the set to Custom, which the wizard
 * keeps until it closes. Why each one: journeys/sidecar-guided-setup.md.
 */

// The AI Analyzer rule profiles, from tight to open. What a level can do
// depends on the caller: a person or an AI agent can wait for an approval;
// an app or a service cannot, so its profiles block or warn instead.
//   wait: the caller can wait (DES-269: Balanced is the recommended rule).
//   app:  nothing waits.
const PROFILE_LEVELS = {
  strict: {
    wait: { low: 'allow', medium: REVIEW_ACTION, high: 'block' },
    app: { low: 'allow', medium: 'block', high: 'block' },
  },
  balanced: {
    wait: { low: 'allow', medium: HANDOFF_ACTION, high: REVIEW_ACTION },
    app: { low: 'allow', medium: 'warn', high: 'block' },
  },
  permissive: {
    wait: { low: 'allow', medium: 'allow', high: 'warn' },
    app: { low: 'allow', medium: 'allow', high: 'warn' },
  },
}

export const ANALYZER_PROFILES = [
  { id: 'strict', label: 'Strict' },
  { id: 'balanced', label: 'Balanced' },
  { id: 'permissive', label: 'Permissive' },
]
export const DEFAULT_PROFILE = 'balanced'
export const findProfile = (id) => ANALYZER_PROFILES.find((p) => p.id === id) ?? null

// The rule form of a profile. Every profile starts from the recommended
// form, so a hold waits for a person on high risk and for an AI agent on
// medium; Strict holds medium risk for a person. `levels` are the person's
// own actions, on top of the profile.
export function profileForm(profileId, caller, levels = null) {
  const base = recommendedForm()
  const form = { ...base, ...PROFILE_LEVELS[profileId][caller] }
  if (profileId === 'strict' && caller === 'wait') form.approval = { ...base.approval, medium: base.approval.high }
  return levels ? { ...form, ...levels } : form
}

export const PRESETS = [
  {
    id: 'agent',
    icon: Bot,
    title: 'An AI agent or assistant',
    short: 'AI agent',
    description: 'Risky actions wait for a person to approve.',
    caller: 'wait',
    suggestions: ['sql-block-unsafe-write', 'mcp-block-drop-tools', 'http-block-admin-paths'],
  },
  {
    id: 'app',
    icon: Server,
    title: 'An app or service',
    short: 'App or service',
    description: 'Risky actions are blocked. Nothing waits for a person.',
    caller: 'app',
    suggestions: ['pii-block-secrets'],
  },
  {
    id: 'people',
    icon: Users,
    title: 'People with their own tools',
    short: 'People',
    description: 'Risky actions wait for a person to approve.',
    caller: 'wait',
    suggestions: [],
  },
]

export const CUSTOM = {
  id: 'custom',
  icon: SlidersHorizontal,
  title: 'Custom',
  short: 'Custom',
  description: 'Your own set. A change to a use case moves it here.',
}

// The set Custom copies when it is picked first, before any other use case.
export const DEFAULT_PRESET = PRESETS[0].id

// Every template a preset suggests: what the free plan's one Guardrail can be
// swapped for.
export const ALL_SUGGESTIONS = [...new Set(PRESETS.flatMap((p) => p.suggestions))]

export const findPreset = (id) => PRESETS.find((p) => p.id === id) ?? null
