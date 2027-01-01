import test from 'node:test'
import assert from 'node:assert/strict'
import { canSyncCurrent, deployMessage, killMessage, killTarget, portConfirmation, portResolution, projectControls, sameDeployment, samePortTarget, stillConfirmed, stopConfirmation, supportsReleases } from '../src/projectControls.ts'
import { needsAttention, projectProblem, status } from '../src/fmt.ts'

const retry = { mode: 'guard', phase: 'backoff', failures: 5, retry_at: 13000, reason: '端口 9337 已被其他程序占用，进程号 9792', health: {} }
const running = { mode: 'guard', phase: 'running', pid: 42, started: 1000, health: {} }

test('manual and guarded projects can deploy with either strategy, watch-only projects cannot', () => {
  assert.equal(supportsReleases(undefined), false)
  for (const mode of ['manual', 'guard', 'watch']) {
    for (const updates of [undefined, false, true]) {
      const v = { ...running, mode, updates }
      assert.equal(supportsReleases(v), mode !== 'watch')
      assert.equal(sameDeployment(v, v), mode !== 'watch')
      assert.equal(sameDeployment({ ...v, updates: !updates }, v), false)
      assert.equal(sameDeployment({ ...v, mode: 'watch' }, v), false)
    }
  }
})

test('a deployment check and its confirmation apply to the same project and process only', () => {
  const v = { ...running, id: 'site', updates: true, release: 'r1', releases_rev: 2 }
  assert.equal(sameDeployment({ ...v, cpu: 15 }, v), true)
  for (const change of [
    { id: 'other' }, { mode: 'manual' }, { updates: false }, { health_type: 'tcp' }, { release: 'r2' }, { releases_rev: 3 }, { pid: 43 },
    { started: 2000 }, { phase: 'stopping' }, { port: 9090 }, { retry_at: 13000 }, { pending: true }, { exe_sync: { status: 'pending' } },
  ]) assert.equal(sameDeployment({ ...v, ...change }, v), false, JSON.stringify(change))
  const stopped = { ...v, phase: 'stopped', pid: undefined, started: undefined }
  assert.equal(sameDeployment(stopped, stopped), true)
  assert.equal(sameDeployment(v, stopped), false)
})

test('deployment message keeps switch and rollback details alongside preflight results', () => {
  const empty = { summary: '', warnings: null }
  assert.match(deployMessage({}, false, empty), /没有运行.*启动.*失败.*停止/)
  assert.match(deployMessage(retry, false, empty), /等待重试.*失败.*启动原版本/)
  const check = { summary: 'CPU 80%', warnings: ['内存偏低', '磁盘偏低'] }
  const msg = deployMessage({ ...running, updates: true, exe_sync: {} }, true, check)
  assert.match(msg, /CPU 80%\n• 内存偏低\n• 磁盘偏低\n\n/)
  assert.match(msg, /WebSocket/)
  assert.match(msg, /数据库/)
  assert.match(msg, /主程序同步/)
  const restart = deployMessage({ ...running, updates: false }, true, check)
  assert.match(restart, /CPU 80%/)
  assert.match(restart, /短暂中断.*失败.*自动回退/)
  assert.match(restart, /数据库/)
  assert.doesNotMatch(restart, /WebSocket|流量|同步/)
})

test('manual sync requires permission and the exact serving version and process confirmed', () => {
  const v = { ...running, id: 'site', updates: true, routed: true, release: 'r1', label: 'v1', exe_sync: { status: 'pending', can_sync: true } }
  assert.equal(canSyncCurrent(v, true), true)
  assert.equal(canSyncCurrent({ ...v, exe_sync: { status: 'synced', can_sync: true } }, true), true)
  assert.equal(canSyncCurrent(v, false, v), false)
  for (const change of [
    { id: 'other' }, { release: 'r2' }, { label: 'v2' }, { pid: 51 }, { started: 2000 }, { pid: undefined },
    { phase: 'stopping' }, { updates: false }, { routed: false }, { exe_sync: undefined }, { exe_sync: { status: 'pending' } },
    { exe_sync: { status: 'syncing', can_sync: true } }, { exe_sync: { status: 'failed', can_sync: true } },
  ]) assert.equal(canSyncCurrent({ ...v, ...change }, true, v), false, JSON.stringify(change))
})

