import test from 'node:test'
import assert from 'node:assert/strict'
import { preset, projectFields, readProject, rolloutSeconds, suggestedSlots, withWebsitePort } from '../src/projectForm.ts'

test('rollout timers accept custom durations without truncating partial values', () => {
  for (const s of ['1', '90', '3600']) assert.equal(rolloutSeconds(s, '等待时间'), Number(s))
  for (const s of ['', '0', '-3', '3601', '30s', '0.5', '1e2']) {
    assert.throws(() => rolloutSeconds(s, '等待时间'), /等待时间/)
  }
})

test('both website presets check pages, not just open sockets', () => {
  assert.deepEqual(preset('rollout'), { mode: 'guard', htype: 'http', up: true })
  assert.deepEqual(preset('web'), { mode: 'guard', htype: 'http', up: false })
  assert.deepEqual(preset('plain'), { mode: 'guard', htype: '', up: false })
  assert.deepEqual(preset('watch'), { mode: 'watch', htype: '', up: false })
})

test('suggests two distinct internal ports even at the upper boundary', () => {
  assert.deepEqual(suggestedSlots(8080), ['8081', '8082'])
  assert.deepEqual(suggestedSlots(65535), ['65533', '65534'])
  assert.deepEqual(suggestedSlots(0), ['', ''])
})

test('port shortcuts keep unrelated settings and never duplicate or overwrite them', () => {
  const args = ['--config', 'D:\\my site\\site.toml']
  const env = { LOG_DIR: '/var/log/example' }
  const cli = withWebsitePort('arg', args, env)
  assert.deepEqual(cli.args, [...args, '--port={{port}}'])
  assert.deepEqual(withWebsitePort('env', cli.args, cli.env), cli)
  assert.deepEqual(withWebsitePort('env', args, env), { args, env: { ...env, PORT: '{{port}}' } })
  assert.equal(args.length, 2)
  assert.equal(env.PORT, undefined)
  const custom = { APP_PORT: '{{port}}' }
  assert.deepEqual(withWebsitePort('custom', args, custom), { args, env: custom })
  assert.throws(() => withWebsitePort('', [], {}), /请选择|选择网站/)
  assert.throws(() => withWebsitePort('arg', ['--port=3000'], {}), /固定端口/)
  assert.throws(() => withWebsitePort('env', [], { Port: '3000' }), /固定端口/)
})

const legacy = {
  id: 'demo', name: 'Demo', mode: 'guard', exe: '/opt/app', workdir: '/opt',
  args: ['--port={{port}}', '--placeholder', ''], args_if_saved: ['--extra', ' '], env: { A: 'line 1\nline 2  ', B: 'hello  ' },
  port: 8080, auto_start: false, wait_for: null,
  health: { type: 'tcp', addr: '', path: '', status: 0, body: '', interval: 10, timeout: 3 },
  stop: { method: 'signal', file: '', timeout: 30 }, logs: { files: null, discard: false },
  update: { enabled: true, slots: [8081, 8082], public: false, block: null, keep: 3, start_timeout: 60, drain_timeout: 30 },
}

test('editing one project setting preserves legacy launch values and inactive settings', () => {
  const f = projectFields(legacy)
  f.name = 'Renamed'
  const renamed = readProject(f, legacy)
  assert.deepEqual(renamed, { ...legacy, name: 'Renamed' })
  f.drain_timeout = '120'
  assert.deepEqual(readProject(f, renamed), { ...renamed, update: { ...legacy.update, drain_timeout: 120 } })
  f.args = '--port={{port}}\n--debug'
  const edited = readProject(f, renamed)
  assert.deepEqual(edited.args, ['--port={{port}}', '--debug'])
  assert.deepEqual(edited.env, legacy.env)

  const plain = { ...legacy, args: null, env: null, update: { ...legacy.update, enabled: false, slots: null, keep: 0 } }
  const fields = { ...projectFields(plain), auto_start: true, keep: 'invalid', slot1: '8083x', hstatus: '200x' }
  assert.deepEqual(readProject(fields, plain), { ...plain, auto_start: true })
})

test('leaves a legacy HTTP check intact and validates a new or edited status', () => {
  const site = { ...legacy, health: { ...legacy.health, type: 'http', status: 600, path: '/ready  ' } }
  const f = { ...projectFields(site), name: 'Updated', drain_timeout: '120' }
  assert.deepEqual(readProject(f, site).health, site.health)
  assert.deepEqual(readProject({ ...f, hpath: '/ok' }, site).health, { ...site.health, path: '/ok' })
  assert.deepEqual(readProject({ ...f, hstatus: '200' }, site).health, { ...site.health, status: 200 })
  assert.throws(() => readProject({ ...f, hstatus: '601' }, site), /状态码/)
  assert.throws(() => readProject(f), /状态码/)
})

test('enabling a website shortcut preserves nulls and multiline values on the next edit', () => {
  const plain = { ...legacy, args: null, update: { ...legacy.update, enabled: false } }
  const p = readProject({ ...projectFields(plain), up: true }, plain)
  const saved = { ...p, ...withWebsitePort('env', p.args, p.env) }
  assert.equal(saved.args, null)
  assert.deepEqual(saved.env, { ...legacy.env, PORT: '{{port}}' })
  const f = { ...projectFields(saved), name: 'Second edit' }
  assert.deepEqual(readProject(f, saved), { ...saved, name: f.name })
  assert.deepEqual(withWebsitePort('arg', null, null), { args: ['--port={{port}}'], env: null })
})

test('rejects partial numbers and preserves blank defaults for optional settings', () => {
  const f = { ...projectFields(), ...preset('rollout'), port: '8080' }
  for (const [field, input] of Object.entries({
    port: '80x', slot1: '8083x', slot2: '65536', keep: '1.5', hinterval: '1e2', htimeout: '2s', stop_timeout: '-3', hstatus: '200x',
  })) assert.throws(() => readProject({ ...f, [field]: input }), /请填写|状态码/)
  const p = readProject({ ...f, slot1: ' ', keep: '', hinterval: '', stop_timeout: '' })
  assert.deepEqual(p.update.slots, [8081, 8082])
  assert.equal(p.health.status, 200)
  assert.equal(p.update.keep, 0)
  assert.equal(p.health.interval, 0)
  assert.equal(p.stop.timeout, 0)
  assert.throws(() => readProject({ ...f, env: 'A=ok\ninvalid-content' }), { message: '环境变量第 2 行应写成 名称=值。' })
})
