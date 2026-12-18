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
  if (v.overdue) return { text: '停止超时', tone: 'bad' }
  if (v.task && v.task.name.startsWith('更新')) return { text: '正在更新', tone: 'warn', busy: true }
  switch (v.phase) {
    case 'running':
      if (v.health.status === 'bad') return { text: '检查未通过', tone: 'warn' }
      return { text: '运行中', tone: 'ok' }
    case 'online': return v.health.status === 'bad' ? { text: '检查未通过', tone: 'warn' } : { text: '在线', tone: 'ok' }
    case 'offline': return { text: '离线', tone: 'bad' }
    case 'starting': return { text: '启动中', tone: 'warn', busy: true }
    case 'waiting': return { text: '等待依赖', tone: 'warn', busy: true }
    case 'stopping': return { text: '正在停止', tone: 'warn', busy: true }
    case 'backoff': return { text: '等待重试', tone: 'bad' }
    case 'failed': return { text: '启动失败', tone: 'bad' }
    case 'unknown': return { text: '待确认', tone: 'warn' }
    default: return { text: '已停止', tone: 'off' }
  }
}

export function needsAttention(v: View): boolean {
  return status(v).tone === 'bad' || v.phase === 'unknown' || !!v.old_overdue || v.health.status === 'bad'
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
