import type { Project } from './api'

// These are form presets only. Loading a saved project never applies one.
export function preset(scene: string) {
  const website = scene === 'web' || scene === 'rollout'
  return { mode: scene === 'watch' ? 'watch' : 'guard', htype: website ? 'http' : '', up: scene === 'rollout' }
}

export function suggestedSlots(port: number) {
  if (!Number.isInteger(port) || port < 1 || port > 65535) return ['', '']
  const first = port > 65533 ? port - 2 : port + 1
  return [String(first), String(first + 1)]
}

export function rolloutSeconds(text: string, title: string) {
  const seconds = Number(text)
  if (!/^\d+$/.test(text.trim()) || seconds < 1 || seconds > 3600) {
    throw new Error(`${title}请填写 1 到 3600 之间的整数，单位为秒。`)
  }
  return seconds
}

export type PortMethod = '' | 'arg' | 'env' | 'custom'

// Add a shortcut only to the submitted copy, never to the user's text.
export function withWebsitePort(method: PortMethod, args: Project['args'], env: Project['env']) {
  if (args?.some(a => a.includes('{{port}}')) || Object.values(env || {}).some(v => v.includes('{{port}}'))) {
    return { args, env }
  }
  if (method !== 'arg' && method !== 'env') {
    throw new Error('请在“程序端口”中选择网站支持的设置方式，或在启动参数、环境变量中填写 {{port}}。')
  }
  if (args?.some(a => /^--?port(?:[=\s]|$)/i.test(a)) || Object.keys(env || {}).some(k => k.toUpperCase() === 'PORT')) {
    throw new Error('启动设置中已有固定端口。请将原端口号换成 {{port}}，避免给程序指定两个端口。')
  }
  return method === 'arg'
    ? { args: [...(args || []), '--port={{port}}'], env }
    : { args, env: { ...env, PORT: '{{port}}' } }
}

const join = (list?: string[] | null) => (list || []).join('\n')
const envText = (env?: Project['env']) => Object.entries(env || {}).map(([k, v]) => `${k}=${v}`).join('\n')

export function projectFields(p?: Project) {
  const h = p?.health, u = p?.update
  return {
    name: p?.name ?? '', mode: p?.mode ?? 'guard', exe: p?.exe ?? '', workdir: p?.workdir ?? '',
    args: join(p?.args), args_if_saved: join(p?.args_if_saved), env: envText(p?.env),
    port: p?.port ? String(p.port) : '', auto_start: p?.auto_start ?? true, wait_for: join(p?.wait_for),
    htype: h?.type ?? '', haddr: h?.addr ?? '', hpath: h?.path || '/', hstatus: String(h?.status || 200),
    hbody: h?.body ?? '', hinterval: String(h?.interval || 10), htimeout: String(h?.timeout || 3),
    stop_method: p?.stop.method || 'signal', stop_file: p?.stop.file ?? '', stop_timeout: String(p?.stop.timeout || 30),
    discard: p?.logs.discard ?? false, files: join(p?.logs.files),
    up: u?.enabled ?? false, portMethod: '' as PortMethod, slot1: String(u?.slots?.[0] || ''), slot2: String(u?.slots?.[1] || ''),
    public: u?.public ?? false, block: join(u?.block), keep: String(u?.keep || 3),
    start_timeout: String(u?.start_timeout || 60), drain_timeout: String(u?.drain_timeout || 30),
  }
}

// A textarea cannot distinguish an empty argument or embedded newline from
// a line break. Reuse the original field until that specific text changes.
function lines(text: string, saved?: string[] | null) {
  if (saved !== undefined && text === join(saved)) return saved
  return text.split('\n').map(x => x.trim()).filter(Boolean)
}

function parseEnv(text: string, saved?: Project['env']) {
  if (saved !== undefined && text === envText(saved)) return saved
  const env: Record<string, string> = {}
  text.split('\n').forEach((raw, n) => {
    if (!raw.trim()) return
    const i = raw.indexOf('=')
    if (i < 1 || !raw.slice(0, i).trim()) throw new Error(`环境变量第 ${n + 1} 行应写成 名称=值。`)
    env[raw.slice(0, i).trim()] = raw.slice(i + 1)
  })
  return env
}

// Zero requests the server default, but only a blank field can choose it.
function integer(text: string, name: string, max?: number) {
  if (!text.trim()) return 0
  const n = Number(text)
  if (!/^\d+$/.test(text.trim()) || !Number.isSafeInteger(n) || n < 1 || (max !== undefined && n > max)) {
    throw new Error(`“${name}”请填写${max ? ` 1 到 ${max} 之间的整数` : '正整数'}。`)
  }
  return n
}

export function readProject(f: ReturnType<typeof projectFields>, saved?: Project): Project {
  const watch = f.mode === 'watch'
  const port = integer(f.port, '端口', 65535)
  const slots = suggestedSlots(port)
  const http = f.htype === 'http'
  const h = saved?.health
  // Older projects may expect a nonstandard HTTP status. Only validate a new setting.
  const changeStatus = http && (h?.type !== 'http' || f.hstatus !== String(h.status || 200))
  const changePath = http && (h?.type !== 'http' || f.hpath !== (h.path || '/'))
  if (changeStatus && f.hstatus.trim() && !/^[1-5]\d\d$/.test(f.hstatus.trim())) {
    throw new Error('网页检查的期望状态码应在 100 到 599 之间，一般填写 200。')
  }
  return {
    id: saved?.id ?? '', name: f.name, mode: f.mode, exe: f.exe, workdir: f.workdir,
    args: lines(f.args, saved?.args), args_if_saved: lines(f.args_if_saved, saved?.args_if_saved),
    env: watch ? null : parseEnv(f.env, saved?.env), port, auto_start: f.auto_start, wait_for: lines(f.wait_for, saved?.wait_for),
    health: {
      type: watch && !saved && !f.htype ? 'tcp' : f.htype, addr: f.haddr,
      path: changePath ? f.hpath.trim() || '/' : h?.path ?? '',
      status: changeStatus ? Number(f.hstatus) : h?.status ?? 0,
      body: http ? f.hbody : h?.body ?? '',
      interval: f.htype ? integer(f.hinterval, '健康检查间隔') : h?.interval ?? 0,
      timeout: f.htype ? integer(f.htimeout, '健康检查超时', 60) : h?.timeout ?? 0,
    },
    stop: watch ? { method: '', file: '', timeout: 0 }
      : { method: f.stop_method, file: f.stop_file, timeout: integer(f.stop_timeout, '等待退出时间', 3600) },
    logs: { discard: f.discard, files: lines(f.files, saved?.logs.files) },
    update: f.up && !watch ? {
      enabled: true, public: f.public, block: lines(f.block, saved?.update.block),
      slots: [integer(f.slot1.trim() || slots[0], '内部端口 1', 65535), integer(f.slot2.trim() || slots[1], '内部端口 2', 65535)],
      keep: integer(f.keep, '保留版本数', 50),
      start_timeout: rolloutSeconds(f.start_timeout, '新版启动时限'),
      drain_timeout: rolloutSeconds(f.drain_timeout, '等待请求完成的时间'),
    } : saved ? { ...saved.update, enabled: false }
      : { enabled: false, public: false, block: null, slots: null, keep: 0, start_timeout: 0, drain_timeout: 0 },
  }
}
