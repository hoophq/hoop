import { useCallback, useEffect, useRef, useState } from 'react'

// The CLJS runner stores its pane sizes as "first,second" in px (allotment).
function readSize(key, index, fallback) {
  if (!key) return fallback
  try {
    const value = Number.parseInt((localStorage.getItem(key) || '').split(',')[index], 10)
    return Number.isFinite(value) && value > 0 ? value : fallback
  } catch {
    return fallback
  }
}

// The pane on the other side of a handle keeps 30px, allotment's default minSize in CLJS.
export const OTHER_MIN = 30

// `room` is the pane's size plus what the other pane can give up.
export function clampPane(size, { min, max, room }) {
  const hi = Math.min(max, room)
  return Math.min(Math.max(size, Math.min(min, hi)), hi)
}

// A pane resized by dragging a handle; with no storageKey the size lasts for
// this page only. axis 'x' grows to the right, 'y' grows upward (the output
// pane sits at the bottom).
export function usePaneSize({ storageKey, index, fallback, min, max, axis }) {
  const [size, setSize] = useState(() => Math.min(Math.max(readSize(storageKey, index, fallback), min), max))
  const drag = useRef(null)
  const current = useRef(size)
  useEffect(() => {
    current.current = size
  }, [size])

  // The other pane is after the handle on the x axis and before it on the y axis.
  const roomFor = useCallback(
    (handle) => {
      const other = axis === 'x' ? handle.nextElementSibling : handle.previousElementSibling
      const otherSize = other ? (axis === 'x' ? other.clientWidth : other.clientHeight) : 0
      return current.current + otherSize - OTHER_MIN
    },
    [axis],
  )

  const containerSize = useCallback(
    (handle) => (axis === 'x' ? handle.parentElement.clientWidth : handle.parentElement.clientHeight),
    [axis],
  )

  const save = useCallback(
    (value, total) => {
      if (!storageKey) return
      const other = Math.max(total - value, 0)
      try {
        localStorage.setItem(storageKey, index === 0 ? `${value},${other}` : `${other},${value}`)
      } catch {
        // storage off: the size lasts for this page only
      }
    },
    [storageKey, index],
  )

  const onPointerDown = useCallback(
    (event) => {
      event.preventDefault()
      const total = containerSize(event.currentTarget)
      const room = roomFor(event.currentTarget)
      drag.current = { start: axis === 'x' ? event.clientX : event.clientY, size, total, room }
      event.currentTarget.setPointerCapture(event.pointerId)
    },
    [axis, size, containerSize, roomFor],
  )

  const onPointerMove = useCallback(
    (event) => {
      if (!drag.current) return
      const pos = axis === 'x' ? event.clientX : event.clientY
      const delta = axis === 'x' ? pos - drag.current.start : drag.current.start - pos
      setSize(clampPane(drag.current.size + delta, { min, max, room: drag.current.room }))
    },
    [axis, min, max],
  )

  const onPointerUp = useCallback(
    (event) => {
      if (!drag.current) return
      const { total } = drag.current
      drag.current = null
      event.currentTarget.releasePointerCapture(event.pointerId)
      save(current.current, total)
    },
    [save],
  )

  const onKeyDown = useCallback(
    (event) => {
      const grow = axis === 'x' ? 'ArrowRight' : 'ArrowUp'
      const shrink = axis === 'x' ? 'ArrowLeft' : 'ArrowDown'
      if (event.key !== grow && event.key !== shrink) return
      event.preventDefault()
      const room = roomFor(event.currentTarget)
      const next = clampPane(current.current + (event.key === grow ? 16 : -16), { min, max, room })
      current.current = next
      setSize(next)
      save(next, containerSize(event.currentTarget))
    },
    [axis, min, max, save, containerSize, roomFor],
  )

  return {
    size,
    handleProps: {
      role: 'separator',
      tabIndex: 0,
      'aria-orientation': axis === 'x' ? 'vertical' : 'horizontal',
      'aria-valuenow': size,
      'aria-valuemin': min,
      'aria-valuemax': max,
      onPointerDown,
      onPointerMove,
      onPointerUp,
      onKeyDown,
    },
  }
}
