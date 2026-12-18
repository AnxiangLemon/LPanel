import { computed, reactive, ref } from 'vue'
import { get, post, setUnauthorized, type Session, type Snapshot } from './api'

// Theme: "auto" follows the OS, or the user pins "light" / "dark".
export type ThemeMode = 'auto' | 'light' | 'dark'
const mq = window.matchMedia('(prefers-color-scheme: dark)')
const sysDark = ref(mq.matches)
mq.addEventListener('change', e => {
  sysDark.value = e.matches
  applyTheme()
})
const savedTheme = localStorage.getItem('lp.theme')
export const theme = ref<ThemeMode>(savedTheme === 'light' || savedTheme === 'dark' ? savedTheme : 'auto')
export const isDark = computed(() => (theme.value === 'auto' ? sysDark.value : theme.value === 'dark'))
function applyTheme() {
  const dark = isDark.value
  document.documentElement.dataset.theme = dark ? 'dark' : 'light'
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) meta.setAttribute('content', dark ? '#0f1115' : '#f4f5f7')
}
applyTheme()
export function toggleTheme() {
  theme.value = isDark.value ? 'light' : 'dark'
  localStorage.setItem('lp.theme', theme.value)
  applyTheme()
}

export const session = ref<Session | null>(null)
export const snap = ref<Snapshot | null>(null)
export const offline = ref(false)

// route is the part after # : "", "p/<id>/<tab>", "new", "audit", "settings".
export const route = reactive({ parts: [] as string[] })
function readHash() { route.parts = decodeURIComponent(location.hash.replace(/^#\/?/, '')).split('/').filter(Boolean) }
readHash()
export function go(path: string) { location.hash = '#/' + path }

// A page with unsaved input holds navigation until the user agrees to leave.
let dirty: (() => boolean) | null = null
export function guardLeave(f: () => boolean): () => void {
  dirty = f
  return () => { if (dirty === f) dirty = null }
}
let shown = location.hash
window.addEventListener('hashchange', async () => {
  if (dirty?.()) {
    const target = location.hash
    history.replaceState(history.state, '', location.pathname + location.search + shown)
    if (!(await confirm('放弃未保存的修改？', '这个页面有修改还没保存，离开后会丢失。', '放弃修改', true))) return
    dirty = null
    location.hash = target
    return
  }
  shown = location.hash
  readHash()
})
window.addEventListener('beforeunload', e => { if (dirty?.()) e.preventDefault() })

export const toast = reactive({ text: '', error: false, on: false, timer: 0 })
export function say(text: string, error = false) {
  Object.assign(toast, { text, error, on: true })
  clearTimeout(toast.timer)
  toast.timer = window.setTimeout(() => (toast.on = false), error ? 5000 : 2600)
}

interface Ask { title: string; text: string; yes: string; danger: boolean; resolve: (ok: boolean) => void }
export const asking = ref<Ask | null>(null)
export function confirm(title: string, text: string, yes: string, danger = false): Promise<boolean> {
  asking.value?.resolve(false) // a newer question replaces one still open, which counts as cancelled
  return new Promise(resolve => (asking.value = { title, text, yes, danger, resolve }))
}

// act runs an operation and reports its outcome.
export async function act(f: () => Promise<unknown>, done?: string): Promise<boolean> {
  try {
    await f()
    if (done) say(done)
    return true
  } catch (e) {
    say((e as Error).message, true)
    return false
  }
}

let events: EventSource | null = null
let retry = 0

export function connect() {
  events?.close()
  events = new EventSource('/api/events')
  events.onmessage = e => {
    snap.value = JSON.parse(e.data)
    offline.value = false
  }
  events.onerror = () => {
    if (events?.readyState !== EventSource.CLOSED) {
      offline.value = true // the browser reconnects by itself
      return
    }
    offline.value = true
    clearTimeout(retry)
    retry = window.setTimeout(async () => {
      await loadSession().catch(() => {})
      if (session.value?.authed) connect()
    }, 3000)
  }
}

export function disconnect() {
  events?.close()
  events = null
  snap.value = null
}

export async function loadSession() {
  session.value = await get<Session>('session')
}

export async function logout() {
  await post('logout').catch(() => {})
  disconnect()
  await loadSession()
}

setUnauthorized(() => {
  disconnect()
  loadSession().catch(() => {})
})
