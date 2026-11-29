import { spawnSync } from 'node:child_process'
import { mkdir, rm } from 'node:fs/promises'
import { join } from 'node:path'

const targets = [
  ['darwin', 'arm64'],
  ['darwin', 'amd64'],
  ['linux', 'arm64'],
  ['linux', 'amd64'],
]
const outDir = join('dist', 'bin')
await rm(outDir, { recursive: true, force: true })
await mkdir(outDir, { recursive: true })

for (const [goos, goarch] of targets) {
  const output = join(outDir, `v-${goos}-${goarch}`)
  const result = spawnSync('go', ['build', '-trimpath', '-ldflags=-s -w', '-o', output, '.'], {
    stdio: 'inherit',
    env: { ...process.env, GOOS: goos, GOARCH: goarch, CGO_ENABLED: '0' },
  })
  if (result.status !== 0) {
    process.exit(result.status ?? 1)
  }
}
