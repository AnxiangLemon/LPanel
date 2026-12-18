<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { get, q, type Chunk, type Source, type View } from '../api'
import { bytes, level } from '../fmt'
import { isDark, say } from '../state'
import Pick from '../parts/Pick.vue'
import Seg from '../parts/Seg.vue'

const props = defineProps<{ v: View }>()
const MAX = 5000
interface Line { id: number; text: string; lv: string; mark?: boolean }
let seq = 0
const sources = ref<Source[]>([])
const loadingSources = ref(false)
const sourceError = ref('')
const src = ref('')
const lines = ref<Line[]>([])
const start = ref(0)
const end = ref(0) // where the live view has read up to
const hit = ref('') // the words the shown results were searched for
const trimmed = ref(false)
const lv = ref('')
const text = ref('')
const paused = ref(false)
const conn = ref<'connecting' | 'live' | 'retry' | 'closed'>('connecting')
const logError = ref('')
const paging = ref(false)
const results = ref<Line[] | null>(null)
const box = ref<HTMLElement>()
const wrap = ref(localStorage.getItem('lp.log.wrap') !== '0')
const dark = ref(localStorage.getItem('lp.log.dark') === '1')
watch(wrap, w => localStorage.setItem('lp.log.wrap', w ? '1' : '0'))
watch(dark, d => localStorage.setItem('lp.log.dark', d ? '1' : '0'))
let stream: EventSource | null = null
const base = computed(() => `projects/${encodeURIComponent(props.v.id)}/logs`)

const toLine = (t: string): Line => ({ id: ++seq, text: t, lv: level(t) })
const shown = computed(() => results.value ?? (lv.value ? lines.value.filter(l => l.mark || l.lv === lv.value) : lines.value))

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
    else if (reconnect) open()
  } catch (e) {
    if (mine === opening) sourceError.value = (e as Error).message
  } finally {
    loadingSources.value = false
  }
}

function bottom() {
  if (paused.value || results.value) return
  nextTick(() => box.value && (box.value.scrollTop = box.value.scrollHeight))
}

// Ignore late responses for a previous file or a view that was cleared.
let opening = 0
let searching = 0
function invalidate() {
  opening++
  searching++
  paging.value = false
}
async function open() {
  invalidate()
  const mine = opening
  stream?.close()
  stream = null
  conn.value = 'connecting'
  logError.value = ''
  start.value = end.value = 0
  lines.value = []
  results.value = null
  hit.value = ''
  paused.value = false
  trimmed.value = false
  if (!src.value) return
  try {
    const c = await get<Chunk>(base.value + q({ source: src.value }))
    if (mine !== opening) return
    lines.value = (c.lines ?? []).map(toLine)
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
      trimmed.value = false
      add.unshift({ id: ++seq, text: '—— 日志文件已轮转或被清空，以下是新内容 ——', lv: '', mark: true })
    }
    if (!add.length) return
    const all = lines.value.concat(add)
    if (all.length > MAX) {
      all.splice(0, all.length - MAX)
      trimmed.value = true
    }
    lines.value = all
    bottom()
  }
}

async function earlier() {
  if (paging.value || !start.value || trimmed.value) return
  const mine = opening
  paging.value = true
  const el = box.value
  const before = el ? el.scrollHeight - el.scrollTop : 0
  try {
    const c = await get<Chunk>(base.value + q({ source: src.value, before: start.value }))
    if (mine !== opening || trimmed.value) return
    lines.value = (c.lines ?? []).map(toLine).concat(lines.value)
    start.value = c.start
    await nextTick()
    if (mine === opening && el && !results.value) el.scrollTop = el.scrollHeight - before
  } catch (e) {
    if (mine === opening) say((e as Error).message, true)
  } finally {
    if (mine === opening) paging.value = false
  }
}

async function search() {
  const mine = ++searching
  if (!text.value.trim() && !lv.value) {
    results.value = null
    hit.value = ''
    bottom()
    return
  }
  const words = text.value.trim()
  try {
    const r = await get<string[]>(base.value + '/search' + q({ source: src.value, q: words, level: lv.value }))
    if (mine !== searching) return
    results.value = r.map(toLine)
    hit.value = words
  } catch (e) {
    if (mine === searching) say((e as Error).message, true)
  }
}

function back() {
  searching++
  results.value = null
  text.value = ''
  hit.value = ''
  paused.value = false
  bottom()
}

// clear empties the screen only; the file is untouched and the cleared lines
// come back with "加载更早的内容".
function clear() {
  invalidate()
  lines.value = []
  trimmed.value = false
  start.value = end.value
  paused.value = false
}

