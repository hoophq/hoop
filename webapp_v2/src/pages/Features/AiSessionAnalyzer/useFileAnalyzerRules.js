import { useEffect, useMemo } from 'react'
import { fileAnalyzerListeners } from '@/pages/Sidecars/config'
import { HANDOFF_CHOICES, analyzerActionsFor } from '@/pages/sidecarRuleVocabulary'
import { useSidecarStore } from '@/stores/useSidecarStore'

const LEVELS = [
  ['high', 'High'],
  ['medium', 'Medium'],
  ['low', 'Low'],
]

const ACTION_LABEL = Object.fromEntries(
  [...analyzerActionsFor(), ...HANDOFF_CHOICES].map((a) => [a.value, a.label]),
)

// One line on what a listener's analysis does: its level actions and the
// names of its deprecated ai_analysis guardrail rules. A lane can carry both
// while it migrates, and both run (LaneAnalyzerConfig, sidecar/daemon/config.go).
export function fileRuleSummary({ block, deprecated }) {
  const parts = LEVELS.filter(([key]) => block?.[key]).map(
    ([key, label]) => `${label}: ${ACTION_LABEL[block[key]] ?? block[key]}`,
  )
  if (deprecated.length > 0) {
    parts.push(`Guardrail rule ${deprecated.map((e) => e.rule?.name || 'ai_analysis').join(', ')}`)
  }
  return parts.length > 0 ? parts.join(' · ') : 'AI Analyzer on'
}

// The rows a sidecar/listener selection keeps: { sidecarId, listenerName },
// with an empty listener name for the whole sidecar.
export function fileRulesFor(rules, selection) {
  if (!selection) return rules
  return rules.filter(
    (r) =>
      r.sidecarId === selection.sidecarId && (!selection.listenerName || r.listenerName === selection.listenerName),
  )
}

// DES-259: the AI Analyzer rules that sidecars set in their own config file.
// Hoop reads each file but does not manage them, so Rules lists them read-only.
// A free organization holds one sidecar too, so there is no license gate.
// `pending` is the first read; `error` a failed read, which lists no row so a
// cached answer does not pass for a current one.
export function useFileAnalyzerRules() {
  const sidecars = useSidecarStore((s) => s.sidecars)
  const loading = useSidecarStore((s) => s.loading)
  const error = useSidecarStore((s) => s.error)
  const fetchSidecars = useSidecarStore((s) => s.fetchSidecars)

  useEffect(() => {
    fetchSidecars()
  }, [fetchSidecars])

  const rules = useMemo(
    () =>
      sidecars.flatMap(fileAnalyzerListeners).map(({ sidecar, listener, analyzer }) => ({
        key: `${sidecar.id}/${listener.name}`,
        sidecarId: sidecar.id,
        sidecarName: sidecar.name,
        listenerName: listener.name,
        summary: fileRuleSummary(analyzer),
      })),
    [sidecars],
  )

  return {
    rules: error ? [] : rules,
    pending: loading && sidecars.length === 0 && !error,
    error,
    retry: fetchSidecars,
  }
}
