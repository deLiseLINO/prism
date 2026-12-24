// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AddAccountModal } from '../renderer/src/components/AddAccountModal'
import { api, ApiError } from '../renderer/src/api'

vi.mock('../renderer/src/bridge', () => ({ bridge: {} }))

const POLL_MS = 1_500

describe('add account modal', () => {
  let root: Root
  let element: HTMLDivElement
  const onAdded = vi.fn()
  const onClose = vi.fn()

  beforeEach(() => {
    Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', true)
    vi.useFakeTimers()
    element = document.createElement('div')
    document.body.appendChild(element)
    root = createRoot(element)
    vi.spyOn(api, 'authStart').mockResolvedValue({ session: 's1', url: 'https://login.example' })
    act(() => root.render(<AddAccountModal onAdded={onAdded} onClose={onClose} />))
  })

  afterEach(() => {
    act(() => root.unmount())
    element.remove()
    vi.useRealTimers()
    vi.restoreAllMocks()
    onAdded.mockReset()
    onClose.mockReset()
  })

  function button(label: string): HTMLButtonElement | undefined {
    return [...document.body.querySelectorAll('button')].find((b) => b.textContent === label)
  }

  async function startLogin(): Promise<void> {
    await act(async () => button('Start login')?.click())
  }

  async function nextPoll(): Promise<void> {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_MS)
    })
  }

  it('finishes a login after failed status checks', async () => {
    vi.spyOn(api, 'authStatus')
      .mockRejectedValueOnce(new Error('connection lost'))
      .mockRejectedValueOnce(new Error('connection lost'))
      .mockResolvedValue({ provider: 'codex', state: 'complete' })
    await startLogin()

    await nextPoll()
    await nextPoll()
    expect(document.body.textContent).toContain('Trying again')
    expect(document.body.textContent).not.toContain('Authorization failed')

    await nextPoll()
    expect(document.body.textContent).toContain('Authorized')
    expect(onAdded).toHaveBeenCalledTimes(1)
  })

  it('stops and offers a new login when the session expired', async () => {
    const status = vi.spyOn(api, 'authStatus').mockRejectedValue(new ApiError(400, 'session_expired', 'auth session expired'))
    await startLogin()

    await nextPoll()
    await nextPoll()

    expect(status).toHaveBeenCalledTimes(1)
    expect(document.body.textContent).toContain('Authorization failed')
    expect(button('Start another login')).toBeDefined()
  })

  function press(from: string, to: string): void {
    act(() => {
      document.body.querySelector(from)?.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
      // A browser sends the click to the nearest common ancestor of the press and the release.
      document.body.querySelector(to)?.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
  }

  it('stays open when a drag from inside ends on the veil', () => {
    press('.dlg__body', '.dlg-veil')
    expect(onClose).not.toHaveBeenCalled()
  })

  it('closes on a click on the veil', () => {
    press('.dlg__body', '.dlg-veil')
    press('.dlg-veil', '.dlg-veil')
    expect(onClose).toHaveBeenCalledTimes(1)
  })
})
