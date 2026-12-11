import { Group, Stack, Text } from '@mantine/core'
import { TriangleAlert } from 'lucide-react'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import Modal from '@/components/Modal'

const KINDS = [
  ['guardrail', 'guardrail'],
  ['datamasking', 'data masking'],
  ['analyzer', 'AI analyzer'],
]

// The rules bound to this sidecar, counted once per rule and kind.
function countRules(boundRules) {
  const seen = new Set(boundRules.map((b) => `${b.kind}:${b.rule_name}`))
  return KINDS.map(([kind, label]) => [label, [...seen].filter((k) => k.startsWith(`${kind}:`)).length]).filter(
    ([, n]) => n > 0,
  )
}

// Which side owns a sidecar's configuration. To the configuration file, the
// gateway deletes the rules imported from this sidecar that nothing else uses,
// and unbinds the rest. To the control plane, the gateway adopts the file the
// sidecar reported, or the sidecar pushes it when it is too old to report.
export default function SidecarSourceModal({
  opened,
  toConfigFile,
  hasReport,
  boundRules,
  onClose,
  onConfirm,
  loading,
}) {
  const counts = countRules(boundRules)
  return (
    <Modal
      opened={opened}
      onClose={onClose}
      title={toConfigFile ? 'Use the sidecar configuration file?' : 'Let Hoop own the configuration?'}
      size="md"
    >
      <Stack>
        {toConfigFile ? (
          <>
            <Alert color="red" variant="light" icon={<TriangleAlert size={16} />}>
              <Stack gap={4}>
                <Text size="sm" fw={600}>
                  This deletes the rules stored in Hoop.
                </Text>
                {counts.length > 0 ? (
                  <>
                    <Text size="sm">The rules bound to this sidecar are removed from it:</Text>
                    <Stack gap={0}>
                      {counts.map(([label, n]) => (
                        <Text key={label} size="sm">{`• ${n} ${label} rule${n === 1 ? '' : 's'}`}</Text>
                      ))}
                    </Stack>
                    <Text size="sm">
                      {
                        "A rule imported from this sidecar's configuration file, and used by nothing else, is deleted. Every other rule is only removed from this sidecar."
                      }
                    </Text>
                  </>
                ) : (
                  <Text size="sm">No rule stored in Hoop is bound to this sidecar now.</Text>
                )}
              </Stack>
            </Alert>
            <Text size="sm">
              The sidecar will use only the rules in its configuration file. Hoop sends only its license and cannot
              manage its features.
            </Text>
          </>
        ) : (
          <>
            <Alert color="amber" variant="light" icon={<TriangleAlert size={16} />}>
              <Text size="sm" fw={600}>
                After this step, the Sidecar ignores its local configuration file.
              </Text>
            </Alert>
            <Text size="sm">
              {hasReport
                ? 'Hoop takes the configuration file the sidecar reported, shown on this page, and serves it on the next check-in. Each rule in the file becomes a rule in Guardrails, Data Masking and AI Analyzer. A listener with no Guardrail gets the default Guardrail of its protocol, which you can remove. Edit the configuration in Hoop from then on.'
                : 'The sidecar sends its configuration file to Hoop on its next check-in. Each rule in the file becomes a rule in Guardrails, Data Masking and AI Analyzer. A listener with no Guardrail gets the default Guardrail of its protocol, which you can remove. Edit the configuration in Hoop from then on.'}
            </Text>
          </>
        )}
        <Group justify="flex-end" mt="xs">
          <Button variant="subtle" color="gray" onClick={onClose} disabled={loading}>
            Cancel
          </Button>
          <Button color={toConfigFile ? 'red' : undefined} onClick={onConfirm} loading={loading}>
            {toConfigFile ? 'Delete rules and use file' : 'Manage in Hoop'}
          </Button>
        </Group>
      </Stack>
    </Modal>
  )
}
