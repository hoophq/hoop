import { useState } from 'react'
import { Group, SimpleGrid, Stack, Text } from '@mantine/core'
import { Plus, X } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import EnterpriseBanner from '@/components/EnterpriseBanner'
import FreeLicenseCallout from '@/components/FreeLicenseCallout'
import Modal from '@/components/Modal'
import SectionRow from '@/components/SectionRow'
import Select from '@/components/Select'
import SelectionCard from '@/components/SelectionCard'
import Switch from '@/components/Switch'
import TextInput from '@/components/TextInput'
import Tooltip from '@/components/Tooltip'
import GuardrailGallery from '@/features/GuardrailCatalog/GuardrailGallery'
import { TEMPLATES } from '@/features/GuardrailCatalog/catalog'
import { protocolLabel } from '../../schema'
import AnalyzerRulePicker from './AnalyzerRulePicker'
import { CUSTOM, PRESETS } from '../presets'
import { OWN_PROVIDERS, analyzerOffReason, findSidecarTemplate, freeGuardrailSlot, keyFileFor } from '../wizard'

const SIDECAR_TEMPLATES = TEMPLATES.filter((t) => t.sidecar)

// Shown wherever the hosted model is on: statement text leaves the network.
function HostedNotice({ isFree }) {
  return (
    <Alert color="indigo" variant="light" title="Statements go to a model Hoop hosts">
      {isFree
        ? 'The sidecar sends the text of each statement, which can contain personal data, to an LLM that Hoop runs, to rate its risk.'
        : 'The sidecar sends the text of each statement, which can contain personal data, to an LLM that Hoop runs, to rate its risk. Pick your own provider to keep it in your network.'}
    </Alert>
  )
}

// The own provider's key is a file on the sidecar host, read at start. A
// missing or wrong key stops the sidecar.
function KeyNotice({ choice, label }) {
  const file = keyFileFor(choice.provider)
  if (choice.fromOrg) {
    return (
      <Alert color="indigo" variant="light" title="Provider and model come from Hoop">
        {`They match the AI Analyzer provider set in Hoop. Hoop does not send its key to the sidecar: put a valid ${label} API key in ${file} on the sidecar host, then restart the sidecar.`}
      </Alert>
    )
  }
  return (
    <Alert color="amber" variant="light" title="The sidecar needs an API key">
      {`Put a valid ${label} API key in ${file} on the sidecar host, then restart the sidecar. Without one, the sidecar does not start.`}
    </Alert>
  )
}

// The sidecar runs already when this step opens, and it builds its analyzer
// once, at start: a reload that adds one is held for a restart (reload.go,
// "restart to attach the analyzer"). The held document is the whole one, so
// the Guardrail changes wait too.
function RestartNotice() {
  return (
    <Alert color="amber" variant="light" title="Restart the sidecar after you continue">
      The sidecar turns on the AI Analyzer only at a restart. Until then it keeps its current configuration, Guardrail
      changes included.
    </Alert>
  )
}

// The model the sidecar's configuration already names: kept as it is.
function ExistingModel({ section }) {
  const what = section.provider
    ? `${section.provider}${section.model ? `, model ${section.model}` : ''}`
    : 'the model Hoop hosts'
  return <Dimmed>{`Keeps the model its configuration names: ${what}.`}</Dimmed>
}

function Feature({ title, children }) {
  return (
    <Stack gap={4}>
      <Text size="sm" fw={600}>
        {title}
      </Text>
      {children}
    </Stack>
  )
}

function Dimmed({ children }) {
  return (
    <Text size="sm" c="dimmed">
      {children}
    </Text>
  )
}

// The sidecar's model: one per process, so above the listeners.
const MODEL_MODES = [
  { value: 'hoop', label: 'Model Hoop hosts', hint: 'No key to set up.' },
  { value: 'own', label: 'Your own provider', hint: 'Needs a key file on the sidecar host.' },
  { value: 'off', label: 'Off', hint: 'No statement is rated.' },
]

