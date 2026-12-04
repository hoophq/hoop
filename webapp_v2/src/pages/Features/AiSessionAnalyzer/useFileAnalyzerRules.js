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

// One line on what a listener's analysis does: its level actions, or the
// names of its deprecated ai_analysis guardrail rules.
export function fileRuleSummary({ block, deprecated }) {
  const parts = LEVELS.filter(([key]) => block?.[key]).map(
    ([key, label]) => `${label}: ${ACTION_LABEL[block[key]] ?? block[key]}`,
  )
  if (parts.length > 0) return parts.join(' · ')
  if (deprecated.length > 0) {
    return `Guardrail rule ${deprecated.map((e) => e.rule?.name || 'ai_analysis').join(', ')}`
  }
  return 'AI Analyzer on'
}

// DES-259: the AI Analyzer rules that sidecars set in their own config file.
// Hoop reads each file but does not manage them, so Rules lists them read-only.
// A free organization holds one sidecar too, so there is no license gate. A
// failed fetch lists none: Configuration › Sidecars shows that error.
export function useFileAnalyzerRules() {
  const sidecars = useSidecarStore((s) => s.sidecars)
  const fetchSidecars = useSidecarStore((s) => s.fetchSidecars)

  useEffect(() => {
    fetchSidecars()
  }, [fetchSidecars])

  return useMemo(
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
}
