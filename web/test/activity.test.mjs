import test from 'node:test'
import assert from 'node:assert/strict'
import { searchEntries, useActivityList } from '../src/activity.ts'

test('search combines literal terms across project, user, action, detail and source', () => {
  const names = new Map([['web', '网站 Demo']])
  const entries = [
    { project: 'web', user: 'admin', ip: '127.0.0.1', action: '启动', detail: '占用 9320 [service.exe]', ok: false },
    { project: 'deleted', user: 'system', action: '自动重启', ok: true },
    { user: 'admin', action: '登录', ok: true },
  ]
  assert.deepEqual(searchEntries(entries, ' DEMO\t启动 ADMIN 127.0 ９３２０ [service.exe] 失败', names), [entries[0]])
  assert.deepEqual(searchEntries(entries, 'deleted 成功', names), [entries[1]])
  assert.deepEqual(searchEntries(entries, '登录 成功', names), [entries[2]])
  assert.deepEqual(searchEntries(entries, 'admin 自动重启', names), [])
  assert.deepEqual(searchEntries(entries, '  ', names), entries)
})

test('slow results and errors cannot override a newer selection or its loading state', async () => {
  const pending = []
  const list = useActivityList(() => new Promise((resolve, reject) => pending.push({ resolve, reject })))
  const a = list.load('a')
  const b = list.load('b')
  const latest = list.load('a')
  pending[1].reject(new Error('old failure'))
  await b
  assert.equal(list.loading.value, true)
  assert.equal(list.error.value, '')
  pending[2].resolve(['current'])
  await latest
  pending[0].resolve(['old'])
  await a
  assert.deepEqual(list.rows.value, ['current'])
  assert.equal(list.loading.value, false)
})

test('refresh keeps results on failure, switching projects removes them, retry clears the error', async () => {
  let broken = false
  const list = useActivityList(async id => {
    if (broken) throw new Error('无法连接面板')
    return [id]
  })
  await list.load('x')
  broken = true
  await list.load('x')
  assert.equal(list.error.value, '无法连接面板')
  assert.deepEqual(list.rows.value, ['x'])
  const changed = list.load('y')
  assert.deepEqual(list.rows.value, [])
  assert.equal(list.error.value, '')
  await changed
  assert.equal(list.error.value, '无法连接面板')
  broken = false
  await list.load('y')
  assert.deepEqual(list.rows.value, ['y'])
  assert.equal(list.error.value, '')
})
