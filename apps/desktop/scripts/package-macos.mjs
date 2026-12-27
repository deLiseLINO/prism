// Signs and packs the macOS apps on Linux: electron-builder's own macOS signing
// and DMG code need a Mac, and GitHub's Mac runners can take many minutes to get.
//
// usage: node package-macos.mjs VERSION SIGNING_PEM
//
// Expects `electron-builder --mac dir --arm64 --x64` output in release/, and
// rcodesign, hfsplus, dmg, mkfs.hfsplus and zip on PATH. SIGNING_PEM holds the
// private key and the certificate.

import { execFile } from 'node:child_process'
import { createReadStream } from 'node:fs'
import { access, cp, mkdir, mkdtemp, open, readFile, readdir, rm, stat, symlink, truncate, writeFile } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'
import { parse, stringify } from 'yaml'

const [version, signingPem] = process.argv.slice(2)
if (!version || !signingPem) throw new Error('usage: node package-macos.mjs VERSION SIGNING_PEM')

const require = createRequire(import.meta.url)
const builderDir = path.dirname(require.resolve('app-builder-lib/package.json'))
const { buildBlockMap } = require(path.join(builderDir, 'out/targets/blockmap/blockmap.js'))
// The entitlements electron-builder gives every executable by default.
const entitlements = path.join(builderDir, 'templates/entitlements.mac.plist')
const releaseDir = fileURLToPath(new URL('../release/', import.meta.url))

const { publish: [publishConfig] } = parse(await readFile(new URL('../electron-builder.yml', import.meta.url), 'utf8'))
// electron-builder writes this file only for its own dmg and zip targets.
// Without it the installed app never finds another update.
const appUpdateConfig = stringify({ ...publishConfig, updaterCacheDirName: '@prismdesktop-updater' })

const run = (command, args, options) => promisify(execFile)(command, args, { maxBuffer: 1 << 28, ...options })

const MACH_O_64 = 0xfeedfacf
const MACH_O_FAT = 0xcafebabe
const MH_EXECUTE = 2

async function machOKind(file) {
  const handle = await open(file)
  try {
    const { buffer, bytesRead } = await handle.read(Buffer.alloc(16), 0, 16, 0)
    if (bytesRead < 16) return undefined
    if (buffer.readUInt32BE(0) === MACH_O_FAT) return 'library'
    if (buffer.readUInt32LE(0) !== MACH_O_64) return undefined
    return buffer.readUInt32LE(12) === MH_EXECUTE ? 'executable' : 'library'
  } finally {
    await handle.close()
  }
}

async function sign(app) {
  // rcodesign applies these settings only to the paths they name, so list every
  // binary; otherwise the helpers lose the hardened runtime and entitlements.
  const args = ['sign', '--pem-file', signingPem]
  for (const entry of await readdir(app, { recursive: true, withFileTypes: true })) {
    if (!entry.isFile()) continue
    const file = path.join(entry.parentPath, entry.name)
    const kind = await machOKind(file)
    if (!kind) continue
    const main = file === path.join(app, 'Contents/MacOS/Prism')
    const scope = main ? '' : `${path.relative(app, file)}:`
    args.push('--code-signature-flags', `${scope}runtime`)
    if (kind === 'executable') args.push('--entitlements-xml-file', `${scope}${entitlements}`)
  }
  await run('rcodesign', [...args, app])
}

async function packDmg(app, output) {
  const work = await mkdtemp(path.join(tmpdir(), 'prism-dmg-'))
  try {
    const root = path.join(work, 'root')
    const image = path.join(work, 'raw.img')
    await mkdir(root)
    await cp(app, path.join(root, 'Prism.app'), { recursive: true, verbatimSymlinks: true })
    await symlink('/Applications', path.join(root, 'Applications'))
    const used = Number((await run('du', ['-sm', root])).stdout.split('\t')[0])
    await writeFile(image, '')
    await truncate(image, Math.ceil(used * 1.1 + 20) * 1024 * 1024)
    await run('mkfs.hfsplus', ['-v', 'Prism', image])
    await run('hfsplus', ['--symlinks', 'clone_link', image, 'addall', root])
    await rm(output, { force: true })
    await run('dmg', ['dmg', image, output])
  } finally {
    await rm(work, { recursive: true, force: true })
  }
}

async function packZip(app, output) {
  // Not electron-builder's zip target: on Linux it follows symlinks, which
  // breaks the frameworks inside the app.
  await rm(output, { force: true })
  await run('zip', ['-qry', output, path.basename(app)], { cwd: path.dirname(app) })
  await buildBlockMap(output, 'gzip', `${output}.blockmap`)
  const hash = createHash('sha512')
  for await (const chunk of createReadStream(output)) hash.update(chunk)
  return { url: path.basename(output), sha512: hash.digest('base64'), size: (await stat(output)).size }
}

async function pack(arch, directory) {
  const app = path.join(releaseDir, directory, 'Prism.app')
  await access(path.join(app, 'Contents/Frameworks/window-material.node'))
  await writeFile(path.join(app, 'Contents/Resources/app-update.yml'), appUpdateConfig)
  await sign(app)
  const base = path.join(releaseDir, `Prism-${version}-${arch}`)
  const [file] = await Promise.all([packZip(app, `${base}.zip`), packDmg(app, `${base}.dmg`)])
  return file
}

const files = await Promise.all([pack('arm64', 'mac-arm64'), pack('x64', 'mac')])
await writeFile(path.join(releaseDir, 'latest-mac.yml'), stringify({
  version,
  files,
  path: files[0].url,
  sha512: files[0].sha512,
  releaseDate: new Date().toISOString(),
}))
