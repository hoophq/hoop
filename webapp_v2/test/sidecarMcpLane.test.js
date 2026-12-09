import { describe, expect, it, vi } from 'vitest'
import { matchOptions, targetProtocols } from '@/pages/Features/DataMasking/helpers'
import { laneFeatureBlocked, protocolInfo } from '@/pages/Sidecars/config'
import { featureList } from '@/pages/Sidecars/features'
import { formToListener, listenerToForm, protocolOptions } from '@/pages/Sidecars/listeners'
import { addBlocked, targetLanes } from '@/pages/Sidecars/rules'
import { listenerAccepts } from '@/pages/Sidecars/schema'
import {
  GUARDRAIL_RULE_TYPES,
  REVIEW_ACTION,
  analyzerActionsFor,
  mcpListFilled,
  mcpListKey,
  operationsFor,
  ruleTypesFor,
} from '@/pages/sidecarRuleVocabulary'

// rules.js names the rule services; these tests call none of them.
vi.mock('@/services/aiSessionAnalyzer', () => ({ aiSessionAnalyzerService: {} }))
vi.mock('@/services/dataMasking', () => ({ dataMaskingService: {} }))
vi.mock('@/services/guardrails', () => ({ guardrailsService: {} }))

const types = (protocols) => ruleTypesFor(protocols).map((t) => t.value)
const offersProtocol = (protocol, current, capabilities) =>
  protocolOptions(current, capabilities).some((o) => o.value === protocol)
const offers = (current, capabilities) => offersProtocol('mcp', current, capabilities)

