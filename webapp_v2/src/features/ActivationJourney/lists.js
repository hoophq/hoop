import { aiSessionAnalyzerService } from '@/services/aiSessionAnalyzer'
import { dataMaskingService } from '@/services/dataMasking'
import { guardrailsService } from '@/services/guardrails'

// A failed request reads as "not configured": promotion degrades, never errors.
export async function fetchActivationLists() {
  const [guardrails, masking, analyzer, provider] = await Promise.allSettled([
    guardrailsService.list(),
    dataMaskingService.list(),
    aiSessionAnalyzerService.listRules(),
    aiSessionAnalyzerService.getProvider(),
  ])
  const value = (result, pick) => (result.status === 'fulfilled' ? pick(result.value.data) ?? [] : [])
  return {
    lists: {
      guardrails: value(guardrails, (data) => data),
      masking: value(masking, (data) => data),
      'ai-analyzer': value(analyzer, (data) => data?.data),
    },
    providerOk: provider.status === 'fulfilled',
  }
}