function AnalyzerModel({ isFree, choice, onChange }) {
  if (isFree) {
    return (
      <Stack gap="xs">
        <Switch
          label="Rate each statement with the model Hoop hosts"
          checked={choice.mode === 'hoop'}
          onChange={(e) => onChange({ mode: e.currentTarget.checked ? 'hoop' : 'off' })}
        />
        {choice.mode === 'hoop' && <HostedNotice isFree />}
      </Stack>
    )
  }
  const provider = OWN_PROVIDERS.find((p) => p.value === choice.provider)
  return (
    <Stack gap="md">
      <Stack gap={4}>
        <Select
          label="Where the model runs"
          placeholder="Select where the model runs"
          data={MODEL_MODES}
          value={choice.mode}
          onChange={(v) => v && onChange({ mode: v })}
          allowDeselect={false}
        />
        {choice.mode && <Dimmed>{MODEL_MODES.find((m) => m.value === choice.mode).hint}</Dimmed>}
      </Stack>
      {choice.mode === 'hoop' && <HostedNotice />}
      {choice.mode === 'own' && (
        <Stack gap="sm">
          <Group gap="md" grow align="flex-start">
            <Select
              label="Provider"
              data={OWN_PROVIDERS.map(({ value, label }) => ({ value, label }))}
              value={choice.provider}
              onChange={(v) =>
                v && onChange({ provider: v, model: OWN_PROVIDERS.find((p) => p.value === v).model, fromOrg: false })
              }
              allowDeselect={false}
            />
            <TextInput
              label="Model"
              placeholder={provider?.model}
              value={choice.model}
              onChange={(e) => onChange({ model: e.currentTarget.value })}
            />
          </Group>
          <KeyNotice choice={choice} label={provider?.label} />
        </Stack>
      )}
    </Stack>
  )
}

function TemplateRow({ template, onRemove }) {
  return (
    <Group justify="space-between" wrap="nowrap" gap="sm">
      <Stack gap={0} miw={0}>
        <Text size="sm">{template.title}</Text>
        <Text size="xs" c="dimmed">
          {template.summary}
        </Text>
      </Stack>
      {onRemove && (
        <Tooltip label="Remove Guardrail">
          <ActionIcon variant="field" aria-label={`Remove ${template.title}`} onClick={onRemove}>
            <X size={16} aria-hidden="true" />
          </ActionIcon>
        </Tooltip>
      )}
    </Group>
  )
}

function LaneGuardrails({ listener, ids, isFree, freeSlot, onChange, onBrowse }) {
  if (isFree) {
    if (!freeSlot)
      return <Dimmed>No default Guardrail for this protocol. Add one on the sidecar page after setup.</Dimmed>
    if (freeSlot.lane !== listener.name) {
      return <Dimmed>The free plan runs one Guardrail per sidecar.</Dimmed>
    }
    const chosen = findSidecarTemplate(ids[0] ?? freeSlot.options[0])
    return (
      <Stack gap="xs">
        <Select
          aria-label={`Guardrail of ${listener.name}`}
          data={freeSlot.options.map((id) => ({ value: id, label: findSidecarTemplate(id).title }))}
          value={chosen.id}
          onChange={(v) => v && onChange([v])}
          allowDeselect={false}
        />
        <Dimmed>{chosen.summary}</Dimmed>
      </Stack>
    )
  }
  const templates = ids.map(findSidecarTemplate).filter(Boolean)
  return (
    <Stack gap="sm">
      {templates.length === 0 && <Dimmed>No Guardrail. Every statement runs.</Dimmed>}
      {templates.map((t) => (
        <TemplateRow key={t.id} template={t} onRemove={() => onChange(ids.filter((id) => id !== t.id))} />
      ))}
      <Button
        variant="secondary"
        size="sm"
        leftSection={<Plus size={14} aria-hidden="true" />}
        onClick={onBrowse}
        w="fit-content"
      >
        Add Guardrail
      </Button>
    </Stack>
  )
}

// One row of cards on a wide screen; two, then one, as it narrows.
function PresetPicker({ presetId, hasCustom, onPick }) {
  return (
    <Stack gap="xs">
      <SimpleGrid cols={{ base: 1, sm: 2, lg: 4 }} spacing="sm">
        {[...PRESETS, CUSTOM].map((p) => (
          <SelectionCard
            key={p.id}
            icon={p.icon}
            title={p.short}
            description={p.description}
            selected={presetId === p.id}
            onClick={() => onPick(p.id)}
          />
        ))}
      </SimpleGrid>
      {hasCustom && presetId !== CUSTOM.id && <Dimmed>Custom keeps your changes.</Dimmed>}
    </Stack>
  )
}

/**
 * The Policies step: what each listener runs. It opens with the use case
 * cards alone; a pick fills every value and shows the rest. Any edit below
 * moves the set to Custom (the store keeps it).
 */
