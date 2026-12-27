import type { CustomPublishOptions, GithubOptions } from 'builder-util-runtime'
import type { AppUpdater } from 'electron-updater'
import { GitHubProvider } from 'electron-updater/out/providers/GitHubProvider'
import { gt } from 'semver'

type RuntimeOptions = ConstructorParameters<typeof GitHubProvider>[2]
type Release = Awaited<ReturnType<GitHubProvider['getLatestVersion']>>

/**
 * On the rc channel electron-updater reads only -rc.N releases, so an RC build
 * never sees the stable release that follows it. This provider offers whichever
 * of the two is newer. Other channels keep the library's behavior.
 */
export class NewestReleaseProvider extends GitHubProvider {
  private readonly stable: GitHubProvider

  constructor(options: CustomPublishOptions, private readonly appUpdater: AppUpdater, runtimeOptions: RuntimeOptions) {
    const github: GithubOptions = { ...options, provider: 'github' }
    super(github, appUpdater, runtimeOptions)
    const stableUpdater = Object.create(appUpdater, { channel: { value: 'latest' }, allowPrerelease: { value: false } }) as AppUpdater
    this.stable = new GitHubProvider(github, stableUpdater, runtimeOptions)
  }

  override setRequestHeaders(value: Parameters<GitHubProvider['setRequestHeaders']>[0]): void {
    super.setRequestHeaders(value)
    this.stable.setRequestHeaders(value)
  }

  override async getLatestVersion(): Promise<Release> {
    if (this.appUpdater.channel !== 'rc') return super.getLatestVersion()
    // Either kind of release may not exist yet, so one failed lookup is not an error.
    const [rc, stable] = await Promise.allSettled([super.getLatestVersion(), this.stable.getLatestVersion()])
    if (rc.status === 'rejected') {
      if (stable.status === 'rejected') throw rc.reason
      return stable.value
    }
    return stable.status === 'fulfilled' && gt(stable.value.version, rc.value.version) ? stable.value : rc.value
  }
}
