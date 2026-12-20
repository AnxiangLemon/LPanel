<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, shallowReactive, shallowRef, watch } from 'vue'
import { get, q, type Chunk, type Source, type View } from '../api'
import { bytes, level } from '../fmt'
import { LogTail, MAX, type Line } from '../logView'
import { isDark, say } from '../state'
import Pick from '../parts/Pick.vue'
import Seg from '../parts/Seg.vue'

const props = defineProps<{ v: View }>()
let seq = 0
const sources = ref<Source[]>([])
const loadingSources = ref(false)
const sourceError = ref('')
const src = ref('')
const live = shallowReactive(new LogTail())
const start = ref(0)
const end = ref(0) // where the live view has read up to
const hit = ref('') // the words the shown results were searched for
const lv = ref('')
const text = ref('')
const paused = computed(() => !!live.pause)
const unread = computed(() => live.unread(lv.value))
const conn = ref<'connecting' | 'live' | 'retry' | 'closed'>('connecting')
const logError = ref('')
const paging = ref(false)
const results = shallowRef<Line[] | null>(null)
const searchBusy = ref(false)
const searchError = ref('')
const searchInput = ref<HTMLInputElement>()
const box = ref<HTMLElement>()
const wrap = ref(localStorage.getItem('lp.log.wrap') !== '0')
const dark = ref(localStorage.getItem('lp.log.dark') === '1')
const fonts = [13, 15, 17]
const savedFont = Number(localStorage.getItem('lp.log.font'))
const font = ref(fonts.includes(savedFont) ? savedFont : fonts[0])
watch(wrap, w => localStorage.setItem('lp.log.wrap', w ? '1' : '0'))
watch(dark, d => localStorage.setItem('lp.log.dark', d ? '1' : '0'))
watch(font, n => localStorage.setItem('lp.log.font', String(n)))
let stream: EventSource | null = null
const base = computed(() => `projects/${encodeURIComponent(props.v.id)}/logs`)

const toLine = (t: string): Line => ({ id: ++seq, text: t, lv: level(t) })
const shown = computed(() => results.value ?? (lv.value ? live.lines.filter(l => l.mark || l.lv === lv.value) : live.lines))

// Programs start new log files (for example one a day), so the list is read
// again whenever it is opened.
async function loadSources(reconnect = false) {
  if (loadingSources.value) return
  const mine = opening
  loadingSources.value = true
  sourceError.value = ''
  try {
    const list = await get<Source[]>(base.value + '/sources')
    if (mine !== opening) return
    sources.value = list
    if (!list.some(s => s.name === src.value)) src.value = list[0]?.name || '' // the watch below opens it
    else if (reconnect && (conn.value === 'closed' || conn.value === 'retry')) {
      if (logError.value) open()
      else {
        stream?.close()
        conn.value = 'connecting'
        follow(end.value)
      }
    }
  } catch (e) {
    if (mine === opening) sourceError.value = (e as Error).message
  } finally {
    loadingSources.value = false
  }
}

function bottom() {
  if (paused.value || results.value) return
  nextTick(() => {
    if (box.value && !paused.value && !results.value) box.value.scrollTop = box.value.scrollHeight
  })
}

function resume() {
  live.resume()
  bottom()
}

// Ignore late responses for a previous file or a view that was cleared.
let opening = 0
let searching = 0
function invalidate() {
  opening++
  searching++
  paging.value = false
  searchBusy.value = false
  searchError.value = ''
}
async function open() {
  invalidate()
  const mine = opening
  stream?.close()
  stream = null
  conn.value = 'connecting'
  logError.value = ''
  start.value = end.value = 0
  live.clear()
  results.value = null
  hit.value = text.value = ''
  if (box.value) box.value.scrollLeft = 0
  if (!src.value) return
  try {
    const c = await get<Chunk>(base.value + q({ source: src.value }))
    if (mine !== opening) return
    live.append((c.lines ?? []).map(toLine))
    start.value = c.start
    end.value = c.end
    bottom()
    follow(c.end)
  } catch (e) {
    if (mine !== opening) return
    conn.value = 'closed'
    logError.value = (e as Error).message
  }
}

