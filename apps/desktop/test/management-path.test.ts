import { afterEach, describe, expect, it, vi } from 'vitest'
import { ManagementProxy, validateManagementCall } from '../shared/management'

describe('management responses', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('rejects successful non-Prism responses but allows empty delete replies', async () => {
    const proxy = new ManagementProxy('http://127.0.0.1:4931')
    vi.stubGlobal('fetch', vi.fn()
      .mockResolvedValueOnce(new Response('<html>Another program</html>'))
      .mockResolvedValueOnce(new Response(''))
      .mockResolvedValueOnce(new Response(null, { status: 204 })))
    for (const path of ['/api/v1/providers', '/api/v1/accounts']) {
      expect(await proxy.call({ method: 'GET', path })).toMatchObject({
        ok: false, status: 200, error: 'The answer did not come from Prism',
      })
    }
    expect(await proxy.call({ method: 'DELETE', path: '/api/v1/accounts/a' })).toMatchObject({ ok: true, status: 204 })
  })
})

describe('management path validation', () => {
  it('accepts auth sessions and generation CAS query parameters', () => {
    expect(
      validateManagementCall({
        method: 'GET',
        path: '/api/v1/auth/codex/status?session=session-123',
      }),
    ).toMatchObject({ path: '/api/v1/auth/codex/status?session=session-123' })
    expect(
      validateManagementCall({
        method: 'DELETE',
        path: '/api/v1/providers/custom?expectedGeneration=7',
      }),
    ).toMatchObject({ path: '/api/v1/providers/custom?expectedGeneration=7' })
    expect(validateManagementCall({ method: 'GET', path: '/api/v1/providers?verbose=true' })).toMatchObject({
      path: '/api/v1/providers?verbose=true',
    })
    expect(
      validateManagementCall({
        method: 'POST',
        path: '/api/v1/integrations/codex/apply?force=true',
      }),
    ).toMatchObject({ path: '/api/v1/integrations/codex/apply?force=true' })
    expect(
      validateManagementCall({
        method: 'GET',
        path: '/api/v1/stats?range=7d',
      }),
    ).toMatchObject({ path: '/api/v1/stats?range=7d' })
  })

  it('accepts a connect link in the POST body', () => {
    const body = { link: 'prism://connect?v=1&id=edge&wire=responses&endpoint=http%3A%2F%2F10.0.0.1%3A8080%2Fv1', dryRun: true }
    expect(validateManagementCall({ method: 'POST', path: '/api/v1/connect', body })).toEqual({
      method: 'POST',
      path: '/api/v1/connect',
      body,
    })
  })

  it('rejects traversal, fragments, unknown queries, and DELETE bodies', () => {
    const invalid = [
      '/api/v1/../../secret',
      '/api/v1/%2e%2e/secret',
      '/api/v1/providers#fragment',
      '/api/v1/providers?redirect=https%3A%2F%2Fevil.example',
      '/api/v1/providers?expectedGeneration=',
    ]
    for (const path of invalid) {
      expect(() => validateManagementCall({ method: 'GET', path })).toThrow(/safe \/api\/v1/)
    }
    expect(() =>
      validateManagementCall({
        method: 'DELETE',
        path: '/api/v1/providers/custom?expectedGeneration=7',
        body: { expectedGeneration: 7 },
      }),
    ).toThrow(/body requires POST or PUT/)
  })
})
