import { describe, expect, it } from 'vitest'
import { textEchoes } from '@/components/CodeEditor/echoes'

// The page passes the editor's text back as `value`, and React can deliver an
// older one after newer keys. CodeEditor replaces its text only with a text
// it did not send, so a late echo does not undo a key.
describe('textEchoes', () => {
  it('a late echo is not a text to set', () => {
    const e = textEchoes()
    e.sent('a')
    e.sent('ab')
    expect(e.isEcho('a')).toBe(true)
    expect(e.isEcho('ab')).toBe(true)
  })

  it('a text the editor never sent is a text to set', () => {
    const e = textEchoes()
    e.sent('a')
    e.sent('ab')
    expect(e.isEcho('stored document')).toBe(false)
    // Everything sent before it is forgotten: the page set the text.
    expect(e.isEcho('ab')).toBe(false)
  })

  it('an echo forgets the texts sent before it', () => {
    const e = textEchoes()
    e.sent('a')
    e.sent('ab')
    e.sent('abc')
    expect(e.isEcho('ab')).toBe(true)
    expect(e.isEcho('a')).toBe(false)
  })

  it('a page in sync forgets every text sent', () => {
    const e = textEchoes()
    e.sent('a')
    e.sent('ab')
    e.inSync()
    expect(e.isEcho('a')).toBe(false)
  })

  it('a text typed, deleted and typed again is still an echo', () => {
    const e = textEchoes()
    e.sent('a')
    e.sent('ab')
    e.sent('a')
    expect(e.isEcho('a')).toBe(true)
    expect(e.isEcho('ab')).toBe(true)
    expect(e.isEcho('a')).toBe(true)
  })

  it('keeps only the newest texts', () => {
    const e = textEchoes(2)
    e.sent('a')
    e.sent('ab')
    e.sent('abc')
    expect(e.isEcho('a')).toBe(false)
  })
})
