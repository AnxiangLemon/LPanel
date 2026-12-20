<script setup lang="ts">
import { computed, ref, onMounted, onBeforeUnmount } from 'vue'
import { snap, session, go, usePanelClock, projectList as selection, latestActivity as latest, asking } from '../state'
import { bytes, pct, since, needsAttention, projectProblem, status, time, modeName, modeTone } from '../fmt'
import { get, type Entry, type View } from '../api'
import Badge from '../parts/Badge.vue'
import PortConflict from '../parts/PortConflict.vue'
import Seg from '../parts/Seg.vue'
import Pick from '../parts/Pick.vue'
import ProjectActions from '../parts/ProjectActions.vue'
import { findProjects, sortOptions, sortProjects } from '../projectList'

const now = usePanelClock()
let closed = false
let fetching = false
async function loadLatest() {
  if (fetching) return
  fetching = true
  const rows = await get<Entry[]>('audit?limit=1').catch(() => null)
  if (!closed && rows && session.value?.authed) latest.value = rows[0] || null
  fetching = false
}
loadLatest()
const feed = setInterval(loadLatest, 10000)
onBeforeUnmount(() => { closed = true; clearInterval(feed) })

const list = computed(() => snap.value?.projects || [])
const isUp = (v: View) => ['running', 'online'].includes(v.phase)
const bad = computed(() => list.value.filter(needsAttention).length)
const up = computed(() => list.value.filter(isUp).length)
const healthy = computed(() => list.value.filter(v => isUp(v) && !needsAttention(v)).length)
const rate = computed(() => (list.value.length ? Math.round((up.value / list.value.length) * 100) : 0))
const modes = computed(() =>
  (['guard', 'manual', 'watch'] as const)
    .map(m => [modeName[m], list.value.filter(v => v.mode === m).length] as const)
    .filter(([, n]) => n)
    .map(([k, n]) => `${k} ${n}`)
    .join(' · '),
)

const input = ref<HTMLInputElement>()
const matching = computed(() => findProjects(list.value, selection.query))
const stopped = (v: View) => v.phase === 'stopped'
const predicates: Record<string, (v: View) => boolean> = { up: isUp, bad: needsAttention, stopped }
const filters = computed(() => [
  { value: 'all', label: '全部', count: matching.value.length },
  { value: 'up', label: '运行中', count: matching.value.filter(isUp).length },
  { value: 'stopped', label: '已停止', count: matching.value.filter(stopped).length },
  { value: 'bad', label: '需处理', count: matching.value.filter(needsAttention).length },
])
const shown = computed(() => {
  const accept = predicates[selection.filter]
  return sortProjects(accept ? matching.value.filter(accept) : matching.value, selection.sort, needsAttention)
})
function resetFilter() {
  selection.query = ''
  selection.filter = 'all'
  input.value?.focus()
}
function shortcut(e: KeyboardEvent) {
  if (e.key !== '/' || e.defaultPrevented || e.ctrlKey || e.altKey || e.metaKey || e.isComposing || asking.value || !input.value) return
  if (e.target instanceof HTMLElement && (e.target.isContentEditable || e.target.closest('input, textarea, select, .pick.open'))) return
  e.preventDefault()
  input.value.focus()
  input.value.select()
}
function openOnlyMatch(e: KeyboardEvent) {
  if (!e.isComposing && selection.query.trim() && shown.value.length === 1) go('p/' + shown.value[0].id)
}
const screen = window.matchMedia('(max-width: 820px)')
function overviewPref() { return screen.matches ? 'lp.stats.mobile' : 'lp.stats.desktop' }
function statsVisible() {
  const saved = localStorage.getItem(overviewPref())
  return saved == null ? !screen.matches : saved === 'open'
}
const expanded = ref(statsVisible())
function resize() { expanded.value = statsVisible() }
function toggleStats() {
  expanded.value = !expanded.value
  localStorage.setItem(overviewPref(), expanded.value ? 'open' : 'closed')
}
onMounted(() => {
  window.addEventListener('keydown', shortcut)
  screen.addEventListener('change', resize)
})
onBeforeUnmount(() => {
  window.removeEventListener('keydown', shortcut)
  screen.removeEventListener('change', resize)
})

const sys = computed(() => snap.value?.system)
const memPct = computed(() => (sys.value?.mem_total ? (sys.value.mem_used / sys.value.mem_total) * 100 : null))
const diskPct = computed(() => (sys.value?.disk_total ? (sys.value.disk_used / sys.value.disk_total) * 100 : null))
const width = (n: number | null | undefined) => ({ width: Math.min(100, n || 0) + '%' })

