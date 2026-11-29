import { spawnSync } from 'node:child_process'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

async function smoke(dir) {
  const pack = spawnSync('npm', ['pack', '--pack-destination', dir, '--json'], { encoding: 'utf8' })
  if (pack.status !== 0) {
    process.stderr.write(pack.stderr)
    return pack.status ?? 1
  }
  const packed = JSON.parse(pack.stdout)
  const metadata = Array.isArray(packed) ? packed[0] : Object.values(packed)[0]
  const tarball = join(dir, metadata.filename)
  const untar = spawnSync('tar', ['-xzf', tarball, '-C', dir], { encoding: 'utf8' })
  if (untar.status !== 0) {
    process.stderr.write(untar.stderr)
    return untar.status ?? 1
  }
  const help = spawnSync(process.execPath, [join(dir, 'package', 'bin', 'v.js'), '--help'], { encoding: 'utf8' })
  if (help.status !== 0 || !help.stdout.includes('side-by-side shells') || !help.stdout.includes('Split the focused pane')) {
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
