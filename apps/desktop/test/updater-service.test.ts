import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { EventEmitter } from 'node:events'
import type { AppUpdater } from 'electron-updater'
import type { UpdaterStatus } from '@prism/contracts'

class FakeAutoUpdater extends EventEmitter implements AppUpdater {
  autoDownload = false
  autoInstallOnAppQuit = true
  allowPrerelease = false
  forceDevUpdateConfig = false
  allowDowngrade = false
  disableDifferentialDownload = false
  autoRunAppAfterInstall = true
  currentVersion = '1.0.0'
  channel = 'latest'
  downloadedUpdateHelper: unknown = null
  app: unknown = null
  updateInfoAndProvider: unknown = null
  isUpdaterActive = false
  readonly logger: unknown = null
  quitAndInstallSpy = vi.fn()
  checkForUpdatesSpy = vi.fn()

  checkForUpdates(): Promise<unknown> {
    this.checkForUpdatesSpy(this.channel)
    this.emit('checking-for-update')
    return Promise.resolve({})
  }

  downloadUpdate(): Promise<null> {
    return Promise.resolve(null)
  }

  quitAndInstall(isSilent: boolean, isForceRunAfter: boolean): void {
    this.quitAndInstallSpy(isSilent, isForceRunAfter)
  }

  getFeedURL(): string {
    return ''
  }
}

async function makeService(autoUpdater: FakeAutoUpdater | null, currentVersion = '1.0.0', canInstall?: () => boolean) {
  const { UpdaterService } = await import('../main/updater/updater')
  const quitApp = vi.fn()
  const log = vi.fn()
  const service = new UpdaterService(
    { currentVersion, policy: { initialCheckDelayMs: 1000, pollIntervalMs: 5000, rcPollIntervalMs: 2000 } },
    { autoUpdater, quitApp, canInstall, log },
  )
  return { service, quitApp, log }
}

function record(service: { subscribe: (listener: (status: UpdaterStatus) => void) => () => void }): UpdaterStatus[] {
  const statuses: UpdaterStatus[] = []
  service.subscribe((status) => statuses.push(status))
  return statuses
}

