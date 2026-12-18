import test from 'node:test'
import assert from 'node:assert/strict'
import { platformName } from '../src/fmt.ts'

test('shows platform names without guessing unknown architectures', () => {
  assert.equal(platformName('windows/amd64'), 'Windows x64')
  assert.equal(platformName('linux/arm64'), 'Linux ARM64')
  assert.equal(platformName('linux/script'), 'Linux 脚本')
  assert.equal(platformName('linux/other'), 'linux/other')
})
