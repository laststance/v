#!/usr/bin/env node

import { spawn } from 'node:child_process'
import { existsSync, realpathSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const binaryNames = new Map([
  ['darwin-arm64', 'v-darwin-arm64'],
  ['darwin-x64', 'v-darwin-amd64'],
  ['linux-arm64', 'v-linux-arm64'],
  ['linux-x64', 'v-linux-amd64'],
])

/**
 * Resolve the bundled binary name for a platform/architecture pair.
 *
 * @param platform - Node.js process.platform value.
 * @param arch - Node.js process.arch value.
 * @returns The binary file name, or null when the pair is unsupported.
 */
export function binaryNameFor(platform, arch) {
  return binaryNames.get(`${platform}-${arch}`) ?? null
}

/**
 * Run the bundled v binary with the user's terminal attached.
 *
 * @param argv - Arguments after `node bin/v.js`, normally process.argv.
 * @returns Exit code the parent process should use.
 */
export async function run(argv = process.argv) {
  const binaryName = binaryNameFor(process.platform, process.arch)
  if (binaryName === null) {
    console.error(`v does not support ${process.platform}/${process.arch}; supported targets are macOS and Linux on x64 or arm64`)
    return 1
  }
  const here = dirname(fileURLToPath(import.meta.url))
  const binary = join(here, '..', 'dist', 'bin', binaryName)
  if (!existsSync(binary)) {
    console.error(`v is missing its bundled binary: ${binary}`)
    return 1
  }
  return new Promise((resolve) => {
    const child = spawn(binary, argv.slice(2), { stdio: 'inherit' })
    const forwarders = new Map(
      ['SIGTERM', 'SIGINT', 'SIGHUP'].map((signal) => [signal, () => child.kill(signal)]),
    )
    const removeForwarders = () => {
      for (const [signal, forwarder] of forwarders) process.off(signal, forwarder)
    }
    for (const [signal, forwarder] of forwarders) process.on(signal, forwarder)
    child.on('error', (error) => {
      removeForwarders()
      console.error(`v could not start: ${error.message}`)
      resolve(1)
    })
    child.on('exit', (code) => {
      removeForwarders()
      resolve(code ?? 1)
    })
  })
}

const invokedAsScript = process.argv[1] !== undefined && realpathSync(process.argv[1]) === fileURLToPath(import.meta.url)
if (invokedAsScript) {
  process.exitCode = await run()
}
