import { create } from 'zustand'
import { aiSessionAnalyzerService } from '@/services/aiSessionAnalyzer'
import { guardrailsService } from '@/services/guardrails'
import { sidecarsService } from '@/services/sidecars'
import { useAuthStore } from '@/stores/useAuthStore'
import { RULE_APIS, addTemplate, applyBindings, ruleErrorMessage } from '../rules'
import { CUSTOM, DEFAULT_PRESET, findPreset } from './presets'
import {
  analyzerLanes,
  analyzerRule,
  analyzerRuleName,
  analyzerSection,
  asCustom,
  findSidecarTemplate,
  guardrailChanges,
  newAnalyzerChoice,
  ownRuleOf,
  presetProtection,
  ruleLanes,
  runningAnalyzer,
  runningListeners,
} from './wizard'

// The Policies step of the Create flow: it opens when the new sidecar
// checks in, and Skip leaves everything as it is. The Connect flow does not
// use it.
const initial = () => ({
  // The sidecar that checked in, and the listeners it runs.
  sidecar: null,
  listeners: [],
  // The file owns the configuration: Hoop takes it over before the rules.
  fileOwned: false,
  // An analyzer section the sidecar already runs: kept as it is.
  existingAnalyzer: null,
  // The use case on screen: null until the person picks one, and the step
  // shows only the cards until then. A use case is computed from the
  // listeners each time; Custom is the person's own set, kept in `custom`
  // until the page closes, so picking a use case and back loses nothing.
  presetId: null,
  custom: null,
  analyzer: newAnalyzerChoice({ isFree: true }),
  // The org's AI provider in Hoop: undefined until read, null when none.
  orgProvider: undefined,
  // The org's own sidecar analyzer rules, offered beside the profiles.
  analyzerRules: [],
  applying: false,
  applyError: null,
  applied: false,
  // The changes, once applied: [{ key, label, status, error }].
  tasks: [],
})

// A response from before reset() belongs to a page that is gone.
let session = 0