export default function ProtectionStep({
  isFree,
  presetId,
  hasCustom,
  listeners,
  protection,
  analyzer,
  analyzerLanes,
  onPickPreset,
  onLaneGuardrails,
  onAnalyzerRule,
  onAnalyzer,
  ownRules,
  fileOwned,
  existingAnalyzer,
  applyError,
}) {
  const [browsing, setBrowsing] = useState(null)
  const { guardrails } = protection
  const freeSlot = isFree ? freeGuardrailSlot(listeners) : null
  const browsingLane = listeners.find((l) => l.name === browsing)
  const analyzerRuns = analyzerLanes.length > 0 && (!!existingAnalyzer || (analyzer.mode && analyzer.mode !== 'off'))
  const picked = !!presetId

  // A file-owned sidecar too old to report its file: Hoop does not know its
  // listeners, so there is nothing to protect here.
  if (listeners.length === 0) {
    return (
      <Alert color="amber" variant="light" title="Hoop cannot read this sidecar's listeners">
        Its build does not report its config file. Skip this step, then move the configuration to Hoop on the overview.
      </Alert>
    )
  }

  return (
    <Stack gap="xxlAlt">
      {applyError && (
        <Alert color="red" variant="light" title="Hoop did not take over the configuration">
          {applyError}
        </Alert>
      )}
      {fileOwned && (
        <Alert color="indigo" variant="light" title="The sidecar runs its config file">
          Continue moves its configuration to Hoop, with the rules of the file, as the switch on the sidecar page does.
          Then Hoop adds the rules of the use case. Skip keeps the file in charge.
        </Alert>
      )}
      {isFree && (
        <FreeLicenseCallout message="Free plan: one Guardrail and one Data Masking rule per sidecar. A license lifts these limits." />
      )}

      <SectionRow
        title="Use case"
        description={
          picked
            ? 'Who connects through this sidecar. The use case sets the rules below; a change to any of them moves them to Custom.'
            : 'Who connects through this sidecar. Pick one to see the rules it sets.'
        }
      >
        <PresetPicker presetId={presetId} hasCustom={hasCustom} onPick={onPickPreset} />
      </SectionRow>

      {picked && analyzerLanes.length > 0 && (
        <SectionRow
          title="AI Analyzer model"
          description="A model rates the risk of each statement. One model serves every listener of the sidecar."
        >
          {existingAnalyzer ? (
            <ExistingModel section={existingAnalyzer} />
          ) : (
            <Stack gap="md">
              {analyzerRuns && <RestartNotice />}
              <AnalyzerModel isFree={isFree} choice={analyzer} onChange={onAnalyzer} />
            </Stack>
          )}
        </SectionRow>
      )}

      {picked && analyzerRuns && (
        <SectionRow
          title="AI Analyzer rule"
          description="What happens to a statement at each risk level. A listener runs one rule; pick the listeners below."
        >
          <AnalyzerRulePicker
            rule={protection.analyzer}
            lanes={analyzerLanes}
            offLanes={listeners
              .filter((l) => analyzerOffReason(l.protocol))
              .map((l) => ({ name: l.name, reason: analyzerOffReason(l.protocol) }))}
            ownRules={ownRules}
            onChange={onAnalyzerRule}
          />
        </SectionRow>
      )}

      {(picked ? listeners : []).map((l) => (
        <SectionRow
          key={l.name}
          title={l.name}
          description={l.upstream ? `${protocolLabel(l.protocol)} to ${l.upstream}` : protocolLabel(l.protocol)}
        >
          <Stack gap="lg">
            <Feature title="Guardrails">
              <LaneGuardrails
                listener={l}
                ids={guardrails[l.name] ?? []}
                isFree={isFree}
                freeSlot={freeSlot}
                onChange={(ids) => onLaneGuardrails(l.name, ids)}
                onBrowse={() => setBrowsing(l.name)}
              />
            </Feature>
            <Feature title="Data Masking">
              <Dimmed>No default yet. Add a Data Masking rule on the sidecar page after setup.</Dimmed>
            </Feature>
          </Stack>
        </SectionRow>
      ))}

      {picked && isFree && <EnterpriseBanner />}

      <Modal
        opened={!!browsingLane}
        onClose={() => setBrowsing(null)}
        title={browsingLane ? `Add a Guardrail to ${browsingLane.name}` : ''}
        size="xl"
      >
        {browsingLane && (
          <GuardrailGallery
            templates={SIDECAR_TEMPLATES}
            addedNames={new Set(guardrails[browsingLane.name] ?? [])}
            layout="dialog"
            lockedProtocols={[browsingLane.protocol]}
            onOpen={(t) => {
              const ids = guardrails[browsingLane.name] ?? []
              if (!ids.includes(t.id)) onLaneGuardrails(browsingLane.name, [...ids, t.id])
              setBrowsing(null)
            }}
          />
        )}
      </Modal>
    </Stack>
  )
}
