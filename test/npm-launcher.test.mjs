import assert from 'node:assert/strict'
import test from 'node:test'

import { binaryNameFor } from '../bin/v.js'

test('selects the bundled macOS arm64 binary', () => {
  // Arrange / Act / Assert
  assert.equal(binaryNameFor('darwin', 'arm64'), 'v-darwin-arm64')
})

test('selects the bundled Linux x64 binary', () => {
  // Arrange / Act / Assert
  assert.equal(binaryNameFor('linux', 'x64'), 'v-linux-amd64')
})

test('rejects an unsupported platform pair', () => {
  // Arrange / Act / Assert
  assert.equal(binaryNameFor('win32', 'x64'), null)
})
