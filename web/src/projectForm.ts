import type { Project } from './api'

class FieldError extends Error {
  field: string
  constructor(field: string, message: string) {
    super(message)
    this.field = field
  }
}

export function suggestedSlots(port: number) {
  if (!Number.isInteger(port) || port < 1 || port > 65535) return ['', '']
  const first = port > 65533 ? port - 2 : port + 1
  return [String(first), String(first + 1)]
}

export function rolloutSeconds(text: string, title: string, field = '') {
  const seconds = Number(text)
  if (!/^\d+$/.test(text.trim()) || seconds < 1 || seconds > 3600) {
    throw new FieldError(field, `${title}请填写 1 到 3600 之间的整数，单位为秒。`)
  }
  return seconds
}

export type PortMethod = '' | 'arg' | 'env' | 'custom'

// Add a shortcut only to the submitted copy, never to the user's text.
export function withWebsitePort(method: PortMethod, args: Project['args'], env: Project['env']) {
  if (args?.some(a => a.includes('{{port}}')) || Object.values(env || {}).some(v => v.includes('{{port}}'))) {
    return { args, env }
  }
  const fixedArg = args?.some(a => /^--?port(?:[=\s]|$)/i.test(a))
  const fixedEnv = Object.keys(env || {}).some(k => k.toUpperCase() === 'PORT')
  if (fixedArg || fixedEnv) {
    throw new FieldError(fixedArg ? 'f-args' : 'f-env', '启动设置中已有固定端口。请将原端口号换成 {{port}}，避免给程序指定两个端口。')
  }
  if (method !== 'arg' && method !== 'env') {
    throw new FieldError(method === 'custom' ? 'f-args' : 'port-arg', '请在“程序端口”中选择程序支持的设置方式，或在启动参数、环境变量中填写 {{port}}。')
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
    user: p?.linux?.user ?? '', group: p?.linux?.group ?? '',
    args: join(p?.args), args_if_saved: join(p?.args_if_saved), env: envText(p?.env),
    port: p?.port ? String(p.port) : '', auto_start: p?.auto_start ?? true, wait_for: join(p?.wait_for),
    htype: h?.type ?? '', haddr: h?.addr ?? '', hpath: h?.path || '/', hstatus: String(h?.status || 200),
    hbody: h?.body ?? '', hinterval: String(h?.interval || 10), htimeout: String(h?.timeout || 3),
    stop_method: p?.stop.method || 'signal', stop_file: p?.stop.file ?? '', stop_timeout: String(p?.stop.timeout || 30),
    discard: p?.logs.discard ?? false, files: join(p?.logs.files),
    up: u?.enabled ?? false, portMethod: '' as PortMethod, slot1: String(u?.slots?.[0] || ''), slot2: String(u?.slots?.[1] || ''),
    sync_exe: !!(u?.enabled && u.sync_exe), required_files: join(u?.required_files),
    public: u?.public ?? false, block: join(u?.block), keep: String(u?.keep || 3),
    start_timeout: String(u?.start_timeout || 60), drain_timeout: String(u?.drain_timeout || 30),
  }
}

export function shouldConfirmExeSync(p: Project, saved?: Project): boolean {
  return p.update.enabled && !!p.update.sync_exe && (!saved?.update?.enabled || !saved.update.sync_exe || saved.exe !== p.exe)
}

// A textarea cannot distinguish an empty argument or embedded newline from
// a line break. Reuse the original field until that specific text changes.
function lines(text: string, saved?: string[] | null) {
  if (saved !== undefined && text === join(saved)) return saved
  return text.split('\n').map(x => x.trim()).filter(Boolean)
}