test('manual sync retries require a live confirmation and do not accept automatic or legacy failures', () => {
  const sync = { status: 'failed', manual: true, can_sync: true }
  const v = { ...running, id: 'site', updates: true, routed: true, release: 'r1', exe_sync: sync }
  assert.equal(canSyncCurrent(v, true), true)
  assert.equal(canSyncCurrent(v, false), false)
  for (const change of [
    { exe_sync: { status: 'failed', can_sync: true } }, { exe_sync: { ...sync, manual: false } },
    { exe_sync: { ...sync, can_sync: false } }, { exe_sync: { ...sync, status: 'syncing' } },
    { phase: 'stopped' }, { routed: false }, { pid: undefined },
  ]) assert.equal(canSyncCurrent({ ...v, ...change }, true), false, JSON.stringify(change))
  for (const change of [{ pid: 43 }, { started: 2000 }, { release: 'r2' }, { exe_sync: { ...sync, status: 'synced' } }]) {
    assert.equal(canSyncCurrent({ ...v, ...change }, true, v), false)
  }
})

test('confirmation follows a retry but never transfers to a new running instance or changed project', () => {
  assert.equal(stillConfirmed('stop', retry, running), true)
  assert.equal(stillConfirmed('stop', running, { ...running, pid: 43 }), false)
  assert.equal(stillConfirmed('restart', running, { ...running, started: 2000 }), false)
  assert.equal(stillConfirmed('restart', running, { ...running, name: 'other' }), false)
  assert.equal(stillConfirmed('restart', running, { ...running }), true)
  assert.equal(stillConfirmed('remove', retry, { ...retry, port: 80 }, true), false)
  assert.equal(stillConfirmed('remove', retry, retry), false)
  assert.equal(stillConfirmed('remove', retry, retry, true), true)
  assert.equal(stillConfirmed('remove', retry, undefined, true), false)
})
const conflict = {
  ...retry, id: 'demo', name: '示例项目', port: 9337, port_conflict: true,
  conflict: { port: 9337, pid: 9792, exe: 'C:\\Program Files\\A  B\\worker.exe', token: 'test-instance' },
}

test('both fast and slow retries allow stop, immediate retry and authorized project changes', () => {
  for (const phase of ['backoff', 'failed']) {
    const v = { ...retry, phase }
    assert.deepEqual(projectControls(v, true), {
      retrying: true, start: '立即重试', stop: '停止重试', restart: false, kill: false, cancel: false, edit: true, remove: true,
    })
    const remote = projectControls(v, false)
    assert.equal(remote.stop, '停止重试')
    assert.equal(stopConfirmation(v).mark, false)
    assert.equal(remote.edit, false)
    assert.equal(remote.remove, false)
    assert.equal(status(v).text, '等待重试')
    assert.match(projectProblem(v, 1000), /12 秒后重试/)
    assert.equal(killTarget(v), undefined)
  }
})

test('an automatic retry can still be stopped, edited or removed once its timer fires', () => {
  for (const phase of ['starting', 'waiting']) {
    const v = { ...retry, phase, retry_at: undefined, task: { name: '自动重启', retry: true, cancel: true } }
    const controls = projectControls(v, true)
    assert.equal(needsAttention(v), true)
    assert.equal(controls.retrying, true)
    assert.equal(controls.stop, '停止重试')
    assert.equal(controls.start, '')
    assert.equal(controls.cancel, false)
    assert.equal(controls.edit, true)
    assert.equal(controls.remove, true)
    assert.equal(projectControls(v).remove, false)
    assert.equal(projectControls({ ...v, pid: 42 }, true).remove, false)
    assert.equal(projectControls({ ...v, slots: [{ state: 'drain' }] }, true).remove, false)
  }
})

test('an unconfirmed child allows stop and edit but no duplicate launch or orphaning', () => {
  const v = { ...retry, waiting_child: true }
  const controls = projectControls(v, true)
  assert.equal(status(v).text, '等待子进程')
  assert.equal(controls.stop, '停止')
  assert.equal(controls.edit, true)
  assert.equal(controls.start, '')
  assert.equal(controls.remove, false)
  assert.equal(killTarget(v), undefined)
})

