<script setup lang="ts">
import { computed, ref, onBeforeUnmount } from 'vue'
import { snap, session, go } from '../state'
import { bytes, pct, since, until, needsAttention, status, time, modeName, modeTone } from '../fmt'
import { get, type Entry, type View } from '../api'
import Badge from '../parts/Badge.vue'
import Seg from '../parts/Seg.vue'
import * as A from '../actions'

const now = ref(Date.now())
const latest = ref<Entry | null>(null)
async function loadLatest() {
  latest.value = (await get<Entry[]>('audit?limit=1').catch(() => []))[0] || null
}
loadLatest()
const clock = setInterval(() => (now.value = Date.now()), 1000)
const feed = setInterval(loadLatest, 10000)
onBeforeUnmount(() => {
  clearInterval(clock)
  clearInterval(feed)
})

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

const filter = ref('all')
const filters = computed(() => [
  { value: 'all', label: '全部', count: list.value.length },
  { value: 'up', label: '运行中', count: up.value },
  { value: 'bad', label: '需处理', count: bad.value },
])
// Projects that need attention come first; the rest keep their order.
const shown = computed(() => {
  const l = filter.value === 'up' ? list.value.filter(isUp) : filter.value === 'bad' ? list.value.filter(needsAttention) : list.value
  return [...l.filter(needsAttention), ...l.filter(v => !needsAttention(v))]
})

const sys = computed(() => snap.value?.system)
const memPct = computed(() => (sys.value?.mem_total ? (sys.value.mem_used / sys.value.mem_total) * 100 : null))
const diskPct = computed(() => (sys.value?.disk_total ? (sys.value.disk_used / sys.value.disk_total) * 100 : null))
const width = (n: number | null | undefined) => ({ width: Math.min(100, n || 0) + '%' })

const sub = (v: View) => [v.label, v.pid ? 'PID ' + v.pid : '', v.port ? ':' + v.port : ''].filter(Boolean).join(' · ') || '未运行'
const projectName = (id?: string) => (id ? list.value.find(p => p.id === id)?.name || id : '')

function problem(v: View): string {
  if (v.overdue) return '停止请求已发出，但程序仍在运行。可以继续等待，或强制结束。'
  if (v.old_overdue) return '有一个版本没有按时退出，请到“更新”页处理。'
  if (v.phase === 'backoff') return `${v.reason || '已退出'}。${until(v.retry_at, now.value)}重试（第 ${v.failures} 次失败）`
  if (v.phase === 'failed') return `${v.reason || '连续启动失败'}。${v.retry_at ? until(v.retry_at, now.value) + '再试一次' : ''}`
  if (v.phase === 'unknown' || v.phase === 'offline') return v.reason || ''
  if (v.health.status === 'bad') return '健康检查未通过：' + (v.health.message || '')
  return ''
}
const busy = (v: View) => !!v.task
</script>

<template>
  <div class="page-head">
    <div>
      <p class="eyebrow">项目总览<em>Overview</em></p>
      <h1>{{ !snap ? '加载中' : bad ? `${bad} 个项目需要处理` : list.length ? '全部正常' : '还没有项目' }}</h1>
    </div>
  </div>

  <div class="stats num">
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
        <span v-if="bad" style="color:var(--warn)">{{ bad }} 个需要处理</span>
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
    <div class="card-head">
      <h2>项目列表<em>Projects</em></h2>
      <Seg v-if="list.length" v-model="filter" :options="filters" label="筛选项目" />
      <button class="main push" :disabled="!session?.can_change" :title="session?.can_change ? '' : '远程变更未开启，请在服务器本机添加'" @click="go('new')">添加项目</button>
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
    <table v-else class="stack">
      <thead><tr><th>项目 / 版本</th><th>方式</th><th>状态</th><th class="r">处理器</th><th class="r">内存</th><th>已运行</th><th></th></tr></thead>
      <tbody>
        <tr v-for="v in shown" :key="v.id" :class="{ attn: needsAttention(v) }">
          <td class="wide">
            <div class="who-cell">
              <span class="avatar" :class="'st-' + status(v).tone" aria-hidden="true">{{ v.name.slice(0, 1).toUpperCase() }}</span>
              <div>
                <a :href="`#/p/${v.id}`"><b>{{ v.name }}</b></a>
                <div class="sub">{{ sub(v) }}</div>
              </div>
            </div>
          </td>
          <td><span class="pill cn" :class="modeTone[v.mode]">{{ modeName[v.mode] }}</span></td>
          <td><Badge :v="v" /></td>
          <template v-if="problem(v)">
            <td colspan="3" class="wide s">{{ problem(v) }}</td>
          </template>
          <template v-else>
            <td data-l="处理器" class="r num" :class="{ none: !v.pid }">{{ v.pid ? pct(v.cpu) : '—' }}</td>
            <td data-l="内存" class="r num" :class="{ none: !v.pid }">{{ v.pid ? bytes(v.mem) : '—' }}</td>
            <td data-l="已运行" class="num" :class="{ none: !v.started }">{{ v.started ? since(v.started, now) : '—' }}</td>
          </template>
          <td class="wide">
            <div class="acts">
              <span v-if="v.task" class="s">{{ v.task.name }}…</span>
              <button class="sm" @click="go(`p/${v.id}/logs`)">日志</button>
              <template v-if="v.mode !== 'watch'">
                <button v-if="v.updates" class="sm" @click="go(`p/${v.id}/update`)">更新</button>
                <button v-if="v.overdue" class="sm danger" @click="A.kill(v)">强制结束</button>
                <button v-else-if="!v.pid && !busy(v)" class="sm" :class="{ main: status(v).tone === 'bad' }" @click="A.start(v)">{{ v.phase === 'stopped' ? '启动' : '立即重试' }}</button>
                <button v-else class="sm" :disabled="busy(v)" @click="A.restart(v)">重启</button>
              </template>
            </div>
          </td>
        </tr>
        <tr v-if="!shown.length"><td colspan="7" class="s">没有符合条件的项目</td></tr>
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
