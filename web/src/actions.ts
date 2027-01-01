import { reactive } from 'vue'
import { call, post, type View } from './api'
import { killMessage, killTarget, portConfirmation, portResolution, projectControls, samePortTarget, stillConfirmed, stopConfirmation } from './projectControls'
import { act, confirm, draftForRemoval, offline, route, say, session, snap } from './state'

const path = (v: View) => `projects/${encodeURIComponent(v.id)}`
const sending = reactive(new Set<string>())
export const pending = (v: View) => sending.has(v.id)

function valid(action: 'stop' | 'remove' | 'restart', v: View) {
  const latest = snap.value?.projects.find(p => p.id === v.id)
  if (stillConfirmed(action, v, latest, session.value?.can_change)) return true
  say('项目状态已发生变化，请重新核对后再操作。', true)
  return false
}

async function send(v: View, request: () => Promise<unknown>, message: string, link = true) {
  if (pending(v)) return false
  if (offline.value) {
    say('面板连接已断开，请重连后再操作。', true)
    return false
  }
  sending.add(v.id)
  try {
    const ok = await act(request)
    if (ok) say(message, false, link && !route.parts.length ? v.id : '')
    return ok
  } finally {
    sending.delete(v.id)
  }
}

export async function start(v: View) {
  await send(v, () => post(path(v) + '/start'), `正在启动 ${v.name}`)
}

export async function stop(v: View) {
  const { label, mark, text } = stopConfirmation(v)
  const title = mark ? `将 ${v.name} 标为已停止？` : `${label} ${v.name}？`
  if (!(await confirm(title, text, label))) return
  if (!valid('stop', v)) return
  await send(v, () => post(path(v) + (mark ? '/clear-failure' : '/stop')), mark ? `${v.name} 已标为停止` : `已请求停止 ${v.name}`)
}

export async function restart(v: View) {
  const text = v.updates
    ? '会先停止再启动，这段时间请求会失败。\n更换版本请使用“更新”页，那里可以先启动新版再切换访问。'
    : '会先停止再启动，服务会短暂中断。更换版本请使用“更新”页。'
  if (!(await confirm(`重启 ${v.name}？`, text, '重启'))) return
  if (!valid('restart', v)) return
  await send(v, () => post(path(v) + '/restart'), `正在重启 ${v.name}`)
}

export async function kill(v: View, old = false) {
  const target = killTarget(v, old)
  if (!target) return say('无法确认要结束的进程，请检查项目状态', true)
  const what = old ? '待退出版本' : v.name
  const text = killMessage(v, target.pid, old)
  if (!(await confirm(`强制结束 ${what}？`, text, '强制结束', true))) return
  const latest = snap.value?.projects.find(p => p.id === v.id)
  const current = latest && killTarget(latest, old)
  if (!latest || !current || current.pid !== target.pid || current.started !== target.started || killMessage(latest, current.pid, old) !== text) {
    return say('项目进程已变更，请重新确认后操作', true)
  }
  await send(v, () => post(path(v) + (old ? '/kill-old' : '/kill'), target.started ? target : undefined), '已强制结束')
}

export async function cancel(v: View) {
  await send(v, () => post(path(v) + '/cancel'), '已请求取消')
}

export async function resolvePort(v: View) {
  if (pending(v) || offline.value) return
  const { target, blocked } = portResolution(v, session.value?.can_change)
  if (!target) return say(blocked || '无法确认占用进程', true)
  const { title, text } = portConfirmation(v.name, target)
  if (!(await confirm(title, text, '确认结束并启动', true))) return
  const latest = snap.value?.projects.find(p => p.id === v.id)
  if (offline.value || !samePortTarget(v, target, latest, session.value?.can_change)) {
    return say('无法确认原占用进程或项目状态已变化，请重新核对。', true)
  }
  await send(v, () => post(path(v) + '/resolve-port', { token: target.token }), `端口 ${target.port} 已释放，已请求启动 ${v.name}`)
}

export async function remove(v: View) {
  const draft = draftForRemoval()
  const text = projectControls(v).retrying ? '同时取消自动重试。' : v.mode === 'watch' ? '不会停止正在运行的程序。' : ''
  const prompt = text + '面板不再管理这个项目。程序文件、日志和已上传的版本都会保留。'
  if (!(await confirm(`移除 ${v.name}？`, draft ? prompt + '\n\n' + draft.text : prompt, '移除', true))) return false
  if (!valid('remove', v)) return false
  const removed = await send(v, () => call('DELETE', path(v)), `已移除 ${v.name}`, false)
  if (removed) draft?.discard()
  return removed
}
