import { useNavigate } from 'react-router-dom'
import { EVENTS } from '@/services/analytics'
import { useUserStore } from '@/stores/useUserStore'
import { ctaPath } from './activation'

const SALES_URL = 'https://hoop.dev/meet'
const INTERCOM_MESSAGE = 'I want to upgrade my current plan'

// Runs a card or banner CTA. `roles` ({ connectionIds, connectionNames }) ride
// along in ?connections=.
export function useFeatureCta(surface, roles, onNavigate) {
  const navigate = useNavigate()
  const trackEvent = useUserStore((s) => s.trackEvent)
  const showIntercomMessage = useUserStore((s) => s.showIntercomMessage)

  return (card) => {
    trackEvent(EVENTS.ACTIVATION_FEATURE_CTA, { feature: card.feature, surface, kind: card.cta.kind })
    if (card.cta.kind === 'talk-to-sales') {
      if (!showIntercomMessage(INTERCOM_MESSAGE)) window.open(SALES_URL, '_blank', 'noopener,noreferrer')
      return
    }
    onNavigate?.()
    navigate(ctaPath(card, roles))
  }
}
