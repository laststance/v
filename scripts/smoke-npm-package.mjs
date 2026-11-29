import { spawnSync } from 'node:child_process'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

const dir = await mkdtemp(join(tmpdir(), 'v-npm-smoke-'))
try {
  const pack = spawnSync('npm', ['pack', '--pack-destination', dir, '--json'], { encoding: 'utf8' })
  if (pack.status !== 0) {
    process.stderr.write(pack.stderr)
    process.exit(pack.status ?? 1)
  }
  const packed = JSON.parse(pack.stdout)
  const metadata = Array.isArray(packed) ? packed[0] : Object.values(packed)[0]
  const tarball = join(dir, metadata.filename)
  const untar = spawnSync('tar', ['-xzf', tarball, '-C', dir], { encoding: 'utf8' })
  if (untar.status !== 0) {
    process.stderr.write(untar.stderr)
    process.exit(untar.status ?? 1)
  }
  const help = spawnSync(process.execPath, [join(dir, 'package', 'bin', 'v.js'), '--help'], { encoding: 'utf8' })
  if (help.status !== 0 || !help.stdout.includes('side-by-side shells') || !help.stdout.includes('Split the focused pane')) {
    process.stderr.write(help.stderr)
    console.error(`installed launcher smoke failed with status ${help.status}: ${help.stdout}`)
    process.exit(1)
  }
  console.log('installed npm launcher prints v help')
} finally {
  await rm(dir, { recursive: true, force: true })
}