describe('an mcp lane', () => {
  it('has an icon', () => {
    expect(protocolInfo('mcp').subtype).toBe('mcp')
  })

  it('has its own operations', () => {
    expect(operationsFor('mcp')).toEqual(['call', 'get', 'show'])
  })

  it('is the only lane offered mcp_tool', () => {
    expect(types(['mcp'])).toContain('mcp_tool')
    expect(types(['postgres'])).not.toContain('mcp_tool')
    expect(types(['mcp', 'postgres'])).not.toContain('mcp_tool')
  })

  it('renders its mcp_gateway, caller_token and downstream_tls blocks', () => {
    for (const key of ['mcp_gateway', 'caller_token', 'downstream_tls']) {
      expect(listenerAccepts('mcp', key)).toBe(true)
    }
    expect(listenerAccepts('postgres', 'mcp_gateway')).toBe(false)
  })

  it('keeps the mcp_gateway keys the form does not render', () => {
    const form = listenerToForm({
      name: 'tools',
      protocol: 'mcp',
      listen: '127.0.0.1:18901',
      upstream: 'http://127.0.0.1:18900/mcp',
      mcp_gateway: { transport: 'streamable-http', max_calls_per_session: 5, tool_rate_limits: { 'search_*': 30 } },
    })
    expect(formToListener(form).mcp_gateway).toEqual({ max_calls_per_session: 5, tool_rate_limits: { 'search_*': 30 } })
  })

  it('is offered only to a sidecar that reports protocol:mcp, or that never handshaked', () => {
    expect(offers('', ['protocol:mcp', 'protocol:postgres'])).toBe(true)
    expect(offers('', ['protocol:postgres'])).toBe(false)
    expect(offers('', [])).toBe(false)
    expect(offers('', null)).toBe(true)
    // A lane already on mcp keeps its protocol in the picker.
    expect(offers('mcp', [])).toBe(true)
  })

  it('gates ica the same way', () => {
    expect(offersProtocol('ica', '', ['protocol:ica'])).toBe(true)
    expect(offersProtocol('ica', '', ['protocol:mcp', 'protocol:postgres'])).toBe(false)
    expect(offersProtocol('ica', '', null)).toBe(true)
    expect(offersProtocol('ica', 'ica', [])).toBe(true)
    expect(offersProtocol('postgres', '', [])).toBe(true)
  })

  it('scopes an mcp_tool rule to call, the one operation it matches', () => {
    expect(GUARDRAIL_RULE_TYPES.find((t) => t.value === 'mcp_tool').scope).toEqual(['call'])
  })

  it('names the tools of a listener mcp_tool rule', () => {
    const detail = (rule) => {
      const listener = { name: 'tools', protocol: 'mcp', guardrails: { rules: [{ name: 'r', type: 'mcp_tool', ...rule }] } }
      const guardrails = featureList(listener, { listeners: [listener] }, []).find((f) => f.key === 'guardrails')
      return guardrails.rules[0].detail
    }
    expect(detail({ tools: ['*delete*'] })).toBe('MCP tool · deny *delete*')
    expect(detail({ allow: ['get_*', 'list_*'] })).toBe('MCP tool · allow only get_*, list_*')
  })

  it('offers mcp_resource and mcp_prompt on an mcp lane only, scoped to get', () => {
    for (const value of ['mcp_resource', 'mcp_prompt']) {
      expect(types(['mcp'])).toContain(value)
      expect(types(['http'])).not.toContain(value)
      expect(GUARDRAIL_RULE_TYPES.find((t) => t.value === value).scope).toEqual(['get'])
    }
  })

  it('edits the deny key of each MCP rule type, or allow', () => {
    expect(mcpListKey('mcp_tool', 'deny')).toBe('tools')
    expect(mcpListKey('mcp_resource', 'deny')).toBe('resources')
    expect(mcpListKey('mcp_prompt', 'deny')).toBe('prompts')
    expect(mcpListKey('mcp_prompt', 'allow')).toBe('allow')
  })

  it('finds an MCP rule whose picked list is empty', () => {
    expect(mcpListFilled({ type: 'mcp_resource', mcpList: 'deny', resources: ['file:///etc/*'] })).toBe(true)
    expect(mcpListFilled({ type: 'mcp_resource', mcpList: 'deny', resources: [' '], allow: ['x'] })).toBe(false)
    expect(mcpListFilled({ type: 'mcp_prompt', mcpList: 'allow', prompts: ['x'] })).toBe(false)
  })

  it('names the URIs and prompts of listener mcp_resource and mcp_prompt rules', () => {
    const detail = (rule) => {
      const listener = { name: 'tools', protocol: 'mcp', guardrails: { rules: [{ name: 'r', ...rule }] } }
      const guardrails = featureList(listener, { listeners: [listener] }, []).find((f) => f.key === 'guardrails')
      return guardrails.rules[0].detail
    }
    expect(detail({ type: 'mcp_resource', resources: ['file:///etc/*'] })).toBe('MCP resource · deny file:///etc/*')
    expect(detail({ type: 'mcp_prompt', allow: ['review_*'] })).toBe('MCP prompt · allow only review_*')
  })

  it('takes mask and analyzer rules, and a mixed sidecar binds them to every lane', () => {
    expect(laneFeatureBlocked('mcp', 'data-masking')).toBeNull()
    expect(laneFeatureBlocked('mcp', 'ai-analyzer')).toBeNull()
    expect(laneFeatureBlocked('mcp', 'guardrails')).toBeNull()
    const mcp = { name: 'tools', protocol: 'mcp' }
    const pg = { name: 'appdb', protocol: 'postgres' }
    const sidecar = { configuration: { listeners: [mcp, pg], analyzer: { provider: 'anthropic' } } }
    expect(addBlocked(sidecar, mcp, 'data-masking')).toBeNull()
    expect(addBlocked(sidecar, mcp, 'ai-analyzer')).toBeNull()
    expect(addBlocked(sidecar, mcp, 'guardrails')).toBeNull()
    expect(targetLanes(sidecar, null, 'data-masking')).toEqual(['tools', 'appdb'])
    expect(targetLanes(sidecar, null, 'ai-analyzer')).toEqual(['tools', 'appdb'])
    expect(targetLanes(sidecar, null, 'guardrails')).toEqual(['tools', 'appdb'])
    const noSection = { configuration: { listeners: [mcp] } }
    expect(addBlocked(noSection, mcp, 'ai-analyzer')).toBeTruthy()
  })

  it('offers the hold for an analyzer rule, an mcp listener included', () => {
    expect(analyzerActionsFor().find((a) => a.value === REVIEW_ACTION)).toBeTruthy()
    expect(analyzerActionsFor().filter((a) => a.disabled)).toHaveLength(0)
  })

  it('offers no column match for a mask rule bound to an mcp listener', () => {
    const sidecars = [
      { id: 's1', configuration: { listeners: [{ name: 'tools', protocol: 'MCP' }, { name: 'appdb', protocol: 'postgres' }] } },
    ]
    const protocols = targetProtocols(
      [
        { sidecar_id: 's1', listener_name: 'tools' },
        { sidecar_id: 's1', listener_name: 'appdb' },
        { sidecar_id: 's2', listener_name: 'gone' },
      ],
      sidecars,
    )
    expect(protocols).toEqual(['mcp', 'postgres', ''])
    const disabled = (mcpBound) => matchOptions(mcpBound).filter((m) => m.disabled).map((m) => m.value)
    expect(disabled(true)).toEqual(['columns'])
    expect(disabled(false)).toEqual([])
  })
})
