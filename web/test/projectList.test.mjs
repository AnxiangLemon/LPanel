import test from 'node:test'
import assert from 'node:assert/strict'
import { findProjects, sortProjects } from '../src/projectList.ts'

const demo = [
  { name: 'Worker 10', id: 'test', pid: 77, port: 8080, cpu: 0, mem: 42, label: '秋季版', started: 123 },
  { name: '订单服务', id: 'orders', port: 0, conflict: { port: 9037, pid: 223, exe: 'C:\\Private\\Gateway.exe', token: 'opaque' } },
  { name: 'worker 2', id: 'worker', pid: 152, cpu: 3, mem: 15, started: 456, slots: [{ port: 4416, pid: 785 }] },
]

test('project search normalizes case and full-width text, including actual ports and PIDs', () => {
  for (const [input, i] of [['  ＷＯＲＫＥＲ  秋季  ', 0], ['pid 77', 0], [':8080', 0], ['orders', 1],
    ['订单 9037', 1], ['：９０３７', 1], ['223', 1], ['gateway.EXE', 1], ['4416 PID 785', 2]]) {
    assert.deepEqual(findProjects(demo, input), [demo[i]], input)
  }
  for (const input of ['opaque', 'private', 'no match', ':0']) assert.deepEqual(findProjects(demo, input), [])
  assert.deepEqual(findProjects(demo, '  '), demo)
})

test('project ordering handles missing measurements, zero CPU and numeric names without mutating the feed', () => {
  const order = sort => sortProjects(demo, sort, v => !!v.conflict).map(v => v.id)
  assert.deepEqual(order('attention'), ['orders', 'test', 'worker'])
  assert.deepEqual(order('cpu'), ['worker', 'test', 'orders'])
  assert.deepEqual(order('mem'), ['test', 'worker', 'orders'])
  assert.deepEqual(order('uptime'), ['test', 'worker', 'orders'])
  assert.deepEqual(order('recent'), ['worker', 'test', 'orders'])
  assert.deepEqual(order('name').filter(id => id !== 'orders'), ['worker', 'test'])
  assert.deepEqual(demo.map(v => v.id), ['test', 'orders', 'worker'])
})
