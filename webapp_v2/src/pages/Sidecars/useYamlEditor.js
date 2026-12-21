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

  const adopt = useCallback((data) => {
    setBase({ yaml: data.yaml, revision: data.revision })
    setText(data.yaml)
    setConflict(null)
  }, [])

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
  // conflict set, or `error` when neither explains the refusal.
  const save = useCallback(async () => {
    setSaving(true)
    try {
      const { data } = await sidecarsService.putYaml(sidecarId, { yaml: text, revision: base.revision })
      adopt(data)
      return { ok: true }
    } catch (error) {
      if (routeMissing(error)) {
        setLoad({ status: 'missing', error })
        return { ok: false }
      }
      if (error?.response?.status === 409) {
        setConflict({ revision: error.response.data?.revision, message: error.response.data?.message })
        return { ok: false }
      }
      const problems = problemsOf(error)
      // The admin's text stays: a refused save changes nothing on screen
      // but the problems (YED-15).
      if (problems && error?.response?.status < 500) {
        generation.current++
        setCheck({ status: 'done', problems })
        return { ok: false }
      }
      return { ok: false, error }
    } finally {
      setSaving(false)
    }
  }, [sidecarId, text, base.revision, adopt])

  return {
    load,
    reload,
    text,
    setText,
    // Also when the routes went away under the page, so the text is kept.
    dirty: (load.status === 'ready' || load.status === 'missing') && text !== base.yaml,
    check,
    saving,
    save,
    conflict,
  }
}
