<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ApiError, call, get, post, q, upload, type Release, type View } from '../api'
import { bytes, platformName, time } from '../fmt'
import { act, confirm, offline, say, session } from '../state'
import * as A from '../actions'

const props = defineProps<{ v: View }>()
const base = computed(() => `projects/${encodeURIComponent(props.v.id)}/`)
const releases = ref<Release[] | null>(null)
const listError = ref('')
const file = ref<File | null>(null)
const label = ref('')
const progress = ref(-1)
const uploadError = ref('')
const over = ref(false)
const flow = ref<HTMLElement>()
const picker = ref<HTMLInputElement>()
const wires = ref('')

let request = 0
async function load() {
  const mine = ++request
  listError.value = ''
  try {
    const list = await get<Release[]>(base.value + 'releases')
    if (mine === request) releases.value = list
  } catch (e) {
    if (mine !== request) return
    releases.value = null
    listError.value = (e as Error).message
  }
}
load()
// Watch individual values. Every status snapshot replaces the whole view.
watch([() => props.v.release, () => props.v.releases_rev, () => props.v.update?.status,
  () => props.v.slots?.map(s => s.state).join(), offline], () => {
  if (!offline.value) load()
})

const live = computed(() => props.v.slots?.findIndex(s => s.state === 'live') ?? -1)
const updating = computed(() => props.v.update?.status === 'running')
const draining = computed(() => props.v.slots?.find(s => s.state === 'drain'))
const nodeText = (s: { state: string }) =>
  ({ live: '接收全部新请求', boot: '启动中，还没有接收请求', drain: '处理剩余请求，之后退出', idle: '已启动，还没有接入流量', free: '空闲，下次更新时使用' })[s.state] || ''

function stepClass(i: number) {
  const u = props.v.update!
  if (u.status === 'done' || i < u.step) return 'done'
  if (i === u.step) return u.status === 'failed' ? 'fail' : 'now'
  return ''
}

let sending: AbortController | null = null
async function send() {
  if (!file.value) return
  uploadError.value = ''
  progress.value = 0
  sending = new AbortController()
  try {
    const r = await upload(base.value + 'releases' + q({ name: file.value.name, label: label.value.trim() }), file.value, p => (progress.value = p), sending.signal)
    say(r.reused ? `文件和已有版本“${r.label}”完全相同，没有重复保存` : `已上传 ${r.label}`)
    file.value = null
    label.value = ''
    if (picker.value) picker.value.value = ''
    await load()
  } catch (e) {
    if (e instanceof ApiError && e.status === -1) say(e.message)
    else uploadError.value = (e as Error).message
  } finally {
    progress.value = -1
    sending = null
  }
}
onBeforeUnmount(() => sending?.abort())

function pick(e: Event) {
  uploadError.value = ''
  file.value = (e.target as HTMLInputElement).files?.[0] || null
}
function drop(e: DragEvent) {
  over.value = false
  if (progress.value >= 0) return
  uploadError.value = ''
  const f = e.dataTransfer?.files?.[0]
  if (f) file.value = f
}

// The first imported program may have no deployment timestamp.
const rollback = (r: Release) => r.state === 'previous' || !!r.deployed

async function deploy(r: Release) {
  const back = rollback(r)
  const running = !!props.v.pid
  const text = running
    ? '目标版本通过检查后才开始接收新请求。切换后如果复核失败，面板会尝试切回原版本。\n耗时过长的请求和 WebSocket 连接可能中断。'
    : '项目没有运行，会直接用这个版本启动。'
  const extra = back ? '\n回退只更换程序，不会撤销数据库或配置的变更。' : ''
  if (!(await confirm(`${back ? '回退' : '更新'}到 ${r.label}？`, text + extra, back ? '回退' : '开始更新'))) return
  await act(() => post(`${base.value}releases/${r.id}/deploy`))
}

async function remove(r: Release) {
  if (!(await confirm(`删除版本 ${r.label}？`, '只删除 LPanel 保存的这个历史版本副本，不影响正在运行的程序。删除后不能再切换到它。', '删除', true))) return
  if (await act(() => call('DELETE', `${base.value}releases/${r.id}`), '已删除')) load()
}

async function forget() {
  if (!(await confirm('清除数据标识？', `当前标识：${props.v.saved}\n只有在你有意更换了数据源（例如换了 Redis 实例）时才需要清除。清除后，下一次启动的版本会成为新的标识。`, '清除', true))) return
  await act(() => post(base.value + 'forget'), '已清除')
}

const stateName: Record<string, [string, string]> = { current: ['当前', 'green'], previous: ['上一版', 'blue'], busy: ['使用中', 'amber'] }

