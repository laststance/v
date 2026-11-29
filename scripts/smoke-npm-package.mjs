import { spawnSync } from 'node:child_process'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

function statusOrFailure(result) {
  if (result.status === 0) return 0
  process.stderr.write(result.stderr)
  return result.status ?? 1
}

function packMetadata(stdout) {
  const packed = JSON.parse(stdout)
  return Array.isArray(packed) ? packed[0] : Object.values(packed)[0]
}

function helpWorks(help) {
  return help.status === 0 && help.stdout.includes('side-by-side shells') && help.stdout.includes('Split the focused pane')
}

async function smoke(dir) {
  const pack = spawnSync('npm', ['pack', '--pack-destination', dir, '--json'], { encoding: 'utf8' })
  const packStatus = statusOrFailure(pack)
  if (packStatus !== 0) return packStatus
  const tarball = join(dir, packMetadata(pack.stdout).filename)
  const untarStatus = statusOrFailure(spawnSync('tar', ['-xzf', tarball, '-C', dir], { encoding: 'utf8' }))
  if (untarStatus !== 0) return untarStatus
  const help = spawnSync(process.execPath, [join(dir, 'package', 'bin', 'v.js'), '--help'], { encoding: 'utf8' })
  if (!helpWorks(help)) {
    process.stderr.write(help.stderr)
    console.error(`installed launcher smoke failed with status ${help.status}: ${help.stdout}`)
    return 1
  }
  console.log('installed npm launcher prints v help')
  return 0
}

const dir = await mkdtemp(join(tmpdir(), 'v-npm-smoke-'))
try {
  process.exitCode = await smoke(dir)
} finally {
  await rm(dir, { recursive: true, force: true })
}
