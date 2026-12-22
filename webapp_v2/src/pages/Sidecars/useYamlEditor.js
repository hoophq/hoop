import { useCallback, useEffect, useRef, useState } from 'react'
import { sidecarsService } from '@/services/sidecars'

// Off, the sidecar page keeps only its forms (YED-11).
export const YAML_EDITOR_FLAG = 'experimental.sidecar_config_editor'

// How long typing must pause before the text is checked (YED-02).
export const CHECK_DELAY_MS = 500

const TOO_LARGE = 'The text is larger than 1 MiB. Hoop checks and saves up to 1 MiB.'

// What the gateway answered as problems: a 422's list, else its message, as
// one problem. Null when the answer carries neither (a network error).
export function problemsOf(error) {
  if (error?.response?.status === 413) return [TOO_LARGE]
  const data = error?.response?.data
  if (Array.isArray(data?.problems) && data.problems.length > 0) return data.problems
  if (data?.message) return [data.message]
  return null
}

// A gateway without the editor's routes answers 404 with no message: the
// router's own answer (YED-12). The editor's routes answer a 404 with one
// ("sidecar not found").
export function routeMissing(error) {
  return error?.response?.status === 404 && !error?.response?.data?.message
}

// What a refused save means for the page. A refusal of the text (422, or 413
// for its size) shows as that text's problems (YED-15), but only while that
// text is still in the editor: a newer text has its own check, so the
// refusal is reported instead. Any other refusal (a deleted sidecar, the
// admin's role, the flag) is reported, and the text stays.
export function saveRefusal(error, unchanged) {
  if (routeMissing(error)) return { kind: 'missing' }
  const status = error?.response?.status
  if (status === 409) {
    return { kind: 'conflict', revision: error.response.data?.revision, message: error.response.data?.message }
  }
  const problems = status === 413 || status === 422 ? problemsOf(error) : null
  if (problems && unchanged) return { kind: 'problems', problems }
  return { kind: 'error' }
}

// The text after a save stored `sent`: the stored text, unless the admin
// typed while the save ran. Then their newer text stays, unsaved.
export function textAfterSave(sent, current, stored) {
  return current === sent ? stored : current
}

/**
 * The YAML editor's state for one sidecar: the stored document as YAML, the
 * admin's text, the problems of the last check, and the save.
 *
 * Each pause in typing checks the text on the gateway, which stores nothing.
 * A newer text cancels the request of an older one and drops its answer, so
 * the problems on screen are always the current text's.
 *
 * `load.status` is `loading`, `ready`, `missing` (the gateway has no editor
 * routes: one answered 404 with no message, at load or later) or `error`. `check.status` is `checking`, `done`
 * or `failed` (the check could not run; the text was not judged).
 */
export function useYamlEditor(sidecarId) {
  const [load, setLoad] = useState({ status: 'loading' })
  const [base, setBase] = useState({ yaml: '', revision: '' })
  const [text, setText] = useState('')
  const [check, setCheck] = useState({ status: 'checking', problems: [] })
  const [saving, setSaving] = useState(false)
  const [conflict, setConflict] = useState(null)
  const generation = useRef(0)
  // The text in the editor now, for a save that answers after the admin
  // typed again.
  const latest = useRef('')

  const edit = useCallback((next) => {
    latest.current = next
    setText(next)
  }, [])

  const adopt = useCallback(
    (data) => {
      setBase({ yaml: data.yaml, revision: data.revision })
      edit(data.yaml)
      setConflict(null)
    },
    [edit],
  )

  const reload = useCallback(async () => {
    setLoad({ status: 'loading' })
    try {
      const { data } = await sidecarsService.getYaml(sidecarId)
      adopt(data)
      setLoad({ status: 'ready' })
    } catch (error) {
      setLoad({ status: routeMissing(error) ? 'missing' : 'error', error })
    }
  }, [sidecarId, adopt])

  useEffect(() => {
    reload()
  }, [reload])

  useEffect(() => {
    if (load.status !== 'ready') return undefined
    const id = ++generation.current
    const controller = new AbortController()
    setCheck((c) => ({ ...c, status: 'checking' }))
    const timer = setTimeout(async () => {
      try {
        const { data } = await sidecarsService.checkYaml(sidecarId, text, { signal: controller.signal })
        if (id === generation.current) setCheck({ status: 'done', problems: data?.problems ?? [] })
      } catch (error) {
        if (id !== generation.current || controller.signal.aborted) return
        // The routes went away under the page: a gateway older than the
        // editor took the request.
        if (routeMissing(error)) {
          setLoad({ status: 'missing', error })
          return
        }
        const problems = error?.response?.status === 413 ? [TOO_LARGE] : null
        setCheck(problems ? { status: 'done', problems } : { status: 'failed', problems: [], error })
      }
    }, CHECK_DELAY_MS)
    return () => {
      clearTimeout(timer)
      controller.abort()
    }
  }, [sidecarId, text, load.status])

  // Saves the text against the revision it was loaded from. Answers
  // `{ ok: true }`, or `{ ok: false }` with the problems on screen, the
  // conflict set, or `error` when neither explains the refusal. The editor
  // stays open while the save runs: what the admin types meanwhile is kept.
  const save = useCallback(async () => {
    const sent = text
    setSaving(true)
    try {
      const { data } = await sidecarsService.putYaml(sidecarId, { yaml: sent, revision: base.revision })
      setBase({ yaml: data.yaml, revision: data.revision })
      edit(textAfterSave(sent, latest.current, data.yaml))
      setConflict(null)
      return { ok: true }
    } catch (error) {
      const refusal = saveRefusal(error, latest.current === sent)
      switch (refusal.kind) {
        case 'missing':
          setLoad({ status: 'missing', error })
          return { ok: false }
        case 'conflict':
          setConflict({ revision: refusal.revision, message: refusal.message })
          return { ok: false }
        case 'problems':
          // The admin's text stays: a refused save changes nothing on
          // screen but the problems (YED-15). They replace the check of the
          // same text that may still run.
          generation.current++
          setCheck({ status: 'done', problems: refusal.problems })
          return { ok: false }
        default:
          return { ok: false, error }
      }
    } finally {
      setSaving(false)
    }
  }, [sidecarId, text, base.revision, edit])

  return {
    load,
    reload,
    text,
    setText: edit,
    // Also when the routes went away under the page, so the text is kept.
    dirty: (load.status === 'ready' || load.status === 'missing') && text !== base.yaml,
    check,
    saving,
    save,
    conflict,
  }
}