describe('UpdaterService', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.resetModules()
  })

  it('without an autoUpdater the service is permanently disabled', async () => {
    const { service } = await makeService(null)
    const statuses = record(service)
    service.start()
    expect(service.status.state).toBe('disabled')
    expect(statuses.map((s) => s.state)).toEqual(['disabled'])
    await service.check()
    expect(service.status.state).toBe('disabled')
  })

  it('configures automatic download without installing on app quit', async () => {
    const fake = new FakeAutoUpdater()
    await makeService(fake)
    expect(fake.autoDownload).toBe(true)
    expect(fake.autoInstallOnAppQuit).toBe(false)
    expect(fake.channel).toBe('latest')
    expect(fake.allowPrerelease).toBe(false)
  })

  it('keeps beta builds on the GitHub prerelease channel without downgrades', async () => {
    const fake = new FakeAutoUpdater()
    await makeService(fake, '1.0.0-beta.1')
    expect(fake.channel).toBe('beta')
    expect(fake.allowPrerelease).toBe(true)
    expect(fake.allowDowngrade).toBe(false)
  })

  it('keeps rc builds on their own prerelease channel without downgrades', async () => {
    const fake = new FakeAutoUpdater()
    await makeService(fake, '1.0.1-rc.1')
    expect(fake.channel).toBe('rc')
    expect(fake.allowPrerelease).toBe(true)
    expect(fake.allowDowngrade).toBe(false)
  })

  it('a stable build can request the rc channel and leave it again', async () => {
    const fake = new FakeAutoUpdater()
    const { service } = await makeService(fake, '1.0.0')
    service.setRcChannel(true)
    expect(fake.channel).toBe('rc')
    expect(fake.allowPrerelease).toBe(true)
    expect(fake.allowDowngrade).toBe(false)
    service.setRcChannel(false)
    expect(fake.channel).toBe('latest')
    expect(fake.allowPrerelease).toBe(false)
    expect(fake.allowDowngrade).toBe(false)
  })

  it('turning the switch off on an rc build leaves the rc channel', async () => {
    const fake = new FakeAutoUpdater()
    const { service } = await makeService(fake, '1.0.1-rc.1')
    service.setRcChannel(false)
    expect(fake.channel).toBe('latest')
    expect(fake.allowPrerelease).toBe(false)
  })

  it('waits for a slow stored opt-out before checking an RC build', async () => {
    const fake = new FakeAutoUpdater()
    const { service } = await makeService(fake, '1.0.1-rc.1')
    service.start()
    await vi.advanceTimersByTimeAsync(2000)
    expect(fake.checkForUpdatesSpy).not.toHaveBeenCalled()
    service.setRcChannel(false)
    service.setRcChannel(false)
    expect(fake.checkForUpdatesSpy.mock.calls).toEqual([['latest']])
  })

  it('ignores results from a check that started before the channel changed', async () => {
    const fake = new FakeAutoUpdater()
    const pending = Promise.withResolvers<unknown>()
    const { service } = await makeService(fake)
    vi.spyOn(fake, 'checkForUpdates').mockReturnValueOnce(pending.promise)
    service.setRcChannel(true)
    service.setRcChannel(false)
    fake.emit('update-available', { version: '1.3.0-rc.1' })
    fake.emit('error', new Error('old channel failed'))
    pending.reject(new Error('old channel failed'))
    await vi.advanceTimersByTimeAsync(0)
    expect(fake.checkForUpdatesSpy.mock.calls).toEqual([['latest']])
    expect(service.status).toMatchObject({ state: 'checking', availableVersion: null, error: null })
    fake.emit('update-not-available')
    expect(service.status.state).toBe('up-to-date')
  })

  it('waits for the old download to finish before fetching from the new channel', async () => {
    const fake = new FakeAutoUpdater()
    const download = Promise.withResolvers<string[]>()
    const { service } = await makeService(fake)
    const statuses = record(service)
    vi.spyOn(fake, 'checkForUpdates').mockResolvedValueOnce({ downloadPromise: download.promise })
    service.setRcChannel(true)
    fake.emit('update-available', { version: '1.3.0-rc.1' })
    await vi.advanceTimersByTimeAsync(0)
    service.setRcChannel(false)
    expect(fake.checkForUpdatesSpy).not.toHaveBeenCalled()
    fake.emit('update-downloaded', { version: '1.3.0-rc.1' })
    download.resolve([])
    await vi.advanceTimersByTimeAsync(0)
    expect(fake.checkForUpdatesSpy.mock.calls).toEqual([['latest']])
    expect(statuses.some((status) => status.downloadedVersion !== null)).toBe(false)
    fake.emit('update-available', { version: '1.2.0' })
    fake.emit('update-downloaded', { version: '1.2.0' })
    expect(service.status.downloadedVersion).toBe('1.2.0')
  })

  it('first poll fires after the initial delay, then re-arms at the poll interval', async () => {
    const fake = new FakeAutoUpdater()
    const { service } = await makeService(fake)
    service.start()
    expect(fake.checkForUpdatesSpy).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1000)
    expect(fake.checkForUpdatesSpy).toHaveBeenCalledTimes(1)
    expect(service.status.state).toBe('checking')
    fake.emit('update-not-available', { version: '1.0.0' })
    expect(service.status.state).toBe('up-to-date')
    await vi.advanceTimersByTimeAsync(4999)
    expect(fake.checkForUpdatesSpy).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1)
    expect(fake.checkForUpdatesSpy).toHaveBeenCalledTimes(2)
  })

  it('polls an rc build twice as often as a stable build', async () => {
    const stable = new FakeAutoUpdater()
    const stableService = await makeService(stable)
    stableService.service.start()
    await vi.advanceTimersByTimeAsync(1000)
    stable.emit('update-not-available', { version: '1.0.0' })
    await vi.advanceTimersByTimeAsync(5000)
    expect(stable.checkForUpdatesSpy).toHaveBeenCalledTimes(2)

    const rc = new FakeAutoUpdater()
    const rcService = await makeService(rc, '1.0.0-rc.1')
    rcService.service.start()
    rcService.service.setRcChannel(true)
    expect(rc.checkForUpdatesSpy).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1000)
    rc.emit('update-not-available', { version: '1.0.0-rc.1' })
    await vi.advanceTimersByTimeAsync(2000)
    expect(rc.checkForUpdatesSpy).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1999)
    expect(rc.checkForUpdatesSpy).toHaveBeenCalledTimes(2)
  })

  it('translates the full happy path through the emitter into status', async () => {
    const fake = new FakeAutoUpdater()
    const { service } = await makeService(fake)
    const statuses = record(service)
    service.start()
    await vi.advanceTimersByTimeAsync(1000)
    fake.emit('update-available', { version: '1.2.0' })
    fake.emit('download-progress', { percent: 42 })
    fake.emit('update-downloaded', { version: '1.2.0' })
    expect(service.status.state).toBe('downloaded')
    expect(service.status.downloadedVersion).toBe('1.2.0')
    expect(service.status.progress).toBe(100)
    service.setRcChannel(false)
    await service.check()
    await vi.advanceTimersByTimeAsync(15_000)
    expect(fake.checkForUpdatesSpy).toHaveBeenCalledTimes(1)
    const last = statuses[statuses.length - 1]
    expect(last.state).toBe('downloaded')
    expect(last.availableVersion).toBe('1.2.0')
  })

  it('install() throws unless a download is staged', async () => {
    const fake = new FakeAutoUpdater()
    const { service, quitApp } = await makeService(fake)
    expect(() => service.install()).toThrow(/no downloaded update/)
    expect(quitApp).not.toHaveBeenCalled()
  })

  it('does not quit or remove a Linux AppImage if its directory became unwritable', async () => {
    const fake = new FakeAutoUpdater()
    let writable = true
    const { service, quitApp } = await makeService(fake, '1.0.0', () => writable)
    service.start()
    await vi.advanceTimersByTimeAsync(1000)
    fake.emit('update-available', { version: '1.2.0' })
    fake.emit('update-downloaded', { version: '1.2.0' })
    writable = false
    expect(() => service.install()).toThrow(/directory is not writable/)
    expect(quitApp).not.toHaveBeenCalled()
    expect(fake.quitAndInstallSpy).not.toHaveBeenCalled()
  })

  it('install() quits the app; pendingInstall drives quitAndInstall with forceRunAfter', async () => {
    const fake = new FakeAutoUpdater()
    const { service, quitApp } = await makeService(fake)
    service.start()
    await vi.advanceTimersByTimeAsync(1000)
    fake.emit('update-available', { version: '1.2.0' })
    fake.emit('update-downloaded', { version: '1.2.0' })
    service.install()
    expect(service.status.state).toBe('installing')
    expect(service.pendingInstall).toBe(true)
    expect(quitApp).toHaveBeenCalledTimes(1)
    service.performInstall()
    expect(fake.quitAndInstallSpy).toHaveBeenCalledWith(false, true)
  })

  it('reports an installer error emitted by the updater without checking again', async () => {
    const fake = new FakeAutoUpdater()
    const { service } = await makeService(fake)
    await service.check()
    fake.emit('update-available', { version: '1.2.0' })
    fake.emit('update-downloaded', { version: '1.2.0' })
    service.install()
    fake.quitAndInstallSpy.mockImplementation(() => fake.emit('error', new Error('install failed')))
    service.performInstall()
    expect(service.status).toMatchObject({ state: 'error', errorStage: 'install', downloadedVersion: '1.2.0' })
    await service.check()
    await vi.advanceTimersByTimeAsync(15_000)
    expect(fake.checkForUpdatesSpy).toHaveBeenCalledTimes(1)
  })

  it('emitter errors while downloading map to error(download) and are logged', async () => {
    const fake = new FakeAutoUpdater()
    const { service, log } = await makeService(fake)
    service.start()
    await vi.advanceTimersByTimeAsync(1000)
    fake.emit('update-available', { version: '1.2.0' })
    fake.emit('error', new Error('checksum failed'))
    expect(service.status.state).toBe('error')
    expect(service.status.errorStage).toBe('download')
    expect(service.status.canRetry).toBe(true)
    expect(log).toHaveBeenCalledWith(expect.stringContaining('download failed (version 1.0.0, channel latest): Error: checksum failed'))
  })

  it('checkForUpdates rejection maps to error(check), is logged, and the poll continues', async () => {
    const fake = new FakeAutoUpdater()
    fake.checkForUpdates = () => {
      fake.emit('checking-for-update')
      return Promise.reject(new Error('no network'))
    }
    const { service, log } = await makeService(fake)
    service.start()
    await vi.advanceTimersByTimeAsync(1000)
    expect(service.status.state).toBe('error')
    expect(service.status.errorStage).toBe('check')
    expect(log).toHaveBeenCalledWith(expect.stringContaining('check failed (version 1.0.0, channel latest): Error: no network'))
    await vi.advanceTimersByTimeAsync(5000)
    expect(service.status.state).toBe('error')
  })

  it('dispose clears pending timers', async () => {
    const fake = new FakeAutoUpdater()
    const { service } = await makeService(fake)
    service.start()
    service.dispose()
    await vi.advanceTimersByTimeAsync(100_000)
    expect(fake.checkForUpdatesSpy).not.toHaveBeenCalled()
  })
})