export const useSidecarCreateStore = create((set, get) => {
  const current = () => {
    const id = session
    return () => id === session
  }

  // One rule change. Reads the org's Guardrails each time: a retry must bind
  // the rule a failed create may have made.
  const runTask = async (task) => {
    const { sidecar } = get()
    try {
      // The analyzer section first: a served document with an analyzer
      // rule and no provider is refused (Config.CheckServedAnalyzer).
      if (task.kind === 'analyzer') {
        if (task.section) await sidecarsService.patch(sidecar.id, { analyzer: task.section })
        if (task.payload) {
          await aiSessionAnalyzerService.createRule(task.payload)
          return null
        }
        // One of the org's own rules: bound to the listeners, not created.
        const rule = (await RULE_APIS['ai-analyzer'].list()).find((r) => r.name === task.ruleName)
        if (!rule) return new Error(`The AI Analyzer rule "${task.ruleName}" no longer exists.`)
        const [failed] = await applyBindings(RULE_APIS['ai-analyzer'], sidecar, task.lanes, [{ rule, on: true }])
        return failed?.error ?? null
      }
      const { data } = await guardrailsService.list()
      const existing = (data ?? []).find((r) => r.name === task.templateId)
      if (task.kind === 'unbind') {
        if (!existing) return null
        const [failed] = await applyBindings(RULE_APIS.guardrails, sidecar, task.lanes, [{ rule: existing, on: false }])
        return failed?.error ?? null
      }
      return await addTemplate(findSidecarTemplate(task.templateId), sidecar, task.lanes, existing)
    } catch (err) {
      return err
    }
  }

  const settle = (key, error) =>
    set((s) => ({
      tasks: s.tasks.map((t) =>
        t.key === key ? { ...t, status: error ? 'failed' : 'done', error: error ? ruleErrorMessage(error) : null } : t,
      ),
    }))

  return {
    ...initial(),

    reset: () => {
      session += 1
      set(initial())
    },
    update: (patch) => set(patch),
    setAnalyzer: (patch) => set((s) => ({ analyzer: { ...s.analyzer, ...patch } })),

    // What the listeners run: the preset's set, or Custom.
    protection: (isFree) => {
      const { presetId, custom, listeners } = get()
      if (presetId === CUSTOM.id && custom) return custom
      return presetProtection(listeners, findPreset(presetId) ?? findPreset(DEFAULT_PRESET), isFree)
    },

    // The org's AI provider fills the own-provider defaults. A 404 means
    // none is set; any other failure is read as none too, so the page
    // falls back to the plain defaults instead of blocking the step.
    loadOrgProvider: async () => {
      const live = current()
      let orgProvider = null
      try {
        const { data } = await aiSessionAnalyzerService.getProvider()
        orgProvider = data ?? null
      } catch {
        orgProvider = null
      }
      if (live()) set({ orgProvider })
    },

    // The org's own sidecar analyzer rules. A failed read offers none: the
    // profiles still work.
    loadAnalyzerRules: async () => {
      const live = current()
      let rules = []
      try {
        rules = (await RULE_APIS['ai-analyzer'].list()).filter((r) => r.sidecar_spec && !r.managed_by)
      } catch {
        rules = []
      }
      if (live()) set({ analyzerRules: rules })
    },

    // Into the Policies step, with the sidecar that checked in.
    openProtection: ({ isFree, multitenant, sidecar }) => {
      const { orgProvider } = get()
      set({
        sidecar,
        listeners: runningListeners(sidecar),
        fileOwned: sidecar?.configuration?.load_from_disk === true,
        existingAnalyzer: runningAnalyzer(sidecar),
        analyzer: newAnalyzerChoice({ isFree, multitenant, orgProvider: orgProvider ?? null }),
      })
    },

    // Custom opens with the person's last set, or with a copy of the preset
    // on screen the first time.
    pickPreset: (id, isFree) => {
      if (id === CUSTOM.id && !get().custom) set({ custom: asCustom(get().protection(isFree)) })
      set({ presetId: id })
    },

    // Any change to the set on screen makes it Custom.
    editProtection: (isFree, change) => {
      set({ presetId: CUSTOM.id, custom: asCustom(change(get().protection(isFree))) })
    },

    // Stores the protection. A file-owned sidecar first moves its
    // configuration to Hoop (PATCH load_from_disk false, sent alone): Hoop
    // adopts the file it reported, with its rules, and binds each listener's
    // default Guardrail. If that move fails, nothing else is sent and the step
    // says why. Then each rule change is one task, listed on the overview
    // with a retry. Returns false when the step must stay open.
    applyProtection: async (isFree) => {
      const live = current()
      const { fileOwned, existingAnalyzer, analyzer, listeners } = get()
      const { guardrails, analyzer: rule } = get().protection(isFree)
      set({ applying: true, applyError: null })
      let sidecar = get().sidecar
      try {
        if (fileOwned) {
          const { data } = await sidecarsService.patch(sidecar.id, { load_from_disk: false })
          sidecar = data
        } else {
          const { data } = await sidecarsService.get(sidecar.id)
          sidecar = data
        }
      } catch (err) {
        if (live()) set({ applying: false, applyError: ruleErrorMessage(err) })
        return false
      }
      if (!live()) return false
      const bound = sidecar.bound_rules ?? []
      const changes = guardrailChanges(guardrails, bound)
      const kept = bound.filter(
        (b) =>
          b.kind === 'guardrail' &&
          !changes.remove.some((r) => r.templateId === b.rule_name && r.lanes.includes(b.listener_name)),
      )
      // A listener runs one analyzer rule, so one the file brought keeps it.
      const analyzed = new Set(bound.filter((b) => b.kind === 'analyzer').map((b) => b.listener_name))
      const lanes = ruleLanes(rule, analyzerLanes(listeners)).filter((l) => !analyzed.has(l))
      const ownRule = ownRuleOf(rule.choice)
      // A section the sidecar already runs stays; otherwise the choice here.
      const section = existingAnalyzer ? null : analyzerSection(analyzer, lanes)
      const analyzerOn = lanes.length > 0 && (existingAnalyzer || section)
      const tasks = [
        ...(fileOwned
          ? [{ key: 'moved', label: 'Configuration moved to Hoop, with the rules of its file', status: 'done' }]
          : []),
        ...kept.map((b) => ({
          key: `bound:${b.rule_name}/${b.listener_name}`,
          label: `Guardrail "${b.rule_name}" on ${b.listener_name}`,
          status: 'done',
        })),
        ...changes.remove.map((r) => ({
          key: `unbind:${r.templateId}`,
          kind: 'unbind',
          templateId: r.templateId,
          lanes: r.lanes,
          label: `Guardrail "${r.templateId}" removed from ${r.lanes.join(', ')}`,
          status: 'running',
        })),
        ...changes.add.map((a) => ({
          key: `add:${a.templateId}`,
          kind: 'add',
          templateId: a.templateId,
          lanes: a.lanes,
          label: `Guardrail "${a.templateId}" on ${a.lanes.join(', ')}`,
          status: 'running',
        })),
        ...(analyzerOn
          ? [
              {
                key: 'analyzer',
                kind: 'analyzer',
                section,
                payload: analyzerRule(sidecar, rule, lanes),
                ruleName: ownRule,
                lanes,
                label: `AI Analyzer rule "${ownRule ?? analyzerRuleName(sidecar.name)}" on ${lanes.join(', ')}`,
                status: 'running',
              },
            ]
          : []),
      ]
      set({ sidecar, tasks, applying: false, applied: true })
      // In order: an unbind frees the free plan's one Guardrail for its swap.
      for (const task of tasks.filter((t) => t.status === 'running')) {
        const error = await runTask(task)
        if (!live()) return true
        settle(task.key, error)
      }
      return true
    },

    retryTask: async (key) => {
      const live = current()
      const task = get().tasks.find((t) => t.key === key)
      if (!task) return
      set((s) => ({ tasks: s.tasks.map((t) => (t.key === key ? { ...t, status: 'running', error: null } : t)) }))
      const error = await runTask(task)
      if (live()) settle(key, error)
    },
  }
})

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) useSidecarCreateStore.getState().reset()
})
