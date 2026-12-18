import { useCallback, useState } from 'react'
import { DARK_KEY, readDark, writeStorage } from './helpers'

export function useDarkMode() {
  const [dark, setDark] = useState(readDark)
  const toggle = useCallback(() => {
    setDark((d) => {
      writeStorage(DARK_KEY, String(!d))
      return !d
    })
  }, [])
  return [dark, toggle]
}