const sub = (v: View) => [v.label, v.pid ? 'PID ' + v.pid : '', v.port ? ':' + v.port : ''].filter(Boolean).join(' · ') || '未运行'
const projectName = (id?: string) => (id ? list.value.find(p => p.id === id)?.name || id : '')

</script>

<template>
  <div class="page-head home-head">
    <div>
      <p class="eyebrow">项目总览<em>Overview</em></p>
      <h1>{{ !snap ? '加载中' : bad ? `${bad} 个项目需要处理` : !list.length ? '还没有项目' : up === list.length ? '全部项目运行中' : `${up} / ${list.length} 个项目运行中` }}</h1>
    </div>
    <button class="sm push toggle-stats" :aria-expanded="expanded" aria-controls="system-stats" @click="toggleStats">
      {{ expanded ? '收起概览' : '展开概览' }}
      <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><path d="m3 6 5 5 5-5" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"/></svg>
    </button>
  </div>

  <div v-show="expanded" id="system-stats" class="stats num">
    <section class="card stat lead-stat accent">
      <div class="top">
        <p class="eyebrow">项目<em>Projects</em></p>
        <span v-if="list.length" class="pill" :class="bad ? 'amber' : 'green'">{{ rate }}% 运行中</span>
      </div>
      <div class="big">{{ up }}<span> / {{ list.length }}</span></div>
      <div class="meter" role="img" :aria-label="`${healthy} 个正常，${bad} 个需要处理，${list.length - healthy - bad} 个未运行`">
        <i v-if="healthy" class="ok" :style="{ flex: healthy }"></i>
        <i v-if="bad" class="warn" :style="{ flex: bad }"></i>
        <i v-if="list.length - healthy - bad > 0" class="off" :style="{ flex: list.length - healthy - bad }"></i>
        <i v-if="!list.length" class="off" style="flex:1"></i>
      </div>
      <div class="foot">
        <span>{{ modes || '暂无项目' }}</span>
      </div>
    </section>
    <section class="card stat">
      <p class="eyebrow">处理器<em>CPU</em></p>
      <div class="big">{{ pct(sys?.cpu) }}</div>
      <div class="meter"><i :class="{ hi: (sys?.cpu || 0) > 85 }" :style="width(sys?.cpu)"></i></div>
      <div class="foot"><span>整机占用</span></div>
    </section>
    <section class="card stat">
      <p class="eyebrow">内存<em>Memory</em></p>
      <div class="big">{{ sys ? bytes(sys.mem_used) : '—' }}</div>
      <div class="meter"><i :class="{ hi: (memPct || 0) > 85 }" :style="width(memPct)"></i></div>
      <div class="foot"><span>共 {{ sys ? bytes(sys.mem_total, 0) : '—' }}</span><span>{{ pct(memPct) }}</span></div>
    </section>
    <section class="card stat">
      <p class="eyebrow">磁盘<em>Disk</em></p>
      <div class="big">{{ pct(diskPct) }}</div>
      <div class="meter"><i :class="{ hi: (diskPct || 0) > 90 }" :style="width(diskPct)"></i></div>
      <div class="foot"><span>面板所在盘</span><span v-if="sys">{{ bytes(sys.disk_used, 0) }} / {{ bytes(sys.disk_total, 0) }}</span></div>
    </section>
    <section class="card stat">
      <p class="eyebrow">网络<em>Network</em></p>
      <div class="big">{{ sys ? bytes(sys.net_in + sys.net_out) : '—' }}<small v-if="sys">/s</small></div>
      <div class="foot" style="margin-top:auto">
        <span class="net-in">↓ {{ sys ? bytes(sys.net_in) + '/s' : '—' }}</span>
        <span class="net-out">↑ {{ sys ? bytes(sys.net_out) + '/s' : '—' }}</span>
      </div>
    </section>
  </div>

  <section class="card">
    <div class="card-head list-toolbar">
      <h2>项目列表<em>Projects</em></h2>
      <template v-if="list.length">
        <Seg v-model="selection.filter" :options="filters" label="筛选项目" />
        <div class="list-find">
          <div class="project-search">
            <svg width="17" height="17" viewBox="0 0 20 20" stroke="currentColor" stroke-width="1.7" fill="none" aria-hidden="true"><circle cx="8" cy="8" r="5.8"/><path d="m12.3 12.3 5 5" stroke-linecap="round"/></svg>
            <input ref="input" v-model="selection.query" type="search" placeholder="名称、端口或 PID" aria-label="搜索项目" aria-keyshortcuts="/" autocomplete="off"
              title="按名称、版本、端口或 PID 搜索。按 / 聚焦，只有一个结果时按回车打开。" @keydown.enter="openOnlyMatch">
            <kbd v-if="!selection.query">/</kbd>
          </div>
          <Pick v-model="selection.sort" :options="sortOptions" label="项目排序" />
        </div>
      </template>
      <button class="main add-project" :disabled="!session?.can_change" :title="session?.can_change ? '' : '远程变更未开启，请在服务器本机添加'" @click="go('new')">添加项目</button>
    </div>
    <div v-if="list.length && (selection.query.trim() || selection.filter !== 'all')" class="filtered">
      <span role="status">显示 {{ shown.length }} / {{ list.length }} 个项目</span>
      <button class="link more" @click="resetFilter">清除筛选</button>
    </div>
    <p v-if="!snap" class="pad s">加载中…</p>
    <div v-else-if="!list.length" class="empty-state">
      <div class="empty-ico" aria-hidden="true">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="6" rx="2" /><rect x="3" y="14" width="18" height="6" rx="2" /><circle cx="7.5" cy="7" r="1" fill="currentColor" /><circle cx="7.5" cy="17" r="1" fill="currentColor" /></svg>
      </div>
      <h3>还没有登记任何项目</h3>
      <p class="s">填写名称和可执行文件即可开始自动守护。已经在运行、不想让面板启停的程序（如 Redis），选择“只看不动”。</p>
      <button v-if="session?.can_change" class="main" @click="go('new')">添加第一个项目</button>
    </div>
    <div v-else-if="!shown.length" class="empty-state">
      <h3>没有符合条件的项目</h3>
      <p class="s">{{ matching.length ? '当前状态下没有匹配项目，可以切换到“全部”。' : '请检查项目名称、端口或 PID。' }}</p>
    </div>
    <table v-else class="stack projects" aria-label="项目列表">
      <thead><tr><th>项目 / 版本</th><th>方式</th><th>状态</th><th class="r">处理器</th><th class="r">内存</th><th>已运行</th><th class="r">操作</th></tr></thead>
      <tbody v-for="v in shown" :key="v.id" :class="{ attn: needsAttention(v) }">
        <tr>
          <td class="wide">
            <div class="who-cell">
              <span class="avatar" :class="'st-' + status(v).tone" aria-hidden="true">{{ Array.from(v.name)[0]?.toUpperCase() }}</span>
              <div>
                <a :href="`#/p/${v.id}`"><b>{{ v.name }}</b></a>
                <div class="sub">{{ sub(v) }}</div>
              </div>
            </div>
          </td>
          <td><span class="pill cn" :class="modeTone[v.mode]">{{ modeName[v.mode] }}</span></td>
          <td><Badge :v="v" /></td>
          <td v-if="projectProblem(v, now)" colspan="3" class="wide s">{{ projectProblem(v, now) }}</td>
          <template v-else>
            <td data-l="处理器" class="r num" :class="{ none: !v.pid }">{{ v.pid ? pct(v.cpu) : '—' }}</td>
            <td data-l="内存" class="r num" :class="{ none: !v.pid }">{{ v.pid ? bytes(v.mem) : '—' }}</td>
            <td data-l="已运行" class="num" :class="{ none: !v.started }">{{ v.started ? since(v.started, now) : '—' }}</td>
          </template>
          <td class="wide"><ProjectActions :v="v" compact /></td>
        </tr>
        <tr v-if="v.port_conflict && v.phase !== 'resolving'" class="port-row">
          <td colspan="7" class="wide"><PortConflict :v="v" /></td>
        </tr>
      </tbody>
    </table>
    <div v-if="latest" class="card-foot">
      <div class="line">
        <span class="pill green">Audit</span>
        <span class="sub">{{ time(latest.time, true).slice(5) }}</span>
        <span>{{ latest.action }}<span v-if="latest.project" class="s"> · {{ projectName(latest.project) }}</span><span v-if="latest.detail" class="s"> · {{ latest.detail }}</span><span v-if="!latest.ok" style="color:var(--bad)"> · 失败</span></span>
      </div>
      <a class="more" href="#/audit">查看操作记录 →</a>
    </div>
  </section>
</template>
