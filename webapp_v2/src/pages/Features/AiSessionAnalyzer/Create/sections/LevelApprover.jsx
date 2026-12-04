import { Group, SimpleGrid, Stack, Text, UnstyledButton } from '@mantine/core'
import { Bot, FileCheck2, User } from 'lucide-react'
import Radio from '@/components/Radio'
import { APPROVER_AI, APPROVER_HUMAN, APPROVERS } from '@/pages/sidecarRuleVocabulary'
import CardStack from '../../components/CardStack'
import PromptField from '../../components/PromptField'
import SettingsCard from '../../components/SettingsCard'
import { APPROVER_RULE, approverConfigured } from '../useSidecarAiAnalyzerEditor'
import ApprovalRouting from './ApprovalRouting'

const APPROVER_ICONS = { [APPROVER_AI]: Bot, [APPROVER_HUMAN]: User }

function ApproverOption({ value, label, description, selected, onSelect }) {
  const Icon = APPROVER_ICONS[value]
  return (
    <UnstyledButton
      role="radio"
      aria-checked={selected}
      onClick={onSelect}
      p="sm"
      bdrs="md"
      bd={`1px solid var(${selected ? '--hoop-border-selected' : '--hoop-border-strong'})`}
      bg={selected ? 'var(--hoop-tint-indigo)' : 'var(--mantine-color-body)'}
    >
      <Group gap={10} wrap="nowrap">
        <Radio.Indicator checked={selected} size="xs" />
        <Icon size={14} aria-hidden="true" />
        <Text size="sm" fw={500}>
          {label}
        </Text>
      </Group>
      <Text size="xs" c="dimmed" pl={26} mt={2}>
        {description}
      </Text>
    </UnstyledButton>
  )
}

// Who approves one level's hold: an AI agent with an optional prompt, or the
// members of some groups, static or AI-routed. A bare hold from an imported
// file names its rule.
function WhoApproves({ approval, approvalRule, groupOptions, groupsLoaded, onApprover, onChange }) {
  if (approval.approver === APPROVER_RULE) {
    return (
      <Text size="sm" c="dimmed">
        {`The approval rule ${approvalRule} decides who approves.`}
      </Text>
    )
  }
  return (
    <Stack gap="md">
      <Text size="sm" fw={600}>
        Who approves
      </Text>
      <SimpleGrid cols={{ base: 1, xs: 2 }} spacing="sm" role="radiogroup" aria-label="Who approves">
        {APPROVERS.map((option) => (
          <ApproverOption
            key={option.value}
            {...option}
            selected={approval.approver === option.value}
            onSelect={() => onApprover(option.value)}
          />
        ))}
      </SimpleGrid>
      {approval.approver === APPROVER_AI && (
        <PromptField
          prompt={approval.prompt}
          onChange={(prompt) => onChange({ prompt })}
          placeholder="e.g. Approve only if the statement has a WHERE clause."
          helper="The agent approves or rejects with these instructions. Empty uses the default prompt."
        />
      )}
      {approval.approver === APPROVER_HUMAN && (
        <ApprovalRouting approval={approval} groupOptions={groupOptions} groupsLoaded={groupsLoaded} onChange={onChange} />
      )}
    </Stack>
  )
}

// The "Approver" card: who approves a held statement. `card` is its open
// state from the level's CardStack.
export function ApproverCard({ card, ...props }) {
  return (
    <SettingsCard icon={FileCheck2} title="Approver" subtitle="Select who approves requests in this risk level." {...card}>
      <WhoApproves {...props} />
    </SettingsCard>
  )
}

// The card stack under a level that holds for approval: the Approver card
// first, the action's main choice, then the AI policy settings card
// (`policy`). Its rules still apply before the approval; its helper says so.
export default function LevelApprover({ policy, ...props }) {
  const approver = {
    key: 'approver',
    configured: approverConfigured(props.approval),
    render: (card) => <ApproverCard card={card} {...props} />,
  }
  return <CardStack cards={[approver, policy].filter(Boolean)} />
}
