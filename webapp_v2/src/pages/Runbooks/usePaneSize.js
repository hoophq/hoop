import { useCallback, useEffect, useRef, useState } from 'react'

// The CLJS runner stores its pane sizes as "first,second" in px (allotment).
function readSize(key, index, fallback) {
  try {
    const value = Number.parseInt((localStorage.getItem(key) || '').split(',')[index], 10)
    return Number.isFinite(value) && value > 0 ? value : fallback
  } catch {
    return fallback
  }
}

// A pane resized by dragging a handle. axis 'x' grows to the right, 'y' grows
// upward (the output pane sits at the bottom).
export function usePaneSize({ storageKey, index, fallback, min, max, axis }) {
  const [size, setSize] = useState(() => Math.min(Math.max(readSize(storageKey, index, fallback), min), max))
  const drag = useRef(null)
  const current = useRef(size)
  useEffect(() => {
    current.current = size
  }, [size])

  const onPointerDown = useCallback(
    (event) => {
      event.preventDefault()
      const container = event.currentTarget.parentElement
      const total = axis === 'x' ? container.clientWidth : container.clientHeight
      drag.current = { start: axis === 'x' ? event.clientX : event.clientY, size, total }
      event.currentTarget.setPointerCapture(event.pointerId)
    },
    [axis, size],
  )

  const onPointerMove = useCallback(
    (event) => {
      if (!drag.current) return
      const pos = axis === 'x' ? event.clientX : event.clientY
      const delta = axis === 'x' ? pos - drag.current.start : drag.current.start - pos
      setSize(Math.min(Math.max(drag.current.size + delta, min), max))
    },
    [axis, min, max],
  )

  const onPointerUp = useCallback(
    (event) => {
      if (!drag.current) return
      const { total } = drag.current
      drag.current = null
      event.currentTarget.releasePointerCapture(event.pointerId)
      const value = current.current
      const other = Math.max(total - value, 0)
      try {
        localStorage.setItem(storageKey, index === 0 ? `${value},${other}` : `${other},${value}`)
      } catch {
        // storage off: the size lasts for this page only
      }
    },
    [storageKey, index],
  )

  const onKeyDown = useCallback(
    (event) => {
      const grow = axis === 'x' ? 'ArrowRight' : 'ArrowUp'
      const shrink = axis === 'x' ? 'ArrowLeft' : 'ArrowDown'
      if (event.key !== grow && event.key !== shrink) return
      event.preventDefault()
      setSize((s) => Math.min(Math.max(s + (event.key === grow ? 16 : -16), min), max))
    },
    [axis, min, max],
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
