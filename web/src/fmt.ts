import type { View } from './api'

export function bytes(n: number | null | undefined, digits = 1): string {
  if (n == null) return '—'
  const u = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++ }
  return (i === 0 ? n : n.toFixed(n >= 100 ? 0 : digits)) + ' ' + u[i]
}

export function pct(n: number | null | undefined): string {
  return n == null ? '—' : (n < 10 ? n.toFixed(1) : Math.round(n)) + '%'
}

export function span(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000))
  if (s < 60) return s + ' 秒'
  const m = Math.floor(s / 60)
  if (m < 60) return m + ' 分钟'
  const h = Math.floor(m / 60)
  if (h < 24) return `${h} 小时 ${m % 60} 分`
  return `${Math.floor(h / 24)} 天 ${h % 24} 小时`
}

export function since(t: number | undefined, now: number): string {
  return t ? span(now - t) : '—'
}

export function until(t: number | undefined, now: number): string {
  if (!t) return ''
  const d = t - now
  return d <= 1000 ? '马上' : span(d) + '后'
}

export function time(t: string | number | undefined, full = false): string {
  if (!t) return '—'
  const d = new Date(t)
  const p = (n: number) => String(n).padStart(2, '0')
  const day = `${p(d.getMonth() + 1)}-${p(d.getDate())}`
  const clock = `${p(d.getHours())}:${p(d.getMinutes())}`
  return full ? `${d.getFullYear()}-${day} ${clock}:${p(d.getSeconds())}` : `${day} ${clock}`
}

type Tone = 'ok' | 'bad' | 'warn' | 'off'

// status is what the badge shows. Health failures only mark a project.
export function status(v: View): { text: string; tone: Tone; busy?: boolean } {
  if (v.update?.status === 'running' && v.update.message) {
    return { text: v.phase === 'stopping' ? '正在停止' : '正在回退', tone: 'warn', busy: true }
  }
  if (v.waiting_child) return { text: '等待子进程', tone: 'warn', busy: true }
  if (v.overdue) return { text: '未能停止', tone: 'bad' }
  if (v.update?.status === 'running' || v.task?.name.startsWith('更新')) return { text: '正在更新', tone: 'warn', busy: true }
  switch (v.phase) {
    case 'running':
      if (v.health.status === 'bad') return { text: '检查未通过', tone: 'warn' }
      return { text: '运行中', tone: 'ok' }
    case 'online': return v.health.status === 'bad' ? { text: '检查未通过', tone: 'warn' } : { text: '在线', tone: 'ok' }
    case 'offline': return { text: '离线', tone: 'bad' }
    case 'starting': return { text: v.task?.retry ? '正在重试' : '启动中', tone: 'warn', busy: true }
    case 'waiting': return { text: '等待依赖', tone: 'warn', busy: true }
    case 'stopping': return { text: '正在停止', tone: 'warn', busy: true }
    case 'resolving': return { text: '正在释放端口', tone: 'warn', busy: true }
    case 'backoff': return { text: '等待重试', tone: 'bad' }
    case 'failed': return { text: v.retry_at ? '等待重试' : v.port_conflict ? '端口占用' : '启动失败', tone: 'bad' }
    case 'unknown': return { text: '待确认', tone: 'warn' }
    default: return { text: '已停止', tone: 'off' }
  }
}

export function projectProblem(v: View, now: number): string {
  if (v.update?.status === 'running' && v.update.message) return v.update.message
  if (v.phase === 'resolving') return '正在等待占用进程退出，端口释放后将自动启动项目。'
  if (v.waiting_child) return '启动器已退出，正在确认子进程是否监听项目端口，最多等待 10 秒。'
  if (v.overdue) return `${v.reason || '程序仍在运行'}。可以再次停止，或强制结束。`
  if (v.phase === 'unknown') return v.reason || '无法确认项目进程，请检查面板的运行权限。'
  if (v.old_overdue) return '有一个版本没有按时退出，请到“更新”页处理。'
  if (v.phase === 'backoff' || v.phase === 'failed') {
    const reason = v.reason || '启动失败'
    if (v.retry_at) return `${reason}。${until(v.retry_at, now)}重试${v.failures ? `（第 ${v.failures} 次失败）` : ''}`
    if (v.port_conflict) return `${reason}。${v.mode === 'guard' ? '已暂停自动重试。' : ''}${v.conflict ? '' : '请释放端口或修改端口后手动重试。'}`
    return reason
  }
  if (v.phase === 'starting' && v.task?.retry) return v.reason || '正在尝试重新启动项目。'
  if (v.phase === 'waiting' || v.phase === 'offline') return v.reason || ''
  if (v.health.status === 'bad') return '健康检查未通过：' + (v.health.message || '')
  return ''
}

export function needsAttention(v: View): boolean {
  if (v.update?.status === 'running' && v.task?.can_kill) return true
  return status(v).tone === 'bad' || v.phase === 'unknown' || v.phase === 'resolving' || !!v.task?.retry || !!v.old_overdue || v.health.status === 'bad'
}

export const modeName: Record<View['mode'], string> = { guard: '守护', manual: '手动', watch: '只看不动' }
export const modeTone: Record<View['mode'], string> = { guard: 'gold', manual: 'blue', watch: '' }

export function platformName(platform: string) {
  const [os, arch] = platform.split('/')
  const systems: Record<string, string> = { windows: 'Windows', linux: 'Linux' }
  const cpus: Record<string, string> = { amd64: 'x64', '386': 'x86', arm64: 'ARM64', arm: 'ARM', script: '脚本' }
  return systems[os] && cpus[arch] ? `${systems[os]} ${cpus[arch]}` : platform
}

const levelRe = /\b(error|err|fatal|panic|warning|warn|info|debug|trace)\b|错误|警告/i

export function level(line: string): string {
  const m = levelRe.exec(line.slice(0, 200))
  if (!m) return ''
  const w = m[0].toLowerCase()
  if (['error', 'err', 'fatal', 'panic', '错误'].includes(w)) return 'error'
  if (['warning', 'warn', '警告'].includes(w)) return 'warn'
  if (w === 'debug' || w === 'trace') return 'debug'
  return 'info'
}
