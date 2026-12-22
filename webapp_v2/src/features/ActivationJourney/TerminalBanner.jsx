import { useEffect, useMemo, useState } from 'react'
import EnterpriseBanner from '@/components/EnterpriseBanner'
import { useUserStore } from '@/stores/useUserStore'
import { buildCards, providerGates, terminalBanner } from './activation'
import FeaturesModal from './FeaturesModal'
import { useActivationStore } from './store'
import { useFeatureCta } from './useFeatureCta'

// The activation banner above a run's output. `connection` is the role the
// run targets, `subtype` its kind, `executed` whether a run has finished here.
export default function TerminalBanner({ connection, subtype, executed }) {
  const admin = useUserStore((s) => s.isAdmin)
  const free = useUserStore((s) => s.isFreeLicense)
  const hasRedactCredentials = useUserStore((s) => s.hasRedactCredentials)
  const redactProvider = useUserStore((s) => s.redactProvider)
  const { ready, lists, providerOk, index, dismissed, load, dismiss } = useActivationStore()
  const [modalOpen, setModalOpen] = useState(false)

  useEffect(() => {
    if (admin) load()
  }, [admin, load])

  const roles = useMemo(
    () => ({
      connectionIds: connection?.id ? [connection.id] : [],
      connectionNames: connection?.name ? [connection.name] : [],
    }),
    [connection],
  )
  const gates = useMemo(
    () => providerGates({ hasRedactCredentials, redactProvider, providerOk }),
    [hasRedactCredentials, redactProvider, providerOk],
  )
  const banner = terminalBanner({ admin, free, executed, dismissed, ready, gates, lists, subtype, index, ...roles })
  const cards = useMemo(
    () => (modalOpen ? buildCards({ subtype, free, gates, lists, ...roles }) : []),
    [modalOpen, subtype, free, gates, lists, roles],
  )
  const onCta = useFeatureCta('terminal', roles)

  if (!banner) return null

  const seeFeatures = { label: 'See features', onClick: () => setModalOpen(true) }
  const notNow = { label: 'Not now', onClick: dismiss }
  let props
  if (banner.variant === 'unlock') props = { primary: seeFeatures }
  else if (banner.variant === 'protect') {
    props = { title: 'Protect your resource with our features', primary: seeFeatures, secondary: notNow }
  } else {
    props = {
      title: banner.title,
      badgeLabel: banner.label,
      subtitle: banner.description,
      primary: {
        label: banner.bannerCta,
        onClick: () =>
          onCta({
            feature: banner.feature,
            cta: { kind: 'create-with-template', label: banner.bannerCta, templateId: banner.templateId },
          }),
      },
      secondary: banner.secondary === 'see-all' ? { ...seeFeatures, label: 'See all Features' } : notNow,
    }
  }

  return (
    <>
      <EnterpriseBanner flat {...props} />
      <FeaturesModal opened={modalOpen} onClose={() => setModalOpen(false)} cards={cards} roles={roles} />
    </>
  )
}