// The lines between the boxes follow the layout, which changes with the window.
function draw() {
  const f = flow.value
  if (!f) return
  const o = f.getBoundingClientRect()
  const r = (id: string) => {
    const b = f.querySelector('#' + id)!.getBoundingClientRect()
    return { l: b.left - o.left, r: b.right - o.left, t: b.top - o.top, b: b.bottom - o.top, x: (b.left + b.right) / 2 - o.left, y: (b.top + b.bottom) / 2 - o.top }
  }
  const down = matchMedia('(max-width: 820px)').matches // the same switch as the stylesheet
  type Box = ReturnType<typeof r>
  const link = (p: Box, t: Box) => {
    if (down) {
      const m = (p.b + t.t) / 2
      return `M${p.x} ${p.b}C${p.x} ${m} ${t.x} ${m} ${t.x} ${t.t}`
    }
    const m = (p.r + t.l) / 2
    return `M${p.r} ${p.y}C${m} ${p.y} ${m} ${t.y} ${t.l} ${t.y}`
  }
  const line = (d: string, on: boolean) => (on ? `<path class="wire on" d="${d}"/><path class="wire run" d="${d}"/>` : `<path class="wire" d="${d}"/>`)
  const a = r('n0'), g = r('n1')
  const slots = (props.v.slots || []).map((s, i) => line(link(g, r('s' + i)), s.state === 'live'))
  wires.value = `<g fill="none">${line(link(a, g), live.value >= 0)}${slots.join('')}</g>`
}
let ro: ResizeObserver | undefined
onMounted(() => {
  ro = new ResizeObserver(draw)
  if (flow.value) ro.observe(flow.value)
})
onBeforeUnmount(() => ro?.disconnect())
watch(() => props.v.slots?.map(s => s.state).join(), () => nextTick(draw))
</script>

