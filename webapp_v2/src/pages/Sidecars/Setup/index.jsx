import { useCallback, useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Group, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft } from 'lucide-react'
import Button from '@/components/Button'
import Stepper from '@/components/Stepper'
import { useLiveEvent } from '@/hooks/useLiveEvent'
import { LIVE_EVENTS } from '@/services/liveEvents'
import { sidecarsService } from '@/services/sidecars'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { useUserStore } from '@/stores/useUserStore'
import { showSnackbar } from '@/utils/snackbar'
import SidecarDetails from '../components/SidecarDetails'
import { sidecarImage } from './image'
import ConnectStep from './sections/ConnectStep'
import ProtectionStep from './sections/ProtectionStep'
import StoredInHoop from './sections/StoredInHoop'
import WaitingStep from './sections/WaitingStep'
import { useSidecarCreateStore } from './store'
import { analyzerChoiceProblem, analyzerLanes } from './wizard'

const LIST_PATH = '/sidecars'

// The two entries of SidecarMethodCards share this wizard; only the words
// differ (Figma: "Connect an existing Sidecar" and "Create and deploy a new
// Sidecar").
const COPY = {
  connect: {
    title: 'Connect an existing Sidecar',
    subtitle: 'Link a sidecar that already runs in your infrastructure. You get a token to point it to Hoop.',
    steps: ['Connect', 'Configure', 'Overview'],
  },
  create: {
    title: 'Create and deploy a new Sidecar',
    subtitle: 'Deploy a new sidecar with Kubernetes, Docker or the CLI, then point it at Hoop.',
    steps: ['Deploy', 'Configure', 'Policies', 'Overview'],
  },
}

/**
 * Name the sidecar and work through the blocks that connect it, wait for its
 * first check-in, then review what it is configured to run. Create adds an
 * optional Policies step after the check-in: use cases for the Guardrails
 * and the AI Analyzer, stored in Hoop, or Skip. The token lives in this
 * component's state and dies with it; a refresh restarts at step one.
 */
