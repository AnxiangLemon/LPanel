import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { get, post, setUnauthorized, type Entry, type Session, type Snapshot } from './api'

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
// Keep list navigation in memory for this signed-in session only.
export const projectList = reactive({ query: '', filter: 'all', sort: 'attention' })
// Restore the footer in the first render so the browser doesn't clamp a
// saved scroll offset at the bottom of a temporarily shorter list.
export const latestActivity = ref<Entry | null>(null)
let listScroll = 0

// Retry deadlines come from the server. Keep ticking between snapshots even
// when the browser's clock differs from the panel's.
export function usePanelClock() {
  const now = ref(Date.now())
  let offset = 0
  watch(() => snap.value?.now, t => {
    if (!t) return
    now.value = t
    offset = t - Date.now()
  }, { immediate: true })
  const timer = setInterval(() => (now.value = Date.now() + offset), 1000)
  onBeforeUnmount(() => clearInterval(timer))
  return now
}

// route is the part after # : "", "p/<id>/<tab>", "new", "audit", "settings".
export const route = reactive({ parts: [] as string[] })
function readHash() {
  try {
    route.parts = location.hash.replace(/^#\/?/, '').split('/').filter(Boolean).map(decodeURIComponent)
  } catch {
    route.parts = ['invalid']
  }
}
readHash()
history.scrollRestoration = 'manual'
export function go(path: string) { location.hash = '#/' + path }

// A page with unsaved input holds navigation until the user agrees to leave.
let guard: { dirty: () => boolean; text: string } | null = null
export function guardLeave(dirty: () => boolean, text = '这个页面有修改还没保存，离开后会丢失。'): () => void {
  const entry = { dirty, text }
  guard = entry
  return () => { if (guard === entry) guard = null }
}
// Project removal must include the pending edit or upload in its own
// confirmation. Release only that guard, and only once removal succeeds.
export function draftForRemoval() {
  const current = guard
  if (!current?.dirty()) return
  return { text: current.text, discard: () => { if (guard === current) guard = null } }
}
let shown = location.hash
// Returning to the current entry on cancellation keeps the previous page
// intact. Replacing its URL would silently skip it on the next Back press.
let position = history.state?.lpPosition ?? 0
function markPosition(n: number) {
  history.replaceState({ ...history.state, lpPosition: n }, '')
}
markPosition(position)
let navigation = 0
window.addEventListener('hashchange', async e => {
  if (new URL(e.newURL).hash !== location.hash) return
  const mine = ++navigation
  const target = location.hash
  const next = history.state?.lpPosition ?? position + 1
  if (history.state?.lpPosition == null) markPosition(next)
  dismissDialog()
  if (target === shown) {
    position = next
    return
  }
  if (guard?.dirty()) {
    const leave = await confirm('放弃未保存的修改？', guard.text, '放弃修改', true)
    if (mine !== navigation || location.hash !== target) return
    if (!leave) {
      if (position !== next) history.go(position - next)
      else history.replaceState(history.state, '', location.pathname + location.search + shown)
      return
    }
  }
  if (!route.parts.length) listScroll = window.scrollY
  position = next
  shown = target
  readHash()
  await nextTick()
  window.scrollTo(0, route.parts.length ? 0 : listScroll)
})
window.addEventListener('beforeunload', e => { if (guard?.dirty()) e.preventDefault() })

export const toast = reactive({ text: '', error: false, on: false, timer: 0, project: '' })
export function say(text: string, error = false, project = '') {
  Object.assign(toast, { text, error, on: true, project })
  resumeToast()
}
export function pauseToast() { clearTimeout(toast.timer) }
export function resumeToast() {
  pauseToast()
  toast.timer = window.setTimeout(() => (toast.on = false), toast.error ? 8000 : toast.project ? 4500 : 2800)
}
export function dismissToast() {
  clearTimeout(toast.timer)
  toast.on = false
}

interface Ask { title: string; text: string; yes: string; danger: boolean; resolve: (ok: boolean) => void }
export const asking = ref<Ask | null>(null)
export function dismissDialog() {
  asking.value?.resolve(false)
  asking.value = null
}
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
  clearTimeout(retry)
  events?.close()
  const source = events = new EventSource('/api/events')
  source.onmessage = e => {
    if (events !== source) return
    snap.value = JSON.parse(e.data)
    offline.value = false
  }
  source.onerror = () => {
    if (events !== source) return
    offline.value = true
    if (source.readyState !== EventSource.CLOSED) return // the browser reconnects by itself
    clearTimeout(retry)
    retry = window.setTimeout(async () => {
      await loadSession().catch(() => {})
      if (events === source && session.value?.authed) connect()
    }, 3000)
  }
}

export function disconnect() {
  clearTimeout(retry)
  events?.close()
  events = null
  snap.value = null
  offline.value = false
  dismissDialog()
  dismissToast()
  Object.assign(projectList, { query: '', filter: 'all', sort: 'attention' })
  latestActivity.value = null
  listScroll = 0
}

export async function loadSession() {
  const current = await get<Session>('session')
  if (!current.authed) disconnect()
  session.value = current
}

export const loggingOut = ref(false)
export async function logout() {
  if (loggingOut.value) return
  if (guard?.dirty() && !(await confirm('退出登录并放弃修改？', guard.text, '放弃并退出', true))) return
  loggingOut.value = true
  try {
    await post('logout')
    disconnect()
    if (session.value) session.value = { setup: false, local: session.value.local, authed: false }
    await loadSession()
  } catch (e) {
    say((e as Error).message, true)
  } finally {
    loggingOut.value = false
  }
}

setUnauthorized(() => {
  disconnect()
  loadSession().catch(() => {})
})