<template>
  <div v-if="v.old_overdue" class="note bad head">
    <span>版本“{{ draining?.label || draining?.port }}”没有按时退出{{ v.old_inflight ? `（还有 ${v.old_inflight} 个请求）` : '' }}。可以继续等待，强制结束可能中断请求。</span>
    <button class="danger push" @click="A.kill(v, true)">强制结束待退出版本</button>
  </div>
  <div v-else-if="draining" class="note off" role="status">正在等待版本“{{ draining.label || draining.port }}”退出{{ v.old_inflight ? `，还有 ${v.old_inflight} 个 HTTP 请求正在处理` : '' }}。退出后可再次更新。</div>
  <div v-if="v.health_type !== 'http'" class="note warn">当前只检查端口能否连接，即使网站返回错误也可能通过。可在项目设置中改用网页检查。</div>
  <div v-if="v.pid && !v.routed && !v.task" class="note warn">当前版本还没有接入流量入口，面板会在下一次检查通过后接入。</div>

  <section class="card">
    <div class="card-head">
      <p class="eyebrow">流量路径<em>Traffic</em></p>
      <span v-if="live >= 0" class="pill gold push">Live · {{ v.slots![live].port }}</span>
      <span v-else class="pill push">No target</span>
    </div>
    <div ref="flow" class="flow">
      <svg aria-hidden="true" v-html="wires"></svg>
      <div id="n0" class="node n1"><b>客户端</b><span class="sub">CLIENT</span><small>访问地址不变，不需要改任何设置</small></div>
      <div id="n1" class="node n2"><b>流量入口</b><span class="sub">GATE · :{{ v.port }}</span><small>更新时不重启</small></div>
      <div v-for="(s, i) in v.slots" :id="'s' + i" :key="i" class="node" :class="{ live: s.state === 'live', empty: s.state === 'free' }">
        <b>{{ s.state === 'free' ? '空闲' : s.label || '当前版本' }}</b>
        <span class="sub">PORT {{ s.port }}{{ s.pid ? ` · PID ${s.pid}` : '' }}</span>
        <small>{{ nodeText(s) }}</small>
      </div>
    </div>
  </section>

  <div class="two" style="margin-top:18px">
    <section class="card pad">
      <template v-if="v.update">
        <div class="head">
          <div>
            <p class="eyebrow">最近一次更新<em>Rollout</em></p>
            <h2 style="margin-top:4px">{{ v.update.status === 'running' ? `正在更新到 ${v.update.label}` : v.update.status === 'done' ? `已切换到 ${v.update.label}` : `更新到 ${v.update.label} 失败` }}</h2>
          </div>
          <button v-if="v.task?.cancel" class="push" @click="A.cancel(v)">取消</button>
        </div>
        <ol class="steps">
          <li v-for="(t, i) in v.update.steps" :key="i" :class="stepClass(i)">{{ t }}</li>
        </ol>
        <p v-if="v.update.message" class="note bad" style="margin:14px 0 0">{{ v.update.message }}</p>
      </template>
      <template v-else>
        <p class="eyebrow">更新方式<em>Rollout</em></p>
        <p class="s" style="margin-top:10px">新版连续 3 次通过检查后才接收新请求。如果切换后的复核失败，面板会尝试切回原版本。</p>
      </template>
      <div v-if="session?.can_change" class="drop" :class="{ over }" style="margin-top:18px" @dragover.prevent="over = true" @dragleave="over = false" @drop.prevent="drop">
        <h3>上传新版本<em>Upload</em></h3>
        <p v-if="session.platform" class="s">服务器平台 <b>{{ platformName(session.platform) }}</b>。上传时会检查程序的系统和处理器架构。</p>
        <div class="file">
          <input id="up-file" ref="picker" type="file" :disabled="progress >= 0" @change="pick">
          <label for="up-file">选择文件</label>
          <span class="name" :class="{ s: !file }">{{ file ? `${file.name}（${bytes(file.size)}）` : '或把文件拖到这里' }}</span>
        </div>
        <small>支持单个程序文件或包含它的 .zip。上传后在版本列表里点切换，正在运行的服务才会更新。</small>
        <p v-if="uploadError" class="note bad" role="alert">{{ uploadError }}</p>
        <input v-model="label" placeholder="版本说明，例如 v1.0.17（可不填）" aria-label="版本说明">
        <div v-if="progress >= 0" class="progress"><i :style="{ width: progress * 100 + '%' }"></i></div>
        <div class="btns">
          <button class="main" :disabled="!file || progress >= 0" @click="send">{{ progress >= 0 ? (progress < 1 ? `上传中 ${Math.round(progress * 100)}%` : '正在校验…') : '上传' }}</button>
          <button v-if="progress >= 0 && progress < 1" @click="sending?.abort()">取消上传</button>
        </div>
      </div>
      <p v-else class="note off" style="margin:18px 0 0">上传新版本需要在服务器本机操作，或在 config.toml 中开启 allow_remote_changes。下面已上传的版本可以远程切换。</p>
    </section>
    <section class="card pad">
      <p class="eyebrow">对使用者的影响<em>Impact</em></p>
      <dl>
        <dt>HTTP 请求</dt><dd>切换和切回时都等待已有请求完成{{ v.drain_timeout ? `，下次更新最多等 ${v.drain_timeout} 秒` : '' }}。超时仍可能中断。</dd>
        <dt>WebSocket</dt><dd>程序退出时连接可能断开，需客户端重连</dd>
        <dt>其他服务</dt><dd>不重启、不改配置（如 Redis）</dd>
        <dt>数据标识</dt>
        <dd>
          <span v-if="v.saved"><span class="mono">{{ v.saved }}</span>，新版必须一致才会切换
            <button v-if="session?.can_change" class="link s" style="margin-inline-start:8px" @click="forget">清除</button></span>
          <span v-else class="s">未记录{{ v.health_type === 'http' ? '' : '（需要 HTTP 检查）' }}</span>
        </dd>
      </dl>
    </section>
  </div>

  <section class="card" style="margin-top:18px">
    <div class="card-head">
      <h2>版本<em>Releases</em></h2>
      <span v-if="releases" class="s">共 {{ releases.length }} 个</span>
      <span v-else-if="!listError" class="s">加载中…</span>
    </div>
    <div v-if="listError" class="note bad head" role="alert">
      <span>版本列表加载失败，{{ listError }}</span>
      <button class="sm push" @click="load">重试</button>
    </div>
    <table v-if="releases" class="stack">
      <thead><tr><th>版本</th><th>上传时间</th><th>大小</th><th>校验值</th><th></th></tr></thead>
      <tbody>
        <tr v-for="r in releases" :key="r.id">
          <td class="wide">
            <div class="head" style="gap:8px"><b>{{ r.label }}</b><span v-if="r.state" class="pill cn" :class="stateName[r.state]?.[1]">{{ stateName[r.state]?.[0] || r.state }}</span></div>
            <div class="sub">{{ r.file }} · {{ r.platform ? platformName(r.platform) : '未记录平台，切换前会检查' }}</div>
          </td>
          <td data-l="上传" class="num">{{ time(r.created) }}</td>
          <td data-l="大小" class="num">{{ bytes(r.size) }}</td>
          <td data-l="SHA256" class="mono" :title="r.sha256">{{ r.sha256.slice(0, 12) }}</td>
          <td class="wide">
            <div class="acts">
              <button v-if="r.id !== v.release" class="sm" :disabled="updating || !!v.task || v.old_overdue" @click="deploy(r)">{{ rollback(r) ? '回退到这个版本' : '切换到这个版本' }}</button>
              <button v-if="session?.can_change && !r.state" class="sm danger" :disabled="updating" @click="remove(r)">删除</button>
            </div>
          </td>
        </tr>
        <tr v-if="!releases.length"><td colspan="5" class="s">还没有版本。第一次启动时会自动导入当前程序作为第一个版本。</td></tr>
      </tbody>
    </table>
  </section>
</template>
