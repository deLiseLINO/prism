import { build } from 'esbuild'
import { copyFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

// The Go binary embeds this directory, so the page has to be written before
// `go build`.
const rendererDir = fileURLToPath(new URL('./renderer', import.meta.url))
const bundleDir = fileURLToPath(new URL('../../internal/webui/bundle', import.meta.url))

await Promise.all([
  build({
    entryPoints: [path.join(rendererDir, 'src/index.tsx')],
    bundle: true,
    platform: 'browser',
    format: 'esm',
    target: 'es2022',
    jsx: 'automatic',
    outfile: path.join(bundleDir, 'index.js'),
  }),
  copyFile(path.join(rendererDir, 'web.html'), path.join(bundleDir, 'index.html')),
  copyFile(path.join(rendererDir, 'styles.css'), path.join(bundleDir, 'styles.css')),
  copyFile(path.join(rendererDir, 'theme-boot.js'), path.join(bundleDir, 'theme-boot.js')),
])