function parseEnv(text: string, saved?: Project['env']) {
  if (saved !== undefined && text === envText(saved)) return saved
  const env = new Map<string, string>()
  text.split('\n').forEach((raw, n) => {
    if (!raw.trim()) return
    const i = raw.indexOf('=')
    const key = raw.slice(0, i).trim()
    if (i < 1 || !key) throw new FieldError('f-env', `环境变量第 ${n + 1} 行应写成 名称=值。`)
    if (env.has(key)) throw new FieldError('f-env', `环境变量第 ${n + 1} 行的名称重复，请只保留一项。`)
    env.set(key, raw.slice(i + 1))
  })
  return Object.fromEntries(env)
}

// Zero requests the server default, but only a blank field can choose it.
function integer(text: string, field: string, name: string, max?: number) {
  if (!text.trim()) return 0
  const n = Number(text)
  if (!/^\d+$/.test(text.trim()) || !Number.isSafeInteger(n) || n < 1 || (max !== undefined && n > max)) {
    throw new FieldError(field, `“${name}”请填写${max ? ` 1 到 ${max} 之间的整数` : '正整数'}。`)
  }
  return n
}

function readUpdate(f: ReturnType<typeof projectFields>, port: number, saved?: Project['update']): Project['update'] {
  const watching = f.mode === 'watch'
  const sync = !watching && f.up && f.sync_exe
  const update: Project['update'] = {
    public: false, block: null, slots: null, keep: 0, start_timeout: 0, drain_timeout: 0,
    ...saved, enabled: !watching && f.up,
    ...(sync || saved?.sync_exe !== undefined ? { sync_exe: sync } : {}),
  }
  if (watching) return update
  // Older projects use zero to request the server default. Preserve that
  // choice when the user only edits unrelated settings.
  if (saved?.keep !== 0 || f.keep !== '3') update.keep = integer(f.keep, 'f-kp', '保留版本数', 50)
  if (saved?.start_timeout !== 0 || f.start_timeout !== '60') update.start_timeout = rolloutSeconds(f.start_timeout, '新版启动时限', 'f-sto')
  const required = lines(f.required_files, saved?.required_files)
  if (required?.length) update.required_files = required
  else delete update.required_files
  if (!f.up) return update
  const slots = suggestedSlots(port)
  return {
    ...update, public: f.public, block: lines(f.block, saved?.block),
    slots: [integer(f.slot1.trim() || slots[0], 'f-s1', '内部端口 1', 65535), integer(f.slot2.trim() || slots[1], 'f-s2', '内部端口 2', 65535)],
    drain_timeout: rolloutSeconds(f.drain_timeout, '等待请求完成的时间', 'f-drain'),
  }
}

export function readProject(f: ReturnType<typeof projectFields>, saved?: Project): Project {
  const watch = f.mode === 'watch'
  const user = f.user.trim(), group = f.group.trim()
  if (!watch && group && !user) throw new FieldError('f-user', '指定运行组时，请同时填写运行用户。')
  const linux = group ? { user, group } : { user }
  const port = integer(f.port, 'f-port', '端口', 65535)
  const http = f.htype === 'http'
  const h = saved?.health
  // Older projects may expect a nonstandard HTTP status. Only validate a new setting.
  const changeStatus = http && (h?.type !== 'http' || f.hstatus !== String(h.status || 200))
  const changePath = http && (h?.type !== 'http' || f.hpath !== (h.path || '/'))
  if (changeStatus && f.hstatus.trim() && !/^[1-5]\d\d$/.test(f.hstatus.trim())) {
    throw new FieldError('f-hs', '网页检查的期望状态码应在 100 到 599 之间，一般填写 200。')
  }
  return {
    id: saved?.id ?? '', name: f.name, mode: f.mode, exe: f.exe, workdir: f.workdir,
    ...(!watch && user ? { linux } : {}),
    args: lines(f.args, saved?.args), args_if_saved: lines(f.args_if_saved, saved?.args_if_saved),
    env: watch ? null : parseEnv(f.env, saved?.env), port, auto_start: f.auto_start, wait_for: lines(f.wait_for, saved?.wait_for),
    health: {
      type: watch && !saved && !f.htype ? 'tcp' : f.htype, addr: f.haddr,
      path: changePath ? f.hpath.trim() || '/' : h?.path ?? '',
      status: changeStatus ? Number(f.hstatus) : h?.status ?? 0,
      body: http ? f.hbody : h?.body ?? '',
      interval: f.htype ? integer(f.hinterval, 'f-hi', '健康检查间隔') : h?.interval ?? 0,
      timeout: f.htype ? integer(f.htimeout, 'f-htimeout', '健康检查超时', 60) : h?.timeout ?? 0,
    },
    stop: watch ? { method: '', file: '', timeout: 0 }
      : { method: f.stop_method, file: f.stop_file, timeout: integer(f.stop_timeout, 'f-st', '等待退出时间', 3600) },
    logs: { discard: f.discard, files: lines(f.files, saved?.logs.files) },
    update: readUpdate(f, port, saved?.update),
  }
}

