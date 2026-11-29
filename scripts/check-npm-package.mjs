import { spawnSync } from 'node:child_process'

const result = spawnSync('npm', ['pack', '--dry-run', '--json'], { encoding: 'utf8' })
if (result.status !== 0) {
  process.stderr.write(result.stderr)
  process.exit(result.status ?? 1)
}
let packages
try {
  packages = JSON.parse(result.stdout)
} catch (error) {
  console.error(`npm pack did not return JSON: ${error.message}`)
  process.exit(1)
}
const pack = Array.isArray(packages) ? packages[0] : Object.values(packages)[0]
const files = new Set(pack.files.map((file) => file.path))
const required = [
  'bin/v.js',
  'dist/bin/v-darwin-arm64',
  'dist/bin/v-darwin-amd64',
  'dist/bin/v-linux-arm64',
  'dist/bin/v-linux-amd64',
  'package.json',
  'README.md',
]
const missing = required.filter((path) => !files.has(path))
if (missing.length > 0) {
  console.error(`npm package is missing: ${missing.join(', ')}`)
  process.exit(1)
}
console.log(`npm package contains all ${required.length} required files`)
