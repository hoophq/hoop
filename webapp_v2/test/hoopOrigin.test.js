import { describe, expect, it } from 'vitest'
import { toHoopOrigin } from '@/pages/Auth/Login/hoopOrigin'

describe('toHoopOrigin', () => {
  it('adds https to a bare host', () => {
    expect(toHoopOrigin('hoop.example.com')).toBe('https://hoop.example.com')
  })

  it('keeps the scheme and drops the path', () => {
    expect(toHoopOrigin(' http://hoop.example.com:8009/login?x=1 ')).toBe('http://hoop.example.com:8009')
  })

  it('rejects text that is not a web address', () => {
    expect(toHoopOrigin('')).toBeNull()
    expect(toHoopOrigin('not a url')).toBeNull()
    expect(toHoopOrigin('hoop')).toBeNull()
  })
})
