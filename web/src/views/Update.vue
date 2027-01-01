<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ApiError, call, get, post, q, upload, type Preflight, type Project, type Release, type View } from '../api'
import { bytes, platformName, time } from '../fmt'
import { canSyncCurrent, deployMessage, sameDeployment } from '../projectControls'
import { act, confirm, guardLeave, offline, say, session } from '../state'
import * as A from '../actions'

const props = defineProps<{ v: View }>()
const archiveFormats = 'ZIP、7z、.tar.gz 或 .tgz'
const base = computed(() => `projects/${encodeURIComponent(props.v.id)}/`)
const releases = ref<Release[] | null>(null)
const listError = ref('')
const file = ref<File | null>(null)
const label = ref('')
const progress = ref(-1)
const uploading = computed(() => progress.value >= 0)
const uploadError = ref('')
const lastUpload = ref<Release>()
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
watch([() => props.v.updates, () => props.v.release, () => props.v.releases_rev, () => props.v.update?.status,
  () => props.v.slots?.map(s => s.state).join(), offline], () => {
  if (!offline.value) load()
})

const live = computed(() => props.v.slots?.findIndex(s => s.state === 'live') ?? -1)
const updating = computed(() => props.v.update?.status === 'running')
const draining = computed(() => props.v.slots?.find(s => s.state === 'drain'))
const nodeText = (s: { state: string }) =>
  ({ live: '接收全部新请求', boot: '启动中，还没有接收请求', drain: '处理剩余请求，之后退出', idle: '已启动，还没有接入流量', free: '空闲，下次更新时使用' })[s.state] || ''
const syncText = {
  pending: '尚未同步，切换或回退成功后会自动同步',
  syncing: '正在同步主程序…',
  synced: '上次同步成功',
  failed: '主程序同步失败',
}

function stepClass(i: number) {
  const u = props.v.update!
  if (u.status === 'done' || i < u.step) return 'done'
  if (i === u.step) return u.status === 'failed' ? 'fail' : 'now'
  return ''
}

let sending: AbortController | null = null
let closed = false
onBeforeUnmount(guardLeave(
  () => !!file.value || !!label.value.trim() || uploading.value,
  '离开后会清除已选文件和版本说明。如果文件仍在上传，传输会中断。',
))
onBeforeUnmount(() => {
  closed = true
  sending?.abort()
})

async function send() {
  if (!file.value || sending || offline.value || !session.value?.can_change) return
  uploadError.value = ''
  progress.value = 0
  sending = new AbortController()
  try {
    const r = await upload(base.value + 'releases' + q({ name: file.value.name, label: label.value.trim() }), file.value, p => (progress.value = p), sending.signal)
    if (closed) return
    say(r.reused ? `文件和已有版本“${r.label}”完全相同，没有重复保存` : `已上传 ${r.label}`)
    lastUpload.value = r
    file.value = null
    label.value = ''
    load()
  } catch (e) {
    if (closed) return
    if (e instanceof ApiError && e.status === -1) say('已取消上传，文件和版本说明已保留')
    else uploadError.value = (e as Error).message
  } finally {
    progress.value = -1
    sending = null
  }
}

function selectFile(files: FileList, folder = false) {
  if (uploading.value) return
  // Do not leave a previous file ready to upload after an invalid drop.
  file.value = null
  lastUpload.value = undefined
  uploadError.value = ''
  if (files.length !== 1) uploadError.value = `一次只能上传一个文件。多个文件请先打包为 ${archiveFormats}。`
  else if (folder) uploadError.value = `请先把文件夹打包为 ${archiveFormats}。`
  else if (!files[0].size) uploadError.value = '文件是空的，请重新选择。'
  else if (files[0].size > 2 * 1024 ** 3) uploadError.value = '文件超过 2 GB，请重新选择。'
  else file.value = files[0]
}
function pick(e: Event) {
  const input = e.target as HTMLInputElement
  if (input.files?.length) selectFile(input.files)
  input.value = '' // allow selecting the same file again after a failed upload
}
function drop(e: DragEvent) {
  over.value = false
  const data = e.dataTransfer
  if (!data?.types.includes('Files')) return
  e.preventDefault()
  selectFile(data.files, data.items[0]?.webkitGetAsEntry?.()?.isDirectory)
}
function clearFile() {
  file.value = null
  uploadError.value = ''
  picker.value?.focus()
}

