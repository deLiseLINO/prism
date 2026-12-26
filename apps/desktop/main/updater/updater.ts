import type { AppUpdater, CancellationToken } from 'electron-updater'
import type { Unsubscribe, UpdaterStatus } from '@prism/contracts'
import { DEFAULT_UPDATE_POLICY, initialModel, statusOf, step, type UpdateEffect, type UpdateEvent, type UpdatePolicy } from './machine'

export interface UpdaterOptions {
  readonly currentVersion: string
  readonly policy?: UpdatePolicy
}

export interface UpdaterDependencies {
  readonly autoUpdater: AppUpdater | null
  readonly quitApp: () => void
  readonly canInstall?: () => boolean
  readonly log: (line: string) => void
}

const QUIT_AND_INSTALL_ERROR = 'prism: no downloaded update to install'

export class UpdaterService {
  private model = initialModel('0.0.0')
  private readonly listeners = new Set<(status: UpdaterStatus) => void>()
  private timer: NodeJS.Timeout | null = null
  private readonly autoUpdater: AppUpdater | null
  private quit: () => void
  private readonly canInstall?: () => boolean
  private readonly log: (line: string) => void
  private readonly policy: UpdatePolicy
  private followingRc: boolean
  private waitingForFlags: boolean
  private checkDue = false
  private running = false
  private recheck = false
  private download?: CancellationToken

  constructor(
    private readonly options: UpdaterOptions,
    deps: UpdaterDependencies,
  ) {
    this.autoUpdater = deps.autoUpdater
    this.quit = deps.quitApp
    this.canInstall = deps.canInstall
    this.log = deps.log
    this.model = initialModel(options.currentVersion)
    this.policy = options.policy ?? DEFAULT_UPDATE_POLICY
    this.followingRc = /-rc\.[0-9]+$/.test(this.options.currentVersion)
    this.waitingForFlags = this.followingRc
    if (deps.autoUpdater !== null) {
      deps.autoUpdater.autoDownload = true
      deps.autoUpdater.autoInstallOnAppQuit = false
      this.applyChannel(deps.autoUpdater, this.followingRc)
      this.wireEmitter(deps.autoUpdater)
    }
  }

  setRcChannel(on: boolean): void {
    if (this.autoUpdater === null) return
    this.waitingForFlags = false
    if (this.followingRc === on) {
      if (this.checkDue) this.dispatch({ type: 'check-due' })
      return
    }
    this.followingRc = on
    this.applyChannel(this.autoUpdater, on)
    this.dispatch({ type: 'channel-changed' })
  }

  private applyChannel(autoUpdater: AppUpdater, requestRc: boolean): void {
    const fromVersion = this.options.currentVersion.match(/-(beta|rc)\.[0-9]+$/)?.[1]
    const channel = requestRc ? 'rc' : fromVersion === 'beta' ? 'beta' : undefined
    if (channel === undefined) {
      autoUpdater.channel = 'latest'
      autoUpdater.allowPrerelease = false
      autoUpdater.allowDowngrade = fromVersion === 'rc'
      return
    }
    autoUpdater.channel = channel
    autoUpdater.allowPrerelease = true
    autoUpdater.allowDowngrade = requestRc && fromVersion !== 'rc'
  }

  get status(): UpdaterStatus {
    return statusOf(this.model)
  }

  get pendingInstall(): boolean {
    return this.model.state === 'installing'
  }

  subscribe(listener: (status: UpdaterStatus) => void): Unsubscribe {
    this.listeners.add(listener)
    return () => {
      this.listeners.delete(listener)
    }
  }

  start(): void {
    if (this.autoUpdater === null) {
      this.dispatch({ type: 'disable' })
      return
    }
    this.armTimer(this.policy.initialCheckDelayMs)
  }

  async check(): Promise<void> {
    if (this.autoUpdater === null) return
    if (this.waitingForFlags) {
      this.checkDue = true
      return
    }
    this.dispatch({ type: 'check-request' })
  }

  install(): void {
    if (this.model.state !== 'downloaded') {
      throw new Error(QUIT_AND_INSTALL_ERROR)
    }
    if (this.canInstall && !this.canInstall()) throw new Error('prism: update directory is not writable')
    this.dispatch({ type: 'install-request' })
  }

