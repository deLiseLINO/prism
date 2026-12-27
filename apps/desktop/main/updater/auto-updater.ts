import type { AppUpdater } from 'electron-updater'
import { REPO_URL } from '../report'

/** Loads electron-updater only when updates are possible: it reads app paths on first use. */
export function createAutoUpdater(): AppUpdater {
  const { autoUpdater } = require('electron-updater') as typeof import('electron-updater')
  const { NewestReleaseProvider } = require('./newest-release-provider') as typeof import('./newest-release-provider')
  const [, owner, repo] = new URL(REPO_URL).pathname.split('/')
  autoUpdater.setFeedURL({ provider: 'custom', updateProvider: NewestReleaseProvider, owner, repo })
  return autoUpdater
}
