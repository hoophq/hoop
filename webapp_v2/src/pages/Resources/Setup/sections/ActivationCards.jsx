import { useEffect, useMemo } from 'react'
import { buildCards, providerGates } from '@/features/ActivationJourney/activation'
import FeatureCards from '@/features/ActivationJourney/FeatureCards'
import { useFeatureCta } from '@/features/ActivationJourney/useFeatureCta'
import { useUserStore } from '@/stores/useUserStore'
import { useResourceSetupStore } from '../store'

// The three activation cards of the success step, admins only: they link to
// admin pages. Nothing renders until every request has settled.
export default function ActivationCards() {
  const setup = useResourceSetupStore((s) => s.setup)
  const activation = useResourceSetupStore((s) => s.activation)
  const loadActivation = useResourceSetupStore((s) => s.loadActivation)
  const isAdmin = useUserStore((s) => s.isAdmin)
  const free = useUserStore((s) => s.isFreeLicense)
  const hasRedactCredentials = useUserStore((s) => s.hasRedactCredentials)
  const redactProvider = useUserStore((s) => s.redactProvider)

  useEffect(() => {
    if (isAdmin) loadActivation()
  }, [isAdmin, loadActivation])

  const roles = useMemo(() => {
    const list = activation?.roles ?? []
    return { connectionIds: list.map((r) => r.id), connectionNames: list.map((r) => r.name) }
  }, [activation])
  const cards = useMemo(() => {
    if (!activation) return []
    return buildCards({
      subtype: setup.subtype,
      free,
      gates: providerGates({ hasRedactCredentials, redactProvider, providerOk: activation.providerOk }),
      lists: activation.lists,
      ...roles,
    })
  }, [activation, roles, setup.subtype, free, hasRedactCredentials, redactProvider])
  const onCta = useFeatureCta('resource-success', roles)

  if (!isAdmin || !activation) return null
  return <FeatureCards cards={cards} onCta={onCta} />
}