test('paused port conflicts give recovery instructions without a countdown or a kill target', () => {
  const v = { ...retry, phase: 'failed', failures: 3, retry_at: undefined, port_conflict: true }
  assert.equal(status(v).text, '端口占用')
  assert.equal(needsAttention(v), true)
  assert.match(projectProblem(v, 1000), /9792。已暂停自动重试。.*手动重试/)
  assert.equal(killTarget(v), undefined)
  assert.equal(projectControls(v, true).remove, true)
  assert.equal(projectControls(v).start, '立即重试')
  const prompt = stopConfirmation(v)
  assert.equal(prompt.label, '标为已停止')
  assert.equal(prompt.mark, true)
  assert.match(prompt.text, /占用端口的进程不受影响/)
  assert.equal(stopConfirmation(running).mark, false)
  const manual = { ...v, mode: 'manual' }
  assert.doesNotMatch(projectProblem(manual, 1000), /自动重试/)
  assert.equal(projectControls(manual).stop, '')
})

test('port resolution identifies the external process separately and discloses the risk before starting', () => {
  const { target } = portResolution(conflict, true)
  assert.deepEqual(target, conflict.conflict)
  assert.equal(killTarget(conflict), undefined)
  const { title, text } = portConfirmation(conflict.name, target)
  assert.match(title, /示例项目/)
  assert.match(text, /端口 9337 · PID 9792/)
  assert.ok(text.includes(target.exe))
  assert.match(text, /其他服务.*立即强制结束.*未保存的数据可能丢失.*自动启动 示例项目/)
  assert.ok(!text.includes(target.token))
  const manual = { ...conflict, phase: 'failed', mode: 'manual', retry_at: undefined, conflict: { ...target, exe: '/opt/app/worker' } }
  assert.deepEqual(portResolution(manual, true).target, manual.conflict)
})

test('no resolution from a diagnostic, missing identity, blocked target, or restricted session', () => {
  assert.match(portResolution(conflict, false).blocked, /权限/)
  assert.equal(portResolution({ ...conflict, conflict: undefined }, true).target, undefined)
  for (const field of [{ pid: undefined }, { port: 0 }, { exe: undefined }, { exe: 'worker.exe' }, { token: '' }, { blocked: '由其他项目管理' }]) {
    const v = { ...conflict, conflict: { ...conflict.conflict, ...field } }
    const result = portResolution(v, true)
    assert.equal(result.target, undefined)
    assert.ok(result.blocked)
    if (field.blocked) assert.equal(result.blocked, field.blocked)
  }
})

test('the same conflict can pause during confirmation but cannot change owner, state or permissions', () => {
  const { target } = portResolution(conflict, true)
  const paused = { ...conflict, phase: 'failed', retry_at: undefined }
  assert.equal(samePortTarget(conflict, target, paused, true), true)
  assert.equal(samePortTarget(conflict, target, paused, false), false)
  assert.equal(samePortTarget(conflict, target, undefined, true), false)
  for (const change of [
    { mode: 'watch' }, { id: 'another' }, { port: 9338 }, { pid: 12 }, { task: {} }, { waiting_child: true },
    { phase: 'starting' }, { phase: 'stopped' }, { port_conflict: false },
  ]) assert.equal(samePortTarget(conflict, target, { ...paused, ...change }, true), false)
  for (const change of [{ port: 9338 }, { pid: 9793 }, { exe: '/other/worker' }, { token: 'new' }, { blocked: '不可结束' }]) {
    assert.equal(samePortTarget(conflict, target, { ...paused, conflict: { ...target, ...change } }, true), false)
  }
})

test('resolving a port keeps the project visible but excludes concurrent process actions', () => {
  const v = { ...conflict, phase: 'resolving', task: { name: '结束端口占用' } }
  assert.equal(status(v).text, '正在释放端口')
  assert.equal(needsAttention(v), true)
  assert.equal(portResolution(v, true).target, undefined)
  assert.deepEqual(projectControls(v, true), {
    retrying: false, start: '', stop: '', restart: false, kill: false, cancel: false, edit: true, remove: false,
  })
})

