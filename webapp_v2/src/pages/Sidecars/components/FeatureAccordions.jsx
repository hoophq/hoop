import { Divider, Group, Stack, Text } from '@mantine/core'
import { Award, CirclePlus, SquarePen } from 'lucide-react'
import Accordion from '@/components/Accordion'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import { isProfileAttribute, labelForManagedAttribute } from '@/features/ProtectionProfiles/constants'
import { SOURCE_ATTRIBUTE, SOURCE_SIDECAR, featureList, opaSummary, overridesOPA, resolveOPA } from '../features'
import { MODE_ENFORCE, MODE_OBSERVE, SOURCE_DISTRIBUTED, SOURCE_LISTENER } from '../resolve'
import classes from './FeatureAccordions.module.css'

const SOURCE_LABELS = {
  [SOURCE_LISTENER]: { label: 'Listener', color: 'indigo' },
  [SOURCE_DISTRIBUTED]: { label: 'Hoop', color: 'sky' },
  [SOURCE_SIDECAR]: { label: 'Sidecar', color: 'gray' },
}

// Every rule says where it came from, because the merge is not a union:
// guardrails concatenate, masking replaces, and each has a spelling that
// means "none" rather than "inherit" (resolve.js holds the rules).
function SourceBadge({ rule }) {
  if (rule.source === SOURCE_ATTRIBUTE && isProfileAttribute(rule.attribute)) {
    return (
      <Badge tag variant="light" color="indigo" icon={<Award size={12} aria-hidden="true" />}>
        {labelForManagedAttribute(rule.attribute)}
      </Badge>
    )
  }
  if (rule.source === SOURCE_ATTRIBUTE) {
    return (
      <Badge tag variant="light" color="gray">
        {rule.attribute}
      </Badge>
    )
  }
  const { label, color } = SOURCE_LABELS[rule.source] ?? { label: 'Inherited', color: 'gray' }
  return (
    <Badge tag variant="light" color={color}>
      {label}
    </Badge>
  )
}

function RuleRow({ rule, onEdit }) {
  return (
    <Group gap="sm" align="center" wrap="nowrap" py="xs">
      <Text size="xs" fw={700}>
        {rule.name || 'Unnamed rule'}
      </Text>
      <Text size="xs" flex={1}>
        {rule.detail}
      </Text>
      {rule.flag && (
        <Badge tag variant="warning">
          {rule.flag}
        </Badge>
      )}
      {rule.mode === MODE_OBSERVE && (
        <Badge tag variant="warning">
          Observe
        </Badge>
      )}
      {rule.mode === MODE_ENFORCE && (
        <Badge tag variant="light" color="gray">
          Enforce
        </Badge>
      )}
      <SourceBadge rule={rule} />
      {onEdit && (
        <Button variant="subtle" size="sm" leftSection={<SquarePen size={14} />} onClick={onEdit}>
          Edit
        </Button>
      )}
    </Group>
  )
}

function FeatureIcon({ feature }) {
  const Icon = feature.icon
  return (
    <Text span c={`var(--mantine-color-${feature.color}-filled)`} lh={1}>
      <Icon size={16} aria-hidden="true" />
    </Text>
  )
}

function AddAction({ blocked, onAdd }) {
  if (blocked) {
    return (
      <Text size="xs" c="dimmed">
        {blocked}
      </Text>
    )
  }
  return (
    <Button variant="subtle" size="sm" leftSection={<CirclePlus size={14} />} onClick={onAdd}>
      Add
    </Button>
  )
}

// The label carries the control's block padding, so the row matches an accordion header's height.
function EmptyFeatureRow({ feature, observing, onAdd, blocked }) {
  return (
    <div className={classes.item} data-feature={feature.key}>
      <Group className={classes.row} px="md" gap="sm" align="center" wrap="nowrap">
        <FeatureIcon feature={feature} />
        <Text size="xs" fw={700} flex={1} py="md">
          {feature.label}
        </Text>
        <Text size="xs" fw={500}>
          {feature.summary}
        </Text>
        {observing && (
          <Badge tag variant="warning">
            Observe
          </Badge>
        )}
        {onAdd && <AddAction blocked={blocked} onAdd={onAdd} />}
      </Group>
    </div>
  )
}

/**
 * Without a `listener` it reads the sidecar's defaults, the top-level blocks
 * every lane inherits, plus each lane's own rules unless `defaultsOnly`; with
 * one, what that lane resolves to. Both include the rules the control plane
 * distributes, which are never in the stored document. `actions` adds Add per
 * feature and Edit on distributed rules; rules embedded in the document have no
 * form here.
 */
export default function FeatureAccordions({
  listener = null,
  config,
  boundRules,
  attributeRules,
  defaultsOnly = false,
  actions,
}) {
  const features = featureList(listener, config, boundRules, { defaultsOnly, attributeRules })
  // The sidecar's endpoint is a Global settings row; a lane speaks only on override.
  const ownOPA = overridesOPA(listener)
  const opa = ownOPA ? resolveOPA(listener, config) : null

  return (
    <Stack gap="sm">
      <Accordion
        variant="filled"
        multiple
        classNames={{ item: classes.item, control: classes.control, label: classes.label, panel: classes.panel, content: classes.content }}
      >
        {features.map((feature) => {
          const observing = feature.mode === MODE_OBSERVE
          if (feature.rules.length === 0) {
            return (
              <EmptyFeatureRow
                key={feature.key}
                feature={feature}
                observing={observing}
                onAdd={actions ? () => actions.onAdd(feature.key) : undefined}
                blocked={actions?.addBlocked(feature.key)}
              />
            )
          }
          return (
            <Accordion.Item key={feature.key} value={feature.key} data-feature={feature.key}>
              <Accordion.Control icon={<FeatureIcon feature={feature} />}>
                <Group justify="space-between" wrap="nowrap" pr="sm">
                  <Text size="xs" fw={700}>
                    {feature.label}
                  </Text>
                  <Text size="xs" fw={500}>
                    {feature.summary}
                  </Text>
                </Group>
              </Accordion.Control>
              <Accordion.Panel>
                <Stack gap={4}>
                  <Group justify="space-between" align="center" wrap="nowrap">
                    <Group gap="sm" align="center">
                      <Text size="xs" fw={700}>
                        Rules
                      </Text>
                      {observing && (
                        <Badge tag variant="warning">
                          Observe
                        </Badge>
                      )}
                    </Group>
                    {actions && (
                      <AddAction blocked={actions.addBlocked(feature.key)} onAdd={() => actions.onAdd(feature.key)} />
                    )}
                  </Group>
                  <Stack gap={0}>
                    {feature.rules.map((rule, i) => (
                      <div key={rule.id}>
                        {i > 0 && <Divider />}
                        <RuleRow
                          rule={rule}
                          onEdit={
                            actions && rule.source === SOURCE_DISTRIBUTED
                              ? () => actions.onEdit(feature.key, rule)
                              : undefined
                          }
                        />
                      </div>
                    ))}
                  </Stack>
                </Stack>
              </Accordion.Panel>
            </Accordion.Item>
          )
        })}
      </Accordion>
      {ownOPA && (
        <Text size="sm" c="dimmed">
          {opa?.url ? `OPA on this listener: ${opaSummary(opa)}` : 'OPA is off on this listener.'}
        </Text>
      )}
    </Stack>
  )
}