function follow(from: number) {
  const es = new EventSource(`/api/${base.value}/stream${q({ source: src.value, from })}`)
  stream = es
  es.onopen = () => {
    if (stream === es) conn.value = 'live'
  }
  es.onerror = () => {
    if (stream !== es) return
    conn.value = es.readyState === EventSource.CLOSED ? 'closed' : 'retry'
  }
  es.onmessage = e => {
    if (stream !== es) return
    conn.value = 'live'
    const c: Chunk = JSON.parse(e.data)
    end.value = c.end
    const add = (c.lines ?? []).map(toLine)
    if (c.reset) {
      invalidate()
      start.value = 0
      if (results.value) search(hit.value)
      add.unshift({ id: ++seq, text: '—— 日志文件已轮转或被清空，以下是新内容 ——', lv: '', mark: true })
    }
    if (!add.length) return
    live.append(add)
    bottom()
  }
}

async function earlier() {
  if (paging.value || !start.value || live.trimmed) return
  const mine = opening
  paging.value = true
  if (!live.pause) live.pause = 'scroll'
  try {
    const c = await get<Chunk>(base.value + q({ source: src.value, before: start.value }))
    if (mine !== opening || live.trimmed || results.value || !live.pause) return
    const el = box.value
    const before = el ? el.scrollHeight - el.scrollTop : 0
    live.lines = (c.lines ?? []).map(toLine).concat(live.lines)
    start.value = c.start
    await nextTick()
    if (mine === opening && el && !results.value && live.pause) el.scrollTop = el.scrollHeight - before
  } catch (e) {
    if (mine === opening) say((e as Error).message, true)
  } finally {
    if (mine === opening) paging.value = false
  }
}

function submitSearch(words?: string) {
  // The submit button becomes disabled and the retry button disappears.
  // Move focus before either change so Escape still reaches the toolbar.
  searchInput.value?.focus({ preventScroll: true })
  return search(words)
}

async function search(words = text.value.trim()) {
  if (!words && !lv.value) return back()
  const mine = ++searching
  results.value = []
  hit.value = words
  searchBusy.value = true
  searchError.value = ''
  live.resume()
  box.value?.scrollTo(0, 0)
  try {
    const r = await get<string[]>(base.value + '/search' + q({ source: src.value, q: words, level: lv.value }))
    if (mine !== searching) return
    results.value = r.map(toLine)
  } catch (e) {
    if (mine === searching) searchError.value = (e as Error).message
  } finally {
    if (mine === searching) searchBusy.value = false
  }
}

function back() {
  searching++
  results.value = null
  searchBusy.value = false
  searchError.value = ''
  text.value = ''
  hit.value = ''
  if (box.value) box.value.scrollLeft = 0
  resume()
}

// clear empties the screen only; the file is untouched and the cleared lines
// come back with "加载更早的内容".
function clear() {
  invalidate()
  live.clear()
  start.value = end.value
}

// parts splits a line around the searched words; odd parts are the matches.
const hitRe = computed(() => (hit.value ? new RegExp(`(${hit.value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')})`, 'gi') : null))
const parts = (t: string) => (hitRe.value ? t.split(hitRe.value) : [t])

function scrolled() {
  const el = box.value
  if (!el || results.value) return
  const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 8
  if (!atBottom && !paused.value) live.pause = 'scroll'
  else if (atBottom && live.pause === 'scroll') resume()
}

function jump(e: KeyboardEvent) {
  if (results.value) return
  e.preventDefault()
  resume()
}

function escapeSearch(e: KeyboardEvent) {
  if (e.isComposing || !results.value) return
  e.preventDefault()
  back()
}

