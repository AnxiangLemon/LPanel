import type { PortConflict, Preflight, View } from './api'

const pausedConflict = (v: View) => v.mode === 'guard' && v.phase === 'failed' && !!v.port_conflict && !v.retry_at

// The legacy updates flag selects smooth switching. Both strategies use releases.
export function supportsReleases(v?: View) {
  return v?.mode === 'guard' || v?.mode === 'manual'
}

// A retry timer or a start waiting on dependencies has no PID to stop yet.
export function projectControls(v: View, canChange = false) {
  const managed = v.mode !== 'watch' && v.phase !== 'unknown'
  const idle = !v.waiting_child && !v.task && !v.pid && ['stopped', 'backoff', 'failed'].includes(v.phase)
  const running = managed && !v.task && !!v.pid && v.phase === 'running'
  const canEscalate = managed && v.phase === 'stopping' && !!v.task?.can_kill && !!v.pid && !!v.started
  const updating = v.update?.status === 'running'
  const launching = !updating && (v.phase === 'starting' || v.phase === 'waiting')
  const retrying = managed && ((idle && !!v.retry_at) || (launching && !v.pid && !!v.task?.retry))
  const draining = v.old_overdue || v.slots?.some(s => s.state === 'drain')
  let stop = ''
  if (running) stop = v.overdue ? '再次停止' : '停止'
  else if (managed && v.waiting_child && !updating) stop = '停止'
  else if (retrying) stop = '停止重试'
  else if (managed && launching) stop = '取消启动'
  else if (managed && idle && v.mode === 'guard' && v.phase === 'failed') stop = pausedConflict(v) ? '标为已停止' : '停止'
  return {
    retrying,
    start: managed && idle ? (v.phase === 'stopped' ? '启动' : '立即重试') : '',
    stop,
    restart: running && !v.overdue,
    kill: running || canEscalate,
    cancel: managed && !launching && v.phase !== 'resolving' && !!v.task?.cancel,
    edit: canChange,
    remove: canChange && v.phase !== 'unknown' && !draining && (v.mode === 'watch' || idle || retrying),
  }
}

export function stopConfirmation(v: View) {
  const label = projectControls(v).stop
  if (v.waiting_child) return { label, mark: false, text: '取消自动启动。确认子进程正在监听项目端口后，会通知它退出。不会结束其他程序。' }
  if (pausedConflict(v)) {
    return { label, mark: true, text: '自动重试已暂停。将清除失败提示，把项目标为已停止。占用端口的进程不受影响。' }
  }
  const text = v.pid
    ? '会先通知程序正常退出，超时也不会自动强制结束。'
    : '会取消启动和自动重试。如果项目在确认期间启动，也会通知它退出。不会结束占用端口的其他程序。'
  return { label, mark: false, text: text + '\n项目将保持停止，直到你手动启动。' }
}

// A guard retry is allowed to finish while its "stop retrying" dialog is
// open. A confirmation for a particular running instance is more specific.
export function stillConfirmed(action: 'restart' | 'remove' | 'stop', v: View, latest?: View, canChange = false) {
  if (!latest || v.id !== latest.id || v.name !== latest.name || v.mode !== latest.mode ||
    v.port !== latest.port || v.updates !== latest.updates) return false
  const controls = projectControls(latest, canChange)
  if (action === 'remove') return controls.remove
  if (v.pid && (latest.pid !== v.pid || latest.started !== v.started)) return false
  if (action === 'restart') return controls.restart
  if (pausedConflict(v)) return pausedConflict(latest)
  return !!controls.stop
}

// /kill and /kill-old only address instances managed by this project.
export function killTarget(v: View, old = false) {
  if (v.mode === 'watch' || v.phase === 'unknown') return
  if (old ? !v.old_overdue : !projectControls(v).kill) return
  const p = old ? v.slots?.find(s => s.state === 'drain') : v
  if (p?.pid) return { pid: p.pid, started: p.started }
}

export function killMessage(v: View, pid: number, old = false) {
  const risk = `将立即结束进程 ${pid} 和它启动的子进程，未保存的数据可能丢失。`
  if (old) return risk
  const rollback = v.phase === 'stopping' && v.task?.can_kill && v.update?.status === 'running'
  return risk + (rollback ? '\n新版退出后，面板会继续自动回退，恢复更新前的状态。' : '\n结束后不会自动重启。')
}

