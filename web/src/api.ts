// Calls to the panel. Every error carries the panel's own message.

export interface Health { status: '' | 'ok' | 'bad'; message?: string; since?: number; last_ok?: number }
export interface Task { name: string; user: string; began: number; cancel?: boolean; retry?: boolean; can_kill?: boolean }
export interface PortConflict { port: number; pid?: number; exe?: string; token?: string; blocked?: string }
export interface Slot { port: number; state: 'free' | 'live' | 'boot' | 'drain' | 'idle'; label?: string; pid?: number; started?: number }
export interface UpdateView { release: string; label: string; from: string; steps: string[]; step: number; status: 'running' | 'done' | 'failed'; message?: string; began: number }
export interface View {
  id: string; name: string; mode: 'guard' | 'manual' | 'watch'; port: number
  phase: string; reason?: string; retry_at?: number; failures: number; port_conflict?: boolean; conflict?: PortConflict; waiting_child?: boolean
  health_type: string; health: Health; pid?: number; exe?: string; run_user?: string; started?: number
  cpu: number | null; mem: number | null; task?: Task; overdue?: boolean; pending?: boolean
  auto_start: boolean; updates: boolean; routed?: boolean; slots?: Slot[]
  release?: string; releases_rev?: number; label?: string; saved?: string; mark_cleared?: boolean; update?: UpdateView
  exe_sync?: { status: 'pending' | 'syncing' | 'synced' | 'failed'; message?: string; can_sync?: boolean; manual?: boolean }
  old_overdue?: boolean; old_upgraded?: number; old_inflight?: number; drain_timeout?: number
}
export interface SystemView { cpu: number; mem_used: number; mem_total: number; disk_used: number; disk_total: number; net_in: number; net_out: number }
export interface GateRoute { id: string; listen: string; target: string; inflight: number; upgraded: number; error?: string }
export interface GateStatus { version: string; update_version?: string; pid: number; routes: GateRoute[] }
export interface Snapshot { now: number; system: SystemView | null; projects: View[]; gate: GateStatus | null }
export interface Session { setup: boolean; local: boolean; authed: boolean; can_change?: boolean; version?: string; platform?: string }
export interface Point { t: number; cpu: number; mem: number }
export interface Source { name: string; size: number; time: number }
export interface Chunk { lines: string[] | null; start: number; end: number; reset?: boolean }
export interface Release { id: string; label: string; file: string; platform?: string; sha256: string; size: number; created: string; deployed?: string; state?: string; reused?: boolean }
export interface Preflight { summary: string; warnings: string[] | null }
export interface Entry { time: string; user: string; ip: string; project?: string; action: string; ok: boolean; detail?: string }
export interface Settings {
  listen: string; allow_remote_changes: boolean; allow_ips: string[] | null; session_hours: number; https: boolean
  log_size_mb: number; log_keep: number; log_total_mb?: number; dir: string; version: string; service: boolean
}
export interface Project {
  id: string; name: string; mode: string; exe: string; workdir: string; args: string[] | null; args_if_saved: string[] | null
  port: number; auto_start: boolean; wait_for: string[] | null; env: Record<string, string> | null
  health: { type: string; addr: string; path: string; status: number; body: string; interval: number; timeout: number }
  stop: { method: string; file: string; timeout: number }
  logs: { discard: boolean; files: string[] | null }
  linux?: { user?: string; group?: string }
  update: { enabled: boolean; sync_exe?: boolean; required_files?: string[]; slots: number[] | null; public: boolean; block: string[] | null; keep: number; start_timeout: number; drain_timeout: number }
}

export class ApiError extends Error {
  constructor(msg: string, public status: number) { super(msg) }
}

let onUnauthorized = () => {}
export function setUnauthorized(f: () => void) { onUnauthorized = f }

export async function call<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
  let res: Response
  try {
    res = await fetch('/api/' + path, {
      method,
      headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    })
  } catch {
    throw new ApiError('无法连接面板，请检查网络或面板是否在运行', 0)
  }
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    if (res.status === 401 && !path.startsWith('login') && !path.startsWith('session')) onUnauthorized()
    throw new ApiError(data.error || `请求失败（${res.status}）`, res.status)
  }
  return data as T
}

export const get = <T>(path: string) => call<T>('GET', path)
export const post = <T = unknown>(path: string, body?: unknown) => call<T>('POST', path, body)

export function q(params: Record<string, string | number | undefined>): string {
  const s = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== '') s.set(k, String(v))
  const t = s.toString()
  return t ? '?' + t : ''
}

// upload sends a file as the request body and reports progress. Aborting
// the signal stops it with status -1.
export function upload(path: string, file: File, onProgress: (p: number) => void, signal?: AbortSignal): Promise<Release> {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest()
    x.open('POST', '/api/' + path)
    x.upload.onprogress = e => e.lengthComputable && onProgress(e.loaded / e.total)
    x.onload = () => {
      let data: { error?: string } = {}
      try { data = JSON.parse(x.responseText) } catch { /* not JSON */ }
      if (x.status === 200) resolve(data as Release)
      else reject(new ApiError(data.error || `上传失败（${x.status}）`, x.status))
    }
    x.onerror = () => reject(new ApiError('上传中断，请检查网络', 0))
    x.onabort = () => reject(new ApiError('已取消上传', -1))
    signal?.addEventListener('abort', () => x.abort(), { once: true })
    x.send(file)
  })
}