test('starting and dependency waits use stop instead of cancelling a rollout or starting again', () => {
  for (const phase of ['starting', 'waiting']) {
    const controls = projectControls({ mode: 'guard', phase, task: { cancel: phase === 'waiting' } }, true)
    assert.equal(controls.stop, '取消启动')
    assert.equal(controls.start, '')
    assert.equal(controls.cancel, false)
    assert.equal(controls.kill, false)
  }
  const updating = { ...running, task: { name: '更新到 v2', cancel: true } }
  assert.equal(projectControls(updating).cancel, true)
  assert.equal(projectControls(updating).stop, '')
  assert.equal(killTarget(updating), undefined)
  const restart = { ...updating, phase: 'starting', update: { status: 'running' }, task: { name: '回退到 v1', cancel: false } }
  assert.equal(status(restart).text, '正在更新')
  assert.equal(projectControls(restart).stop, '')
  assert.equal(projectControls({ ...restart, waiting_child: true }).stop, '')
  assert.equal(projectControls(restart).cancel, false)
  assert.equal(projectControls({ ...restart, task: { ...restart.task, cancel: true } }).cancel, true)
})

test('running instances can stop or restart, and failed stops keep the cause and force action', () => {
  assert.equal(projectControls(running).stop, '停止')
  assert.equal(projectControls(running).restart, true)
  assert.equal(projectControls(running, true).remove, false)
  assert.deepEqual(killTarget(running), { pid: 42, started: 1000 })
  const overdue = { ...running, overdue: true, reason: '写入停止文件失败' }
  assert.equal(status(overdue).text, '未能停止')
  assert.match(projectProblem(overdue, 2000), /写入停止文件失败.*强制结束/)
  assert.equal(projectControls(overdue).restart, false)
  assert.equal(projectControls(overdue).kill, true)
})

test('only an explicitly interruptible stop can escalate against its confirmed instance', () => {
  const v = { ...running, phase: 'stopping', task: { name: '停止', can_kill: true } }
  assert.deepEqual(killTarget(v), { pid: 42, started: 1000 })
  assert.equal(projectControls(v).stop, '')
  assert.equal(projectControls(v).restart, false)
  for (const task of [{ name: '停止' }, { name: '重启' }, { name: '强制结束', can_kill: false }]) {
    assert.equal(killTarget({ ...v, task }), undefined)
  }
  for (const change of [{ mode: 'watch' }, { phase: 'unknown' }, { phase: 'starting' }, { pid: undefined }, { started: undefined }]) {
    assert.equal(killTarget({ ...v, ...change }), undefined)
  }
})

test('ending a failed candidate continues rollback and preserves the data loss warning', () => {
  const v = { ...running, phase: 'stopping', task: { name: '更新到 v2', can_kill: true },
    update: { status: 'running', message: '新版仍在运行，退出后将自动回退' } }
  assert.equal(needsAttention(v), true)
  assert.equal(status(v).text, '正在停止')
  assert.equal(projectProblem(v, 1000), v.update.message)
  assert.equal(projectControls(v).kill, true)
  const text = killMessage(v, killTarget(v).pid)
  assert.match(text, /42.*数据可能丢失。\n.*继续自动回退/)
  assert.doesNotMatch(text, /不会自动重启/)
  assert.match(killMessage({ ...v, update: undefined }, 42), /不会自动重启/)
  assert.doesNotMatch(killMessage(v, 41, true), /回退|重启/)
})

test('watch-only, uncertain and unconfirmed stopping projects cannot be started, stopped or killed', () => {
  for (const v of [{ ...running, mode: 'watch', phase: 'online' }, { ...running, phase: 'unknown' }, { ...running, phase: 'stopping' }]) {
    const controls = projectControls(v, true)
    assert.equal(controls.start, '')
    assert.equal(controls.stop, '')
    assert.equal(controls.restart, false)
    assert.equal(killTarget(v), undefined)
    assert.equal(controls.remove, v.mode === 'watch')
  }
})

test('an overdue outgoing version targets only the draining instance, including older snapshots', () => {
  const v = { ...running, old_overdue: true, slots: [{ state: 'live', pid: 42 }, { state: 'drain', pid: 11, started: 50 }] }
  assert.deepEqual(killTarget(v, true), { pid: 11, started: 50 })
  delete v.slots[1].started
  assert.deepEqual(killTarget(v, true), { pid: 11, started: undefined })
  v.slots.pop()
  assert.equal(killTarget(v, true), undefined)
})
