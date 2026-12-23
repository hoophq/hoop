import { EyeOff, Package, Shield, Sparkles, UserCheck } from 'lucide-react'

// The features active on a role, from effective_features: the gateway resolves
// it as it enforces, rules through an attribute included. Null (unknown, or a
// list row) reads as nothing active, as in CLJS.
const on = (role, ...path) => Boolean(path.reduce((v, k) => v?.[k], role?.effective_features))

export const FEATURES = [
  {
    id: 'access-request',
    name: 'Access Requests',
    icon: UserCheck,
    description: 'Sends the query for approval before it executes.',
    color: 'indigo',
    // The Terminal runs a command: the "jit" rule governs native clients only.
    active: (role) => on(role, 'access_request', 'command') || on(role, 'access_request', 'legacy_reviewers'),
  },
  {
    id: 'guardrails',
    name: 'Guardrails',
    icon: Shield,
    description: 'Validates the query against active rules; blocks if a rule is violated.',
    color: 'blue',
    active: (role) => on(role, 'guardrails'),
  },
  {
    id: 'mandatory-metadata',
    name: 'Mandatory Metadata Fields',
    icon: Package,
    description: 'Requires the user to fill in required fields before the session starts.',
    color: 'orange',
    active: (role) => on(role, 'mandatory_metadata'),
  },
  {
    id: 'ai-analyzer',
    name: 'AI Analyzer',
    icon: Sparkles,
    description: 'Analyzes the session in real time and flags risk-based actions.',
    color: 'pink',
    active: (role) => on(role, 'ai_session_analyzer'),
  },
  {
    id: 'jira-templates',
    name: 'Jira Templates',
    description: 'Automatically creates a Jira ticket to log the data access event.',
    image: '/icons/icon-jira.svg',
    active: (role) => on(role, 'jira_templates'),
  },
  {
    id: 'live-data-masking',
    name: 'Live Data Masking',
    icon: EyeOff,
    description: 'Masks sensitive fields in query results in real time.',
    color: 'violet',
    active: (role) => on(role, 'data_masking'),
  },
]

export const activeFeatures = (role) => FEATURES.filter((f) => f.active(role))
