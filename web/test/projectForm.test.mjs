import test from 'node:test'
import assert from 'node:assert/strict'
import { errorField, projectFields, projectForSave, readProject, rolloutSeconds, shouldConfirmExeSync, suggestedSlots, withWebsitePort } from '../src/projectForm.ts'

test('rollout timers accept custom durations without truncating partial values', () => {
  for (const s of ['1', '90', '3600']) assert.equal(rolloutSeconds(s, '等待时间'), Number(s))
  for (const s of ['', '0', '-3', '3601', '30s', '0.5', '1e2']) {
    assert.throws(() => rolloutSeconds(s, '等待时间'), /等待时间/)
  }
})

test('managed programs use restart updates by default, with or without a website', () => {
  const f = { ...projectFields(), name: 'demo', exe: '/opt/demo' }
  const p = projectForSave(f)
  assert.equal(p.mode, 'guard')
  assert.equal(p.port, 0)
  assert.equal(p.health.type, '')
  assert.deepEqual(p.update, { enabled: false, public: false, block: null, slots: null, keep: 3, start_timeout: 60, drain_timeout: 0 })
  for (const htype of ['http', 'tcp']) {
    const site = projectForSave({ ...f, mode: 'manual', htype, port: '8080', args: '--port=8080', env: 'PORT=8080' })
    assert.deepEqual(site.update, p.update)
    assert.equal(site.health.type, htype)
    assert.deepEqual(site.args, ['--port=8080'])
    assert.deepEqual(site.env, { PORT: '8080' })
    assert.deepEqual(projectForSave(projectFields(site), site), site)
  }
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
  assert.throws(() => withWebsitePort('', [], {}), /选择程序/)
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

test('Linux identity is optional, requires a user for a group, and is dropped in watch mode', () => {
  const original = { ...legacy, linux: { user: 'app', group: '1002' } }
  const f = projectFields(original)
  assert.deepEqual(projectForSave(f, original), original)
  assert.deepEqual(projectForSave({ ...f, user: ' 1001 ', group: '' }, original).linux, { user: '1001' })
  assert.deepEqual(projectForSave({ ...f, user: '', group: '' }, original), legacy)
  assert.throws(() => projectForSave({ ...f, user: ' ' }, original), e => errorField(e) === 'f-user')
  assert.equal(errorField(new Error('Linux 运行组无效')), 'f-group')
  assert.equal('linux' in projectForSave({ ...f, mode: 'watch', user: '' }, original), false)
  const windows = { ...legacy, exe: 'C:\\site\\app.exe', workdir: 'C:\\site' }
  assert.deepEqual(projectForSave(projectFields(windows), windows), windows)
})

test('required release files survive edits and can be removed without changing other settings', () => {
  const f = { ...projectFields(legacy), required_files: ' static/app.js \n\nlib/app data.dat\n' }
  const p = projectForSave(f, legacy)
  assert.deepEqual(p.update.required_files, ['static/app.js', 'lib/app data.dat'])
  const fields = projectFields(p)
  assert.equal(fields.required_files, 'static/app.js\nlib/app data.dat')
  assert.deepEqual(projectForSave(fields, p), p)
  assert.deepEqual(projectForSave({ ...fields, required_files: '' }, p), legacy)
  assert.equal(errorField(new Error('必需文件请填写版本目录内的相对路径')), 'f-required')
})

test('syncing the active program is opt-in, confirms a new target and stops outside rollout mode', () => {
  const f = projectFields(legacy)
  assert.equal(f.sync_exe, false)
  assert.equal(shouldConfirmExeSync(legacy, legacy), false)
  const enabled = projectForSave({ ...f, sync_exe: true }, legacy)
  assert.equal(enabled.update.sync_exe, true)
  assert.equal(shouldConfirmExeSync(enabled), true)
  assert.equal(shouldConfirmExeSync(enabled, legacy), true)
  assert.equal(shouldConfirmExeSync({ ...enabled, exe: '/opt/other/app' }, enabled), true)
  assert.equal(shouldConfirmExeSync({ ...enabled, name: 'Renamed' }, enabled), false)
  const saved = projectFields(enabled)
  assert.equal(saved.sync_exe, true)
  assert.deepEqual(projectForSave(saved, enabled), enabled)
  for (const changes of [{ sync_exe: false }, { up: false }, { mode: 'watch' }]) {
    const off = projectForSave({ ...saved, ...changes }, enabled)
    assert.equal(off.update.sync_exe, false)
    assert.equal(shouldConfirmExeSync(off, enabled), false)
    assert.equal(projectFields(off).sync_exe, false)
  }
})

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
  const fields = { ...projectFields(plain), auto_start: true, drain_timeout: 'invalid', slot1: '8083x', hstatus: '200x' }
  assert.deepEqual(readProject(fields, plain), { ...plain, auto_start: true })
})