// Recheck the project after the preflight request and again after confirmation.
export function sameDeployment(v: View, selected: View) {
  return supportsReleases(v) && v.mode === selected.mode && v.updates === selected.updates && v.health_type === selected.health_type &&
    v.id === selected.id && v.pid === selected.pid && v.started === selected.started &&
    v.phase === selected.phase && v.retry_at === selected.retry_at && v.release === selected.release && v.releases_rev === selected.releases_rev &&
    v.port === selected.port && !!v.pending === !!selected.pending && !!v.exe_sync === !!selected.exe_sync
}

export function deployMessage(v: View, back: boolean, check: Preflight) {
  const resources = [check.summary, ...(check.warnings || []).map(w => '• ' + w)].filter(Boolean).join('\n')
  let text: string
  if (!v.pid) {
    text = v.retry_at
      ? '项目正在等待重试，会直接用这个版本启动。启动或检查失败时，面板会自动回退并尝试启动原版本。'
      : '项目没有运行，会直接用这个版本启动。启动或检查失败时恢复原版本选择，保持停止。'
  } else {
    text = v.updates
      ? '目标版本通过检查后才开始接收新请求。切换后如果复核失败，面板会自动回退。\n耗时过长的请求和 WebSocket 连接可能中断。'
      : '先停止当前版本，再启动目标版本，服务会短暂中断。启动或检查失败时，面板会自动回退并尝试重新启动原版本。'
  }
  const extra = back ? '\n回退会启动旧版本，不会撤销数据库或共享配置的变更。' : ''
  const copy = v.updates && v.exe_sync ? '\n成功后会把主程序同步到原路径，保留原配置和依赖文件。' : ''
  return [resources, text + extra + copy].filter(Boolean).join('\n\n')
}

// The release or its process can change while fetching the path or confirming it.
export function canSyncCurrent(v: View, canChange = false, selected: View = v) {
  const sync = v.exe_sync
  if (!canChange || !sync?.can_sync || sync.status === 'syncing' || (sync.status === 'failed' && !sync.manual)) return false
  if (!v.updates || !v.routed || !v.release || !v.pid || !v.started || v.phase !== 'running') return false
  return v.id === selected.id && v.release === selected.release && v.label === selected.label &&
    v.pid === selected.pid && v.started === selected.started && sync.status === selected.exe_sync?.status &&
    !!sync.manual === !!selected.exe_sync?.manual
}

type PortTarget = Required<Pick<PortConflict, 'port' | 'pid' | 'exe' | 'token'>>

// Only a structured, server-identified conflict can be resolved. Never
// extract a target from the error message or from a user-provided PID.
export function portResolution(v: View, canChange = false): { blocked?: string; target?: PortTarget } {
  if (!canChange) return { blocked: '查看完整路径和结束占用进程需要项目变更权限，请在服务器本机操作。' }
  const c = v.conflict
  if (c?.blocked) return { blocked: c.blocked }
  if (!v.port_conflict || !['guard', 'manual'].includes(v.mode) || v.task || v.pid || v.waiting_child ||
      !['backoff', 'failed'].includes(v.phase)) return { blocked: '当前项目状态不允许结束占用进程。' }
  if (!c?.exe || !/^(?:[a-z]:[\\/]|\\\\|\/).+/i.test(c.exe)) {
    return { blocked: '无法确认占用进程的完整路径，请在服务器上核对或修改项目端口。' }
  }
  if (!Number.isInteger(c.port) || c.port < 1 || c.port > 65535 || !c.pid || c.pid < 1 ||
      !Number.isInteger(c.pid) || !c.token?.trim()) return { blocked: '无法核实占用进程，请重新检查端口。' }
  return { target: { port: c.port, pid: c.pid, exe: c.exe, token: c.token } }
}

export function portConfirmation(name: string, target: PortTarget) {
  return {
    title: `结束占用并启动 ${name}？`,
    text: `端口 ${target.port} · PID ${target.pid}\n${target.exe}\n\n此进程可能属于其他服务。确认后会立即强制结束该进程，未保存的数据可能丢失。端口释放后将自动启动 ${name}。`,
  }
}

// A countdown may finish while the dialog is open. Allow a paused retry
// only if the same project and listener are still eligible.
export function samePortTarget(v: View, target: PortTarget, latest: View | undefined, canChange = false) {
  if (!latest || latest.id !== v.id || latest.port !== v.port) return false
  const current = portResolution(latest, canChange).target
  return !!current && current.port === target.port && current.pid === target.pid &&
    current.exe === target.exe && current.token === target.token
}