loadSources()
watch(src, open)
watch([wrap, font], bottom)
watch(text, t => {
  if (!t && hit.value && results.value) back()
})
watch(lv, () => {
  if (results.value) return search(hit.value)
  // Filtering can shrink the scroll area to a single screen. Its resulting
  // scroll event shouldn't silently release a paused reader.
  if (live.pause) live.pause = 'manual'
  bottom()
})
onBeforeUnmount(() => {
  invalidate()
  stream?.close()
  stream = null
})
const download = computed(() => `/api/${base.value}/download${q({ source: src.value })}`)
const current = computed(() => sources.value.find(s => s.name === src.value))
const sourceOpts = computed(() => sources.value.map(s => ({ value: s.name, label: s.name, extra: bytes(s.size) })))
const levels = [
  { value: '', label: '全部' },
  { value: 'error', label: '错误' },
  { value: 'warn', label: '警告' },
  { value: 'info', label: '信息' },
  { value: 'debug', label: '调试' },
]
</script>

<template>
  <div v-if="sourceError" class="note bad head" role="alert">
    <span>日志来源加载失败，{{ sourceError }}</span>
    <button class="sm push" @click="loadSources(true)">重试</button>
  </div>
  <div v-if="!sources.length && loadingSources" class="note off">正在读取日志来源…</div>
  <div v-else-if="!sources.length && !sourceError" class="note off head">
    <span>还没有日志。{{ v.mode === 'watch' ? '只看不动的项目需要在设置中登记日志文件路径（例如 D:\\redis\\logs\\*.log）。' : '程序启动后，它的控制台输出会出现在这里。' }}</span>
    <button class="sm push" @click="loadSources()">重新检查</button>
  </div>
  <template v-else-if="sources.length">
    <div class="toolbar" @keydown.esc="escapeSearch">
      <Pick v-model="src" :options="sourceOpts" label="日志来源" @open="loadSources()" />
      <Seg v-model="lv" :options="levels" label="级别" />
      <form class="search" @submit.prevent="submitSearch()">
        <input ref="searchInput" v-model="text" type="search" placeholder="搜索日志末尾 64 MiB" aria-label="搜索日志">
        <button :disabled="searchBusy && text.trim() === hit">搜索</button>
      </form>
    </div>
    <section class="card logbox" @keydown.esc="escapeSearch">
      <div class="logbar">
        <span v-if="results" class="summary" role="status">
          <span v-if="hit" class="query" :title="hit">“{{ hit }}”</span>
          <span v-if="searchBusy">搜索中…</span>
          <span v-else-if="searchError">搜索失败</span>
          <span v-else>找到 {{ results.length }} 行{{ results.length >= 1000 ? '（只显示最近 1000 行）' : '' }}</span>
        </span>
        <template v-else>
          <span class="live" :class="{ paused: paused && conn === 'live', retry: conn === 'retry' || conn === 'connecting', closed: conn === 'closed' }">
            {{ conn === 'connecting' ? '连接中' : conn === 'closed' ? '已断开' : conn === 'retry' ? '重连中' : paused ? '已暂停' : '实时' }}
          </span>
          <span class="mono">{{ current?.name }}</span>
          <span>{{ shown.length }} 行</span>
          <button v-if="conn === 'closed' || conn === 'retry'" class="sm" :disabled="loadingSources" @click="loadSources(true)">重新连接</button>
        </template>
        <div class="acts push">
          <button class="sm num" title="切换日志字号（13、15、17 像素）" @click="font = fonts[(fonts.indexOf(font) + 1) % fonts.length]">字号 {{ font }}</button>
          <button class="sm" :aria-pressed="wrap" title="长行自动换行，关闭后可左右滚动" @click="wrap = !wrap">自动换行</button>
          <button v-if="!isDark" class="sm" :aria-pressed="dark" title="日志区域使用深色背景" @click="dark = !dark">深色</button>
          <button v-if="results" class="sm" title="返回实时日志（Esc）" @click="back">返回实时日志</button>
          <template v-else>
            <button class="sm" :disabled="!live.lines.length && conn === 'connecting'" @click="paused ? resume() : live.pause = 'manual'">{{ paused ? '继续滚动' : '暂停滚动' }}</button>
            <button class="sm" title="只清空网页当前显示，不删除或修改服务器上的日志文件" :disabled="!live.lines.length && !live.unread('')" @click="clear">清空视图</button>
          </template>
          <a class="btn sm" :href="download" :download="current?.name" title="下载完整日志文件">下载</a>
        </div>
      </div>
      <div v-if="searchError" class="search-error" role="alert">
        <span>{{ searchError }}</span>
        <button class="sm push" @click="submitSearch(hit)">重试搜索</button>
      </div>
      <div ref="box" class="log" :class="{ dark: dark || isDark, nowrap: !wrap, reading: paused }"
        :style="{ fontSize: font + 'px' }" tabindex="0" aria-label="日志内容" :aria-busy="searchBusy"
        @scroll="scrolled" @keydown.end.exact="jump">
        <template v-if="!results">
          <button v-if="start > 0 && !live.trimmed" class="sm" :disabled="paging" @click="earlier">{{ paging ? '加载中…' : '加载更早的内容' }}</button>
          <div v-if="live.trimmed" class="mark">只显示最近 {{ MAX }} 行，完整内容请下载</div>
        </template>
        <template v-if="results && hitRe">
          <div v-for="l in shown" :key="l.id" :class="'lv-' + l.lv"><template v-for="(p, i) in parts(l.text)" :key="i"><mark v-if="i % 2" class="hit">{{ p }}</mark><template v-else>{{ p }}</template></template></div>
        </template>
        <div v-for="l in shown" v-else :key="l.id" :class="['lv-' + l.lv, { mark: l.mark }]">{{ l.text }}</div>
        <div v-if="logError && !results" class="lv-error" role="alert">日志加载失败，{{ logError }}</div>
        <div v-else-if="!shown.length && !searchBusy && !searchError" class="mark">{{ results ? '没有匹配的内容' : conn === 'connecting' ? '正在连接日志…' : lv && live.lines.length ? '当前级别暂无日志' : '暂无内容' }}</div>
      </div>
      <button v-if="paused && !results" class="jump" title="回到底部并继续滚动（End）" @click="resume">
        <span v-if="unread" class="num">{{ unread }} 行新日志</span>↓ 回到底部
      </button>
    </section>
  </template>
</template>

<style scoped>
.toolbar :deep(.pick){max-width:100%}
.toolbar :deep(.pick .lb){white-space:normal;overflow-wrap:anywhere}
.summary,.search-error{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
.query{max-width:min(320px,60vw);white-space:nowrap;text-overflow:ellipsis;overflow:hidden}
.search-error{padding:10px 16px;color:var(--bad);background:var(--badbg);overflow-wrap:anywhere}
.logbox{--jump:38px}
.log.reading{height:calc(min(560px,62vh) - var(--jump));border-radius:0}
.log div:empty{min-height:1.7em}
.jump{width:100%;min-height:var(--jump);font-size:14px;color:var(--brand);background:var(--brandbg);border:0;border-top:1px solid var(--brandline);border-radius:0;box-shadow:none}
.jump:hover{background:var(--hover)}
.jump:focus-visible,.log:focus-visible{outline-offset:-3px}
@media(max-width:820px){
 .logbox{--jump:44px}
 .log.reading{height:calc(60vh - var(--jump))}
 .logbar{padding:10px 12px;gap:8px}
 .logbar .acts{margin-inline-start:0;gap:6px}
 .logbar .sm{padding-inline:9px}
 .search button{flex:none}
 .log div{padding-inline:12px}
}
</style>