export default function SidecarSetup({ mode = 'connect' }) {
  const copy = COPY[mode] ?? COPY.connect
  const navigate = useNavigate()
  const apiUrl = useUserStore((s) => s.apiUrl)
  const gatewayVersion = useUserStore((s) => s.gatewayVersion)
  const { createSidecar, deleteSidecar } = useSidecarStore()
  const fetchSidecar = useSidecarStore((s) => s.fetchSidecar)
  const clearSelected = useSidecarStore((s) => s.clearSelected)
  const selected = useSidecarStore((s) => s.selected)

  const [step, setStep] = useState(0)
  const [sidecar, setSidecar] = useState(null)
  const [token, setToken] = useState(null)
  const [creating, setCreating] = useState(false)
  const [createError, setCreateError] = useState(null)
  const [deleting, setDeleting] = useState(false)
  // True while step 1 is polling. The header button spins on it, so the wizard
  // never offers an action whose outcome is still unknown.
  const [waiting, setWaiting] = useState(false)

  const isCreate = mode === 'create'
  const overviewStep = isCreate ? 3 : 2
  const isFree = useUserStore((s) => s.isFreeLicense)
  const multitenant = useUserStore((s) => s.user?.tenancy_type === 'multitenant')
  const protect = useSidecarCreateStore()

  // The Policies step's store lives with this page.
  useEffect(() => {
    if (!isCreate) return undefined
    useSidecarCreateStore.getState().reset()
    useSidecarCreateStore.getState().loadOrgProvider()
    useSidecarCreateStore.getState().loadAnalyzerRules()
    return () => useSidecarCreateStore.getState().reset()
  }, [isCreate])

  const handleCreate = async (name) => {
    setCreating(true)
    setCreateError(null)
    try {
      const { token: issued, ...created } = await createSidecar({ name })
      setSidecar(created)
      setToken(issued)
    } catch (err) {
      setCreateError(err.response?.data?.message || 'Failed to create the sidecar.')
    } finally {
      setCreating(false)
    }
  }

  // The fresh record carries version and last_seen_at; the overview shows both.
  // The store loads it too, so the overview can move the configuration to
  // Hoop: the switch writes the store's record, not this copy.
  // Create: the check-in opens the Policies step, with the listeners the
  // sidecar runs. Connect: the overview.
  const handleConnected = useCallback(
    (fresh) => {
      setWaiting(false)
      setSidecar(fresh)
      if (isCreate) {
        useSidecarCreateStore.getState().openProtection({ isFree, multitenant, sidecar: fresh })
        setStep(2)
        return
      }
      setStep(2)
      fetchSidecar(fresh.id)
    },
    [fetchSidecar, isCreate, isFree, multitenant],
  )

  const toOverview = () => {
    setStep(overviewStep)
    fetchSidecar(sidecar.id)
  }

  useEffect(() => clearSelected, [clearSelected])

  // From the moment the token is shown: when this sidecar checks in, the
  // wizard moves to the overview by itself, without Continue.
  useLiveEvent(
    LIVE_EVENTS.SIDECAR_CHECKED_IN,
    async (event) => {
      if (event.id !== sidecar?.id) return
      // Only the first check-in sends the event, so a failed read retries here.
      for (const wait of [0, 1000, 3000]) {
        if (wait) await new Promise((resolve) => setTimeout(resolve, wait))
        try {
          const { data: fresh } = await sidecarsService.get(sidecar.id)
          if (fresh.last_seen_at) handleConnected(fresh)
          return
        } catch {
          // After the last try, the waiting step's poll moves it on.
        }
      }
    },
    !!sidecar && step < 2,
  )

  // Deleted from somewhere else while this page was open: the banner says so,
  // and the button stops pretending to wait for it.
  const handleGone = useCallback(() => setWaiting(false), [])

  const handleDelete = async () => {
    setDeleting(true)
    try {
      await deleteSidecar(sidecar.id)
      showSnackbar({ level: 'success', text: `Sidecar "${sidecar.name}" removed.` })
      navigate(LIST_PATH, { replace: true })
    } catch (err) {
      showSnackbar({ level: 'error', text: 'Failed to delete the sidecar.', description: err.response?.data?.message })
      setDeleting(false)
    }
  }

  const lanes = analyzerLanes(protect.listeners)
  const analyzerProblem =
    isCreate && step === 2 && !protect.existingAnalyzer ? analyzerChoiceProblem(protect.analyzer, lanes) : null

  // Step 1 has no forward action of its own: the check-in decides, and
  // handleConnected moves on. Cancel, in the banner, is the way out.
  const steps = [
    {
      label: 'Continue',
      disabled: !sidecar,
      onClick: () => {
        setWaiting(true)
        setStep(1)
      },
    },
    // Never actionable: while polling it spins, and once the sidecar is gone
    // there is nothing to continue to. Back and Cancel are the ways out.
    { label: 'Continue', loading: waiting, disabled: true },
    // Create only: store the protection, or Skip to the overview as it is.
    ...(isCreate
      ? [
          {
            label: 'Continue',
            disabled: !protect.presetId || !!analyzerProblem || protect.listeners.length === 0 || protect.applying,
            loading: protect.applying,
            onClick: async () => {
              if (await protect.applyProtection(isFree)) toOverview()
            },
            skip: toOverview,
          },
        ]
      : []),
    // To the sidecar just set up, where its configuration moves to Hoop.
    { label: 'Finish', disabled: false, onClick: () => navigate(`${LIST_PATH}/${sidecar.id}`) },
  ]
  const action = steps[step]

  return (
    <Stack gap="xl">
      <Button
        variant="subtle"
        leftSection={<ArrowLeft size={16} />}
        onClick={() => navigate(LIST_PATH)}
        px={0}
        w="fit-content"
      >
        Back
      </Button>

      <Group justify="space-between" align="flex-start" wrap="nowrap">
        <Stack gap="md">
          <Stack gap="sm">
            <Title order={1}>{copy.title}</Title>
            <Text size="md" c="dimmed">
              {copy.subtitle}
            </Text>
          </Stack>
          <Stepper active={step} w="fit-content">
            {copy.steps.map((label) => (
              <Stepper.Step key={label} label={label} />
            ))}
          </Stepper>
        </Stack>
        <Group gap="sm" wrap="nowrap" flex="0 0 auto">
          {action.skip && (
            <Button variant="secondary" onClick={action.skip} disabled={protect.applying}>
              Skip
            </Button>
          )}
          <Button
            variant={step === 0 && !sidecar ? 'secondary' : 'primary'}
            onClick={action.onClick}
            disabled={action.disabled}
            loading={action.loading}
          >
            {action.label}
          </Button>
        </Group>
      </Group>

      {/* The waiting banner sits above the blocks, which stay mounted through
          step 1. The token exists nowhere else — it is shown once and the
          store never keeps it — so the waiting state must not cover it. */}
      {step === 1 && (
        <WaitingStep
          sidecar={sidecar}
          onConnected={handleConnected}
          onGone={handleGone}
          onDelete={handleDelete}
          onKeep={() => navigate(LIST_PATH)}
          deleting={deleting}
        />
      )}

      {step <= 1 && (
        <ConnectStep
          mode={mode}
          sidecar={sidecar}
          token={token}
          controlPlaneUrl={apiUrl || window.location.origin}
          imageRef={sidecarImage(gatewayVersion)}
          creating={creating}
          error={createError}
          onCreate={handleCreate}
        />
      )}

      {/* Editable, so the sidecar's file can move to Hoop from here: Hoop
          never takes it on its own. */}
      {/* Read-only until the store holds the record: the switch writes the
          store's copy, so acting on this page's copy would show the old owner. */}
      {isCreate && step === 2 && (
        <ProtectionStep
          isFree={isFree}
          presetId={protect.presetId}
          hasCustom={!!protect.custom}
          listeners={protect.listeners}
          protection={protect.protection(isFree)}
          analyzer={protect.analyzer}
          analyzerLanes={lanes}
          onPickPreset={(id) => protect.pickPreset(id, isFree)}
          onLaneGuardrails={(lane, ids) =>
            protect.editProtection(isFree, (p) => ({ ...p, guardrails: { ...p.guardrails, [lane]: ids } }))
          }
          onAnalyzerRule={(a) => protect.editProtection(isFree, (p) => ({ ...p, analyzer: a }))}
          ownRules={protect.analyzerRules}
          onAnalyzer={protect.setAnalyzer}
          fileOwned={protect.fileOwned}
          existingAnalyzer={protect.existingAnalyzer}
          applyError={protect.applyError}
        />
      )}

      {isCreate && step === overviewStep && protect.applied && (
        <StoredInHoop tasks={protect.tasks} onRetry={protect.retryTask} />
      )}

      {step === overviewStep && sidecar && (
        <SidecarDetails
          sidecar={selected?.id === sidecar.id ? selected : sidecar}
          editable={selected?.id === sidecar.id}
        />
      )}
    </Stack>
  )
}
