import { describe, expect, it } from 'vitest'
import type { AppUpdater } from 'electron-updater'
import { NewestReleaseProvider } from '../main/updater/newest-release-provider'

type RuntimeOptions = ConstructorParameters<typeof NewestReleaseProvider>[2]

const BASE = '/acme/app/releases'

function github(tags: readonly string[]) {
  const stable = tags.find((tag) => !tag.includes('-'))
  return (path: string): string => {
    if (path === `${BASE}.atom`) {
      const entries = tags.map((tag) => `<entry><link href="https://github.com${BASE}/tag/${tag}"/><title>${tag}</title><content>notes</content></entry>`)
      return `<?xml version="1.0"?><feed>${entries.join('')}</feed>`
    }
    if (path === `${BASE}/latest` && stable) return JSON.stringify({ tag_name: stable })
    const manifest = path.match(/\/download\/v([^/]+)\/(latest|rc|beta)-mac\.yml$/)
    if (manifest && tags.includes(`v${manifest[1]}`)) {
      const channel = manifest[1]?.match(/-(rc|beta)\./)?.[1] ?? 'latest'
      if (channel === manifest[2]) return `version: ${manifest[1]}\nfiles: []\n`
    }
    throw new Error(`404 ${path}`)
  }
}

function newest(tags: readonly string[], channel: 'latest' | 'beta' | 'rc'): Promise<string> {
  const respond = github(tags)
  const updater = { channel, allowPrerelease: channel !== 'latest', currentVersion: '0.0.1', fullChangelog: false } as unknown as AppUpdater
  const runtimeOptions = {
    platform: 'darwin',
    isUseMultipleRangeRequest: false,
    executor: { request: async (options: { path: string }) => respond(options.path) },
  } as unknown as RuntimeOptions
  const provider = new NewestReleaseProvider({ provider: 'custom', owner: 'acme', repo: 'app' }, updater, runtimeOptions)
  return provider.getLatestVersion().then((release) => release.version)
}

describe('NewestReleaseProvider', () => {
  it('offers the stable release that follows an rc', async () => {
    expect(await newest(['v0.1.0', 'v0.1.0-rc.51', 'v0.1.0-rc.50'], 'rc')).toBe('0.1.0')
  })

  it('offers an rc newer than the stable release', async () => {
    expect(await newest(['v0.1.1-rc.1', 'v0.1.0', 'v0.1.0-rc.51'], 'rc')).toBe('0.1.1-rc.1')
  })

  it('compares versions rather than publish order', async () => {
    expect(await newest(['v0.1.1', 'v0.2.0-rc.1', 'v0.1.0'], 'rc')).toBe('0.2.0-rc.1')
  })

  it('works while only one kind of release exists', async () => {
    expect(await newest(['v0.1.0-rc.2', 'v0.1.0-rc.1'], 'rc')).toBe('0.1.0-rc.2')
    expect(await newest(['v0.1.0'], 'rc')).toBe('0.1.0')
  })

  it('fails when no release can be read', async () => {
    await expect(newest([], 'rc')).rejects.toThrow()
  })

  it('keeps rc releases away from the stable channel', async () => {
    expect(await newest(['v0.1.1-rc.1', 'v0.1.0'], 'latest')).toBe('0.1.0')
  })
})