  performInstall(): void {
    if (this.autoUpdater === null) return
    if (this.canInstall && !this.canInstall()) {
      const error = 'prism: update directory is not writable'
      this.log(`install failed: ${error}`)
      this.dispatch({ type: 'install-failure', error })
      return
    }
    try {
      this.autoUpdater.quitAndInstall(false, true)
    } catch (error) {
      this.log(`install failed: ${String(error)}`)
      this.dispatch({ type: 'install-failure', error: String(error) })
    }
  }

  dispose(): void {
    this.clearTimer()
    this.recheck = false
    this.checkDue = false
    this.listeners.clear()
  }

  private dispatch(event: UpdateEvent): void {
    const before = this.model
    const result = step(this.model, event, { ...this.policy, pollIntervalMs: this.followingRc ? this.policy.rcPollIntervalMs : this.policy.pollIntervalMs })
    this.model = result.model
    this.interpret(result.effect)
    if (this.model !== before) this.emit()
  }

  private interpret(effect: UpdateEffect): void {
    switch (effect.kind) {
      case 'none':
        return
      case 'begin-check':
        void this.beginCheck()
        return
      case 'schedule-check':
        this.armTimer(effect.delayMs)
        return
      case 'quit-for-install':
        this.quit()
        return
    }
  }

  private async beginCheck(): Promise<void> {
    if (this.autoUpdater === null) return
    this.clearTimer()
    this.checkDue = false
    // Concurrent calls share the same check and download in electron-updater.
    // Ignore the previous channel's events until both promises settle.
    if (this.running) {
      this.recheck = true
      this.download?.cancel()
      return
    }
    this.running = true
    try {
      const result = await this.autoUpdater.checkForUpdates()
      if (result === null && !this.recheck) this.dispatch({ type: 'disable' })
      if (result?.downloadPromise) {
        this.download = result.cancellationToken
        if (this.recheck) this.download?.cancel()
        await result.downloadPromise
      }
    } catch (error) {
      if (!this.recheck && this.model.state !== 'error') this.fail(error)
    } finally {
      this.download = undefined
      this.running = false
      if (this.recheck) {
        this.recheck = false
        void this.beginCheck()
      }
    }
  }

  private armTimer(delayMs: number): void {
    this.clearTimer()
    this.timer = setTimeout(() => {
      this.timer = null
      if (this.waitingForFlags) this.checkDue = true
      else this.dispatch({ type: 'check-due' })
    }, delayMs)
  }

  private clearTimer(): void {
    if (this.timer !== null) clearTimeout(this.timer)
    this.timer = null
  }

  private wireEmitter(autoUpdater: AppUpdater): void {
    autoUpdater.on('update-available', (info: { version?: string }) => {
      if (this.recheck || typeof info?.version !== 'string') return
      this.dispatch({ type: 'update-available', version: info.version })
      this.dispatch({ type: 'download-started' })
    })
    autoUpdater.on('update-not-available', () => {
      if (!this.recheck) this.dispatch({ type: 'no-update' })
    })
    autoUpdater.on('download-progress', (progress: { percent?: number }) => {
      if (!this.recheck && typeof progress?.percent === 'number') this.dispatch({ type: 'download-progress', percent: progress.percent })
    })
    autoUpdater.on('update-downloaded', (info: { version?: string }) => {
      if (this.recheck) return
      const version = info?.version ?? this.model.availableVersion
      if (version !== null) this.dispatch({ type: 'download-complete', version })
    })
    autoUpdater.on('error', (error: Error) => {
      if (!this.recheck) this.fail(error)
    })
  }

  private fail(error: unknown): void {
    if (this.model.state === 'installing') {
      this.log(`install failed: ${String(error)}`)
      this.dispatch({ type: 'install-failure', error: String(error) })
      return
    }
    const stage = this.model.state === 'downloading' || this.model.state === 'available' ? 'download' : 'check'
    this.log(`${stage} failed (version ${this.options.currentVersion}, channel ${this.autoUpdater?.channel}): ${String(error)}`)
    this.dispatch(
      stage === 'download'
        ? { type: 'download-failure', error: String(error) }
        : { type: 'check-failure', error: String(error) },
    )
  }

  private emit(): void {
    const status = this.status
    for (const listener of [...this.listeners]) listener(status)
  }
}