// The first imported program may have no deployment timestamp.
const rollback = (r: Release) => r.state === 'previous' || !!r.deployed
const pending = ref('')
const busy = computed(() => !!pending.value || offline.value || A.pending(props.v) || updating.value)
const canForget = computed(() => !busy.value && !!session.value?.can_change && !!props.v.saved &&
  !props.v.task && props.v.phase !== 'unknown')
const canSync = computed(() => !busy.value && canSyncCurrent(props.v, session.value?.can_change))
const autoRetry = computed(() => props.v.exe_sync?.status === 'failed' && !props.v.exe_sync.manual)
const canRetrySync = computed(() => props.v.updates && !!session.value?.can_change && autoRetry.value &&
  !!props.v.release && props.v.phase !== 'unknown' && !busy.value)
const cannotDeploy = computed(() => busy.value || props.v.pending || !!props.v.task || !!draining.value || props.v.old_overdue ||
  props.v.waiting_child || props.v.phase === 'unknown')

function unchanged(r: Release) {
  const row = releases.value?.find(item => item.id === r.id)
  return row && row.sha256 === r.sha256 && row.label === r.label && row.state === r.state && row.deployed === r.deployed
}

async function submit(key: string, valid: boolean, run: () => Promise<unknown>, message: string) {
  if (closed || busy.value || !valid) {
    say('项目或版本状态已变化，请重新核对后再操作。', true)
    return false
  }
  pending.value = key
  try {
    return await act(run, message)
  } finally {
    pending.value = ''
  }
}

async function deploy(r: Release) {
  if (closed || cannotDeploy.value || r.id === props.v.release || !unchanged(r)) return
  const selected = props.v
  const valid = () => !cannotDeploy.value && sameDeployment(props.v, selected) && !!unchanged(r)
  const path = `${base.value}releases/${encodeURIComponent(r.id)}/`
  let report: Preflight
  pending.value = 'check-' + r.id
  try {
    report = await get<Preflight>(path + 'preflight')
  } catch (e) {
    if (!closed) say((e as Error).message, true)
    return
  } finally {
    pending.value = ''
  }
  if (closed) return
  if (!valid()) {
    say('项目或版本状态已变化，请重新核对后再操作。', true)
    return
  }
  const back = rollback(r)
  if (!(await confirm(`${back ? '回退' : '更新'}到 ${r.label}？`, deployMessage(selected, back, report), back ? '回退' : '开始更新'))) return
  await submit('deploy-' + r.id, valid(), () => post(path + 'deploy'), `已请求${back ? '回退' : '更新'}到 ${r.label}`)
}

async function retrySync() {
  const { release, label } = props.v
  if (!release || !canRetrySync.value) return
  const text = `将用版本“${label || release}”覆盖原路径的主程序。原配置和依赖文件保持不变。`
  if (!(await confirm('重试同步主程序？', text, '重试同步', true))) return
  const valid = canRetrySync.value && release === props.v.release
  await submit('sync-exe', valid, () => post(`${base.value}releases/${encodeURIComponent(release)}/sync-exe`), '已请求重新同步主程序')
}

async function syncCurrent() {
  const selected = props.v
  const { id, release, label, pid, started } = selected
  if (!release || !canSync.value) return
  const valid = () => canSyncCurrent(props.v, session.value?.can_change, selected)
  let project: Project
  pending.value = 'sync-target'
  try {
    project = await get<Project>(`projects/${encodeURIComponent(id)}`)
  } catch (e) {
    if (!closed) say((e as Error).message, true)
    return
  } finally {
    pending.value = ''
  }
  if (closed) return
  if (busy.value || !valid() || project.id !== id || !project.update.enabled || !project.update.sync_exe || !project.exe) {
    say('项目或版本状态已变化，请重新核对后再操作。', true)
    return
  }
  const exe = project.exe
  const text = `将用当前运行的版本“${label || release}”覆盖以下路径的主程序，文件不存在时会创建。\n${exe}\n\n只复制主程序，保留配置和依赖文件。网站不会重启或切换版本。`
  const title = selected.exe_sync?.status === 'failed' ? '重试同步当前版本？' : '立即同步当前版本？'
  if (!(await confirm(title, text, '确认覆盖', true))) return
  await submit('sync-current', valid(), () => post(`${base.value}releases/${encodeURIComponent(release)}/sync-current`, { exe, pid, started }), '已请求同步当前版本')
}