test('old managed projects keep legacy defaults and can configure restart checks without enabling rollout', () => {
  const p = { ...legacy, mode: 'manual', args: null, update: { ...legacy.update, enabled: false, keep: 0, start_timeout: 0 } }
  const f = projectFields(p)
  assert.equal(f.up, false)
  assert.equal(f.keep, '3')
  assert.equal(f.start_timeout, '60')
  assert.deepEqual(projectForSave(f, p), p)
  const edited = projectForSave({ ...f, keep: '7', start_timeout: '90', required_files: 'static/app.js' }, p)
  assert.deepEqual(edited.update, { ...p.update, keep: 7, start_timeout: 90, required_files: ['static/app.js'] })
  assert.deepEqual(projectForSave({ ...projectFields(edited), required_files: '' }, edited).update, { ...p.update, keep: 7, start_timeout: 90 })
  for (const [changes, field] of [[{ keep: '51' }, 'f-kp'], [{ start_timeout: '0' }, 'f-sto']]) {
    assert.throws(() => projectForSave({ ...f, ...changes }, p), e => errorField(e) === field)
  }
  assert.equal(projectForSave({ ...f, mode: 'watch', keep: 'invalid', start_timeout: 'invalid' }, p).update.enabled, false)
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
  const f = { ...projectFields(), htype: 'http', up: true, port: '8080' }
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

test('save errors identify the input, including nested or paired fields', () => {
  const f = { ...projectFields(), htype: 'http', up: true, name: 'Site', exe: '/app/site', port: '8080', portMethod: 'arg' }
  for (const [changes, field] of [
    [{ name: ' ' }, 'f-name'], [{ exe: ' ' }, 'f-exe'], [{ port: '' }, 'f-port'], [{ port: '1b' }, 'f-port'],
    [{ portMethod: '' }, 'port-arg'], [{ portMethod: 'custom' }, 'f-args'], [{ env: 'PORT=8080' }, 'f-env'],
    [{ args: '--port=80' }, 'f-args'], [{ env: 'A=1\n A=2' }, 'f-env'], [{ env: 'bad' }, 'f-env'],
    [{ hpath: 'ready' }, 'f-hp'], [{ hstatus: '99' }, 'f-hs'], [{ htimeout: '61' }, 'f-htimeout'],
    [{ stop_method: 'file', stop_file: ' ' }, 'f-sf'], [{ stop_timeout: '0' }, 'f-st'],
    [{ keep: '51' }, 'f-kp'], [{ start_timeout: '' }, 'f-sto'], [{ drain_timeout: '' }, 'f-drain'],
    [{ slot1: '8080' }, 'f-s1'], [{ slot1: '8082' }, 'f-s1'], [{ slot2: '8081' }, 'f-s2'],
  ]) {
    assert.throws(() => projectForSave({ ...f, ...changes }), e => errorField(e) === field, JSON.stringify(changes))
  }
  const p = projectForSave(f)
  assert.deepEqual(p.args, ['--port={{port}}'])
  assert.equal(errorField(new Error('端口 8082 已被项目“其他”使用'), p), 'f-s2')
  assert.equal(errorField(new Error('端口 8080 已被项目“其他”使用'), p), 'f-port')
  assert.equal(errorField(new Error('找不到可执行文件：/app/site'), p), 'f-exe')
  assert.equal(errorField(new Error('同步主程序时不能与项目“其他”共用原程序路径'), p), 'f-exe')
  assert.equal(errorField(new Error('启动前等待的地址应为 主机:端口'), p), 'f-wait')
  assert.equal(errorField(new Error('网络错误'), p), '')
})

test('save respects inactive fields, health address overrides and existing launch values', () => {
  const watch = { ...projectFields(), mode: 'watch', name: 'db', env: 'invalid', stop_method: 'file', up: true }
  assert.throws(() => projectForSave(watch), e => errorField(e) === 'f-port')
  const p = projectForSave({ ...watch, haddr: '127.0.0.1:8888', htype: 'tcp' })
  assert.equal(p.update.enabled, false)
  assert.equal(p.port, 0)
  assert.equal(p.env, null)
  assert.deepEqual(projectForSave(projectFields(legacy), legacy), legacy)
  const plain = { ...projectFields(), name: 'demo', exe: '/app/demo', env: 'A=abc=xyz\n__proto__=value' }
  assert.equal(projectForSave(plain).env.A, 'abc=xyz')
  assert.equal(projectForSave(plain).env.__proto__, 'value')
})