export function projectForSave(f: ReturnType<typeof projectFields>, saved?: Project): Project {
  const watch = f.mode === 'watch'
  if (!f.name.trim()) throw new FieldError('f-name', '请填写项目名称。')
  if (!watch && !f.exe.trim()) throw new FieldError('f-exe', '请填写服务器上的可执行文件路径。')
  if (!f.port.trim() && ((!watch && f.up) || ((watch || f.htype) && !f.haddr.trim()))) {
    throw new FieldError('f-port', '请填写端口，范围是 1 到 65535。')
  }
  if (f.htype === 'http' && f.hpath.trim() && !f.hpath.trim().startsWith('/')) {
    throw new FieldError('f-hp', '检查页面的路径应以 / 开头，例如 /ready。')
  }
  if (!watch && f.stop_method === 'file' && !f.stop_file.trim()) {
    throw new FieldError('f-sf', '请填写停止文件路径。')
  }
  const p = readProject(f, saved)
  if (!p.update.enabled) return p
  const [a, b] = p.update.slots!
  if (a === p.port || b === p.port) {
    throw new FieldError(a === p.port ? 'f-s1' : 'f-s2', '内部端口不能和访问端口相同。')
  }
  if (a === b) throw new FieldError(f.slot2.trim() ? 'f-s2' : 'f-s1', '请为新旧版本指定两个不同的内部端口。')
  return { ...p, ...withWebsitePort(f.portMethod, p.args, p.env) }
}

// The server also checks paths, launch variables and conflicts against other
// projects. Keep its message intact, and only link known errors to a field.
export function errorField(error: Error, project?: Project): string {
  if (error instanceof FieldError) return error.field
  const text = error.message
  const conflict = /^端口 (\d+) 已被项目/.exec(text)
  if (conflict && project?.update.enabled) {
    const slot = project.update.slots?.indexOf(Number(conflict[1]))
    if (slot === 0 || slot === 1) return 'f-s' + (slot + 1)
  }
  const fields: [RegExp, string][] = [
    [/^请填写名称/, 'f-name'], [/^请先停止项目，再改为仅监控/, 'f-mode'],
    [/^(找不到)?可执行文件|^同步主程序|^主程序(只能|不能)同步/, 'f-exe'], [/^(找不到)?工作目录/, 'f-dir'],
    [/^端口/, 'f-port'], [/^启动参数/, 'f-args'], [/^环境变量/, 'f-env'], [/^启动前等待/, 'f-wait'],
    [/^Linux 运行用户/, 'f-user'], [/^Linux 运行组/, 'f-group'], [/^必需文件/, 'f-required'],
    [/^健康检查地址/, 'f-ha'], [/^响应内容规则/, 'f-hb'], [/^停止文件/, 'f-sf'],
    [/^日志文件/, 'f-files'], [/^禁止外部访问的路径/, 'f-bl'], [/^附加参数/, 'f-asv'],
  ]
  return fields.find(([pattern]) => pattern.test(text))?.[1] || ''
}