async function remove(r: Release) {
  if (!(await confirm(`删除版本 ${r.label}？`, '只删除 LPanel 保存的这个历史版本副本，不影响正在运行的程序。删除后不能再切换到它。', '删除', true))) return
  const valid = !!session.value?.can_change && !r.state && r.id !== props.v.release && !!unchanged(r)
  if (await submit('delete-' + r.id, valid, () => call('DELETE', `${base.value}releases/${r.id}`), '已删除')) {
    releases.value = releases.value?.filter(item => item.id !== r.id) ?? null
    load()
  }
}

async function forget() {
  const { id, saved } = props.v
  const text = `当前标识：${saved}\n仅在有意更换数据源（如 Redis 实例）时清除。当前进程会继续运行，健康检查不会再写回标识。\n请确认新的连接配置已保存。下次启动项目或切换版本时，面板不会传入旧标识，检查通过后会记录新标识。`
  if (!(await confirm('清除数据标识？', text, '清除', true))) return
  const valid = canForget.value && id === props.v.id && saved === props.v.saved
  await submit('forget', valid, () => post(base.value + 'forget'), '已清除数据标识')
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
watch(flow, (element, _, onCleanup) => {
  if (!element) return
  const ro = new ResizeObserver(draw)
  ro.observe(element)
  onCleanup(() => ro.disconnect())
}, { flush: 'post' })
watch(() => props.v.slots?.map(s => s.state).join(), () => nextTick(draw))
</script>

<template>
  <div v-if="v.updates && v.old_overdue" class="note bad head">
    <span>版本“{{ draining?.label || draining?.port }}”没有按时退出{{ v.old_inflight ? `（还有 ${v.old_inflight} 个请求）` : '' }}。可以继续等待，强制结束可能中断请求。</span>
    <button class="danger push" :disabled="offline || A.pending(v) || !draining?.pid || v.phase === 'unknown'" @click="A.kill(v, true)">强制结束待退出版本</button>
  </div>
  <div v-else-if="v.updates && draining" class="note off" role="status">正在等待版本“{{ draining.label || draining.port }}”退出{{ v.old_inflight ? `，还有 ${v.old_inflight} 个 HTTP 请求正在处理` : '' }}。退出后可再次更新。</div>
  <div v-if="v.updates && v.health_type !== 'http'" class="note warn">当前只检查端口能否连接，即使网站返回错误也可能通过。可在项目设置中改用网页检查。</div>
  <div v-if="v.updates && v.pid && !v.routed && !v.task && !v.pending" class="note warn">当前版本还没有接入流量入口，面板会在下一次检查通过后接入。</div>

  <section v-if="v.updates" class="card">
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

  <div class="two" :style="{ marginTop: v.updates ? '18px' : undefined }">
    <section class="card pad">
      <template v-if="v.update">
        <div class="head">
          <div>
            <p class="eyebrow">最近一次更新<em>Update</em></p>
            <h2 v-if="updating && v.update.message" style="margin-top:4px">正在恢复更新前的状态</h2>
            <h2 v-else style="margin-top:4px">{{ updating ? `正在更新到 ${v.update.label}` : v.update.status === 'done' ? `已切换到 ${v.update.label}` : `更新到 ${v.update.label} 失败` }}</h2>
          </div>
          <button v-if="v.update.status === 'running' && v.task?.cancel" class="push" :disabled="offline || A.pending(v)" @click="A.cancel(v)">取消</button>
        </div>
        <ol class="steps">
          <li v-for="(t, i) in v.update.steps" :key="i" :class="stepClass(i)">{{ t }}</li>
        </ol>
        <p v-if="v.update.message && !updating" class="note bad" role="status" style="margin:14px 0 0">{{ v.update.message }}</p>
      </template>
      <template v-else>
        <p class="eyebrow">{{ v.updates ? '平滑更新' : '重启更新' }}<em>Update</em></p>
        <p v-if="v.updates" class="s" style="margin-top:10px">新版连续 3 次通过检查后才接收新请求。切换后复核失败时自动回退。</p>
        <p v-else class="s" style="margin-top:10px">上传不会影响当前程序。选好版本并确认后，面板会先停止旧版，再启动新版。新版启动或检查失败时自动回退。</p>
      </template>
      <form v-if="session?.can_change" class="drop" :inert="A.pending(v)" :class="{ over: over && !uploading }" @submit.prevent="send"
        @dragover.prevent="over = !!$event.dataTransfer?.types.includes('Files')" @dragleave.self="over = false" @drop="drop">
        <h3>上传新版本<em>Upload</em></h3>
        <p v-if="session.platform" class="s">服务器平台 <b>{{ platformName(session.platform) }}</b>。上传时会检查程序的系统和处理器架构。</p>
        <div class="file">
          <input id="up-file" ref="picker" type="file" :disabled="uploading" aria-describedby="up-name up-hint" @change="pick">
          <label for="up-file">{{ file ? '更换文件' : '选择文件' }}</label>
          <span id="up-name" class="name" :class="{ s: !file }" role="status">{{ file ? `${file.name}（${bytes(file.size)}）` : '或把文件拖到这里' }}</span>
          <button v-if="file && !uploading" type="button" class="sm" @click="clearFile">清空选择</button>
        </div>
        <small id="up-hint">支持单个程序文件、{{ archiveFormats }}，最大 2 GB。压缩包请勿加密或分卷。上传后请在版本列表里切换。<br>
          单文件自动改为登记名。压缩包根目录或唯一顶层文件夹内优先使用同名程序，只有一个可识别的主程序时也可自动改名。该层没有主程序时，会在 bin/ 中匹配登记名或带当前平台后缀的文件名，仅导入 bin/ 里的内容。</small>
        <p v-if="uploadError" class="note bad" role="alert">{{ uploadError }}</p>
        <input v-model="label" :disabled="uploading" placeholder="版本说明，例如 v1.0.17（可不填）" aria-label="版本说明">
        <div v-if="uploading" class="progress" role="progressbar" aria-label="上传进度" :aria-valuenow="Math.round(progress * 100)"><i :style="{ width: progress * 100 + '%' }"></i></div>
        <div class="btns">
          <button type="submit" class="main" :disabled="!file || uploading || offline">{{ uploading ? (progress < 1 ? `上传中 ${Math.round(progress * 100)}%` : '正在校验…') : uploadError && file ? '重新上传' : '上传' }}</button>
          <button v-if="uploading && progress < 1" type="button" @click="sending?.abort()">取消上传</button>
        </div>
      </form>
      <p v-else class="note off" style="margin:18px 0 0">上传新版本需要在服务器本机操作，或在 config.toml 中开启 allow_remote_changes。下面已上传的版本可以远程切换。</p>
    </section>
    <section class="card pad">
      <div class="head">
        <p class="eyebrow">对使用者的影响<em>Impact</em></p>
        <span class="pill cn push">{{ v.updates ? '平滑更新' : '重启更新' }}</span>
      </div>
      <dl>
        <template v-if="v.updates">
          <dt>HTTP 请求</dt><dd>切换和切回时都等待已有请求完成{{ v.drain_timeout ? `，下次更新最多等 ${v.drain_timeout} 秒` : '' }}。超时仍可能中断。</dd>
          <dt>WebSocket</dt><dd>程序退出时连接可能断开，需客户端重连</dd>
        </template>
        <template v-else>
          <dt>服务中断</dt><dd>更新和回退都会短暂中断服务，已有连接可能断开。</dd>
          <dt>新版检查</dt>
          <dd>{{ v.health_type === 'http' ? '按项目的 HTTP 健康检查验证响应。' : v.health_type === 'tcp' ? '按项目的 TCP 健康检查验证端口。' : '仅检查进程能否持续运行。网站建议开启 HTTP 健康检查。' }}</dd>
          <dt>失败回退</dt><dd>启动或检查失败时自动回退并尝试重启旧版。更新前已停止的项目会恢复停止状态。</dd>
          <dt>启动位置</dt><dd>首次更新前使用原程序。更新成功后从版本目录启动，工作目录保持不变。</dd>
        </template>
        <dt>其他服务</dt><dd>不重启、不改配置（如 Redis）</dd>
        <template v-if="v.updates && v.exe_sync">
          <dt>原程序同步</dt>
          <dd role="status">
            <div class="head">
              <span :class="{ 'st warn': v.exe_sync.status === 'failed' }">{{ syncText[v.exe_sync.status] }}</span>
              <button v-if="session?.can_change && !autoRetry" class="sm" :disabled="!canSync" @click="syncCurrent">
                {{ pending === 'sync-target' ? '读取路径…' : pending === 'sync-current' ? '提交中…' : v.exe_sync.status === 'failed' ? '重试同步' : '立即同步当前版本' }}
              </button>
            </div>
            <template v-if="v.exe_sync.status === 'failed'">
              <div v-if="v.exe_sync.message">{{ v.exe_sync.message }}</div>
              <small>当前运行不受影响。</small>
              <button v-if="session?.can_change && autoRetry" class="sm" :disabled="!canRetrySync" @click="retrySync">{{ pending === 'sync-exe' ? '提交中…' : '重试同步' }}</button>
            </template>
            <small v-if="session?.can_change && !autoRetry && !v.exe_sync.can_sync && v.exe_sync.status !== 'syncing'">当前版本正常接收请求且没有更新任务时才能立即同步。</small>
          </dd>
        </template>
        <dt>数据标识</dt>
        <dd>
          <span v-if="v.saved"><span class="mono">{{ v.saved }}</span>，新版必须一致才会切换
            <button v-if="session?.can_change" class="link s" style="margin-inline-start:8px" :disabled="!canForget" @click="forget">{{ pending === 'forget' ? '清除中…' : '清除' }}</button></span>
          <span v-else-if="v.mark_cleared" class="s" role="status">已清除。重启项目或切换版本后，面板会从新进程的健康检查中记录标识。</span>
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
            <div class="head" style="gap:8px">
              <b>{{ r.label }}</b>
              <span v-if="r.state" class="pill cn" :class="stateName[r.state]?.[1]">{{ stateName[r.state]?.[0] || r.state }}</span>
              <span v-if="lastUpload?.id === r.id" class="pill cn gold">{{ lastUpload.reused ? '已复用' : '刚上传' }}</span>
            </div>
            <div class="sub">{{ r.file }} · {{ r.platform ? platformName(r.platform) : '未记录平台，切换前会检查' }}</div>
          </td>
          <td data-l="上传" class="num">{{ time(r.created) }}</td>
          <td data-l="大小" class="num">{{ bytes(r.size) }}</td>
          <td data-l="SHA256" class="mono" :title="r.sha256">{{ r.sha256.slice(0, 12) }}</td>
          <td class="wide">
            <div class="acts">
              <button v-if="r.id !== v.release" class="sm" :disabled="cannotDeploy" @click="deploy(r)">{{ pending === 'check-' + r.id ? '检查中…' : pending === 'deploy-' + r.id ? '提交中…' : rollback(r) ? '回退到这个版本' : '切换到这个版本' }}</button>
              <button v-if="session?.can_change && !r.state && r.id !== v.release" class="sm danger" :disabled="busy" @click="remove(r)">{{ pending === 'delete-' + r.id ? '删除中…' : '删除' }}</button>
            </div>
          </td>
        </tr>
        <tr v-if="!releases.length"><td colspan="5" class="wide s">还没有版本。{{ v.updates ? '第一次启动时会自动导入当前程序作为第一个版本。' : '上传后可在这里切换和回退版本。首次更新时会将可用的原主程序保存为历史版本。' }}</td></tr>
      </tbody>
    </table>
  </section>
</template>

<style scoped>
.drop{margin-top:18px;grid-template-columns:minmax(0,1fr)}
.drop .note{margin:0}
.file .name{flex:1 1 140px}
.file input:disabled + label{cursor:default;opacity:.55}
.head,h2,.steps{overflow-wrap:anywhere}
@media(max-width:820px){
  .file label{min-height:44px}
  .drop{padding:14px}
}
</style>
