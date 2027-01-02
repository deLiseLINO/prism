#!/usr/bin/env node
// Runs the provider-setup build for this machine.
const { spawnSync } = require('node:child_process')
const { existsSync } = require('node:fs')
const { join } = require('node:path')

const file = `${process.platform}-${process.arch}${process.platform === 'win32' ? '.exe' : ''}`
const bin = join(__dirname, 'bin', file)
if (!existsSync(bin)) {
  console.error(`${process.platform} ${process.arch} is not supported`)
  process.exit(1)
}
const run = spawnSync(bin, process.argv.slice(2), { stdio: 'inherit' })
if (run.error) console.error(run.error.message)
process.exit(run.status ?? 1)
