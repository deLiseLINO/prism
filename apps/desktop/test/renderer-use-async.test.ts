import { describe, expect, it } from 'vitest'
import { describeError } from '../renderer/src/useAsync'

describe('describeError helper', () => {
  it('shows the message without the machine code', () => {
    const err = Object.assign(new Error('The settings changed.'), { code: 'stale_generation' })
    expect(describeError(err)).toBe('The settings changed.')
  })

  it('drops the program name in front of the message only', () => {
    expect(describeError(new Error('prism: unknown host edge'))).toBe('unknown host edge')
    expect(describeError(new Error('ssh: prism: not found'))).toBe('ssh: prism: not found')
  })
})