// parts splits a line around the searched words; odd parts are the matches.
const hitRe = computed(() => (hit.value ? new RegExp(`(${hit.value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')})`, 'gi') : null))
const parts = (t: string) => (hitRe.value ? t.split(hitRe.value) : [t])

function scrolled() {
  const el = box.value
  if (!el || results.value) return
  const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 40
  if (!atBottom && !paused.value) paused.value = true
  else if (atBottom && paused.value) paused.value = false
}

loadSources()
watch(src, open)
watch(lv, () => {
  if (results.value) return search()
  searching++ // a pending search used the previous level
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
    <button class="sm push" @click="loadSources()">重试</button>
  </div>
  <div v-if="!sources.length && loadingSources" class="note off">正在读取日志来源…</div>
  <div v-else-if="!sources.length && !sourceError" class="note off head">
    <span>还没有日志。{{ v.mode === 'watch' ? '只看不动的项目需要在设置中登记日志文件路径（例如 D:\\redis\\logs\\*.log）。' : '程序启动后，它的控制台输出会出现在这里。' }}</span>
    <button class="sm push" @click="loadSources()">重新检查</button>
  </div>
  <template v-else-if="sources.length">
    <div class="toolbar">
      <Pick v-model="src" :options="sourceOpts" label="日志来源" @open="loadSources()" />
      <Seg v-model="lv" :options="levels" label="级别" />
      <form class="search" @submit.prevent="search">
        <input v-model="text" type="search" placeholder="搜索日志末尾 64 MiB" aria-label="搜索日志">
        <button>搜索</button>
      </form>
    </div>
    <section class="card logbox">
      <div class="logbar">
        <span v-if="results">找到 {{ results.length }} 行{{ results.length >= 1000 ? '（只显示最近 1000 行）' : '' }}</span>
        <template v-else>
          <span class="live" :class="{ paused: paused && conn === 'live', retry: conn === 'retry' || conn === 'connecting', closed: conn === 'closed' }">
            {{ conn === 'connecting' ? '连接中' : conn === 'closed' ? '已断开' : conn === 'retry' ? '重连中' : paused ? 'PAUSED' : 'LIVE' }}
          </span>
          <span class="mono">{{ current?.name }}</span>
          <span>{{ shown.length }} 行</span>
          <button v-if="conn === 'closed'" class="sm" :disabled="loadingSources" @click="loadSources(true)">重新连接</button>
        </template>
        <div class="acts push">
          <button class="sm" :aria-pressed="wrap" title="长行自动换行；关闭后可左右滚动" @click="wrap = !wrap">自动换行</button>
          <button v-if="!isDark" class="sm" :aria-pressed="dark" title="日志区域使用深色背景" @click="dark = !dark">深色</button>
          <button v-if="results" class="sm" @click="back">返回实时日志</button>
          <template v-else>
            <button class="sm" @click="paused = !paused; bottom()">{{ paused ? '继续滚动' : '暂停滚动' }}</button>
            <button class="sm" title="只清空网页当前显示，不删除或修改服务器上的日志文件" :disabled="!lines.length" @click="clear">清空视图</button>
            <a class="btn sm" :href="download" :download="current?.name">下载</a>
          </template>
        </div>
      </div>
      <div ref="box" class="log" :class="{ dark: dark || isDark, nowrap: !wrap }" tabindex="0" aria-label="日志内容" @scroll="scrolled">
        <template v-if="!results">
          <button v-if="start > 0 && !trimmed" class="sm" :disabled="paging" @click="earlier">{{ paging ? '加载中…' : '加载更早的内容' }}</button>
          <div v-if="trimmed" class="mark">只显示最近 {{ MAX }} 行，完整内容请下载</div>
        </template>
        <template v-if="results && hitRe">
          <div v-for="l in shown" :key="l.id" :class="'lv-' + l.lv"><template v-for="(p, i) in parts(l.text)" :key="i"><mark v-if="i % 2" class="hit">{{ p }}</mark><template v-else>{{ p }}</template></template></div>
        </template>
        <div v-for="l in shown" v-else :key="l.id" :class="['lv-' + l.lv, { mark: l.mark }]">{{ l.text }}</div>
        <div v-if="logError && !results" class="lv-error" role="alert">日志加载失败，{{ logError }}</div>
        <div v-else-if="!shown.length" class="mark">{{ results ? '没有匹配的内容' : conn === 'connecting' ? '正在连接日志…' : '暂无内容' }}</div>
      </div>
    </section>
  </template>
</template>
