import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { Stack, Text } from '@mantine/core'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import List from '@/components/List'
import { dataMaskingService } from '@/services/dataMasking'
import { guardrailsService } from '@/services/guardrails'

const KIND_LABELS = {
  guardrail: 'Guardrail',
  datamasking: 'Data Masking',
  analyzer: 'AI Analyzer',
}

// The guardrail and masking rules by name, for their ids and their catalog
// flag: a binding carries only the rule's name. The analyzer page is
// addressed by name, so it needs no lookup.
function useRulesByName() {
  const [rules, setRules] = useState({ guardrail: new Map(), datamasking: new Map() })
  useEffect(() => {
    let live = true
    const byName = (list) => new Map((list ?? []).map((r) => [r.name, r]))
    Promise.allSettled([guardrailsService.list(), dataMaskingService.list()]).then(([g, m]) => {
      if (!live) return
      setRules({
        guardrail: byName(g.status === 'fulfilled' ? g.value.data : []),
        datamasking: byName(m.status === 'fulfilled' ? m.value.data : []),
      })
    })
    return () => {
      live = false
    }
  }, [])
  return rules
}

function rulePath(kind, name, rules) {
  if (kind === 'analyzer') return `/features/ai-session-analyzer/rules/edit/${encodeURIComponent(name)}`
  const rule = rules[kind]?.get(name)
  if (!rule?.id) return null
  return kind === 'guardrail' ? `/guardrails/edit/${rule.id}` : `/features/data-masking/edit/${rule.id}`
}

/**
 * The rules Hoop binds to each listener, read only, beside the YAML
 * (YED-14). Hoop adds them to the document it serves at each check-in and
 * never stores them in it, so the YAML cannot show them; each one links to
 * the page that edits it.
 */
export default function YamlBoundRules({ sidecar }) {
  const rules = useRulesByName()
  const bound = sidecar.bound_rules ?? []
  const listeners = (sidecar.configuration?.listeners ?? []).map((l) => l.name).filter(Boolean)

  return (
    <Stack gap="sm">
      <Stack gap={4}>
        <Text fw={600}>Rules Hoop adds</Text>
        <Text size="sm" c="dimmed">
          Hoop adds these rules to each listener at every check-in. They are not in the YAML: edit them on their
          pages.
        </Text>
      </Stack>
      {sidecar.bound_rules_unavailable && (
        <Text size="sm" c="red">
          Failed to read the rules bound to this sidecar.
        </Text>
      )}
      {listeners.map((listener) => {
        const own = bound.filter((b) => b.listener_name === listener)
        return (
          <Stack key={listener} gap={6}>
            <Text size="sm" fw={600} ff="monospace">
              {listener}
            </Text>
            {own.length === 0 ? (
              <Text size="sm" c="dimmed">
                No rules added.
              </Text>
            ) : (
              <List>
                {own.map((b) => {
                  const path = rulePath(b.kind, b.rule_name, rules)
                  const catalog = rules[b.kind]?.get(b.rule_name)?.catalog_default
                  return (
                    <List.Row key={`${b.kind}/${b.rule_name}`}>
                      <List.Cell>
                        <Text fw={600} size="sm">
                          {b.rule_name}
                        </Text>
                        <Text size="xs" c="dimmed">
                          {KIND_LABELS[b.kind] ?? b.kind}
                        </Text>
                      </List.Cell>
                      {catalog && (
                        <List.Cell>
                          <Badge tag variant="light" color="gray">
                            Default
                          </Badge>
                        </List.Cell>
                      )}
                      {path && (
                        <List.Cell>
                          <Button component={Link} to={path} variant="secondary" size="sm">
                            Edit
                          </Button>
                        </List.Cell>
                      )}
                    </List.Row>
                  )
                })}
              </List>
            )}
          </Stack>
        )
      })}
    </Stack>
  )
}
