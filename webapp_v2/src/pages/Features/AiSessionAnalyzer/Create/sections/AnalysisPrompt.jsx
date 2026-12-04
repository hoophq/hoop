import { useEffect } from 'react'
import { Stack, Text } from '@mantine/core'
import Alert from '@/components/Alert'
import { selectPromptsLoading, useAiSessionAnalyzerStore } from '../../store'
import PromptCard from '../../components/PromptCard'

// The sidecars of `targets` whose own file sets analyzer.prompt: there it
// replaces the built-in default for every rule that sets no prompt.
function sidecarsWithOwnPrompt(targets, sidecars) {
  const ids = new Set(targets.map((t) => t.sidecar_id))
  return sidecars
    .filter((sc) => ids.has(sc.id) || ids.has(sc.name))
    .filter((sc) => typeof sc.configuration?.analyzer?.prompt === 'string' && sc.configuration.analyzer.prompt.trim() !== '')
    .map((sc) => sc.name)
}

// The rule's risk prompt (spec `prompt`). It replaces the risk guidance of
// this rule only: the hand-off and approver prompts are set apart, on their
// levels.
export default function AnalysisPrompt({ prompt, onChange, targets, sidecars }) {
  const guidance = useAiSessionAnalyzerStore((s) => s.sidecarPrompts.guidance)
  const status = useAiSessionAnalyzerStore((s) => s.systemPromptStatus)
  const promptsLoading = useAiSessionAnalyzerStore(selectPromptsLoading)
  const fetchSystemPrompt = useAiSessionAnalyzerStore((s) => s.fetchSystemPrompt)

  useEffect(() => {
    fetchSystemPrompt()
  }, [fetchSystemPrompt])

  const ownPrompt = sidecarsWithOwnPrompt(targets, sidecars)
  return (
    <Stack gap="xs">
      {status === 'error' && (
        <Alert color="red" title="Failed to load the default prompt.">
          Refresh the page to see it. You can still write a prompt for this rule.
        </Alert>
      )}
      <PromptCard
        prompt={prompt}
        onChange={onChange}
        defaultPrompt={guidance}
        loading={promptsLoading}
        rulesNote="Hoop adds its output rules after this prompt."
      />
      {prompt === '' && ownPrompt.length > 0 && (
        <Text size="xs" c="dimmed">
          {`The file of ${ownPrompt.join(', ')} sets its own default prompt, which applies in place of this one until you edit it.`}
        </Text>
      )}
    </Stack>
  )
}
