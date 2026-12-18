<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { get, type Entry, type Point, type View } from '../api'
import { bytes, pct, since, time, until, modeName } from '../fmt'
import Chart from '../parts/Chart.vue'

const props = defineProps<{ v: View }>()
const points = ref<Point[]>([])
const events = ref<Entry[]>([])
const now = ref(Date.now())
async function load() {
  now.value = Date.now()
  points.value = await get<Point[]>(`projects/${props.v.id}/history`).catch(() => points.value)
  events.value = await get<Entry[]>(`audit?project=${props.v.id}&limit=8`).then(e => e.slice(0, 8)).catch(() => events.value)
}
load()
const timer = setInterval(load, 10000)
onBeforeUnmount(() => clearInterval(timer))
watch([() => props.v.pid, () => props.v.phase], load)

const cpu = computed(() => points.value.map(p => p.cpu))
const mem = computed(() => points.value.map(p => p.mem))
const times = computed(() => points.value.map(p => p.t))
const fmtCpu = (n: number) => (n && n < 1 ? n.toFixed(2) : n < 10 ? n.toFixed(1) : Math.round(n)) + '%'
const fmtMem = (n: number) => bytes(n, 0)
const health = computed(() => {
  const h = props.v.health
  if (!props.v.health_type) return { text: '未设置', tone: 'off' }
  if (!h.status) return { text: '等待第一次检查', tone: 'off' }
  return h.status === 'ok' ? { text: '正常', tone: 'ok' } : { text: '未通过：' + (h.message || ''), tone: 'warn' }
})
</script>

<template>
  <div v-if="v.mode === 'watch'" class="note off">面板只检查它的端口、读取占用和日志，不会停止、重启或修改它的配置。</div>
  <div class="two">
    <section class="card pad">
      <div class="chart-top">
        <p class="eyebrow">处理器<em>CPU</em></p>
        <span class="big">{{ v.pid ? pct(v.cpu) : '—' }}</span>
      </div>
      <Chart :values="cpu" :times="times" :format="fmtCpu" label="处理器占用" />
    </section>
    <section class="card pad">
      <div class="chart-top">
        <p class="eyebrow">内存<em>Memory</em></p>
        <span class="big">{{ v.pid ? bytes(v.mem) : '—' }}</span>
      </div>
      <Chart :values="mem" :times="times" :format="fmtMem" label="内存占用" />
    </section>
    <section class="card pad">
      <p class="eyebrow">运行信息<em>Runtime</em></p>
      <dl>
        <dt>进程号</dt><dd class="mono">{{ v.pid || '无' }}</dd>
        <dt>可执行文件</dt><dd class="mono">{{ v.exe || '—' }}</dd>
        <dt>端口</dt><dd class="mono">{{ v.port || '—' }}</dd>
        <dt>已运行</dt><dd>{{ v.started ? since(v.started, now) : '未运行' }}</dd>
        <dt>管理方式</dt><dd>{{ modeName[v.mode] }}{{ v.mode === 'guard' ? '：意外退出后自动重启' : v.mode === 'manual' ? '：退出后不自动重启' : '' }}</dd>
        <dt>健康检查</dt><dd><span class="st" :class="health.tone" style="font-weight:500">{{ health.text }}</span></dd>
        <template v-if="v.failures"><dt>连续失败</dt><dd>{{ v.failures }} 次{{ v.retry_at ? '，' + until(v.retry_at, now) + '重试' : '' }}</dd></template>
        <template v-if="v.reason && v.phase !== 'running'"><dt>原因</dt><dd>{{ v.reason }}</dd></template>
        <template v-if="v.mode !== 'watch'"><dt>随面板启动</dt><dd>{{ v.auto_start ? '是' : '否' }}</dd></template>
      </dl>
    </section>
    <section class="card pad">
      <div class="chart-top">
        <p class="eyebrow">最近操作<em>Activity</em></p>
        <a class="more" style="font-size:13.5px" href="#/audit">全部记录 →</a>
      </div>
      <ul v-if="events.length" class="feed">
        <li v-for="(e, i) in events" :key="i">
          <span class="sub">{{ time(e.time) }}</span>
          <span>{{ e.action }}<span v-if="e.detail" class="s"> · {{ e.detail }}</span> <span v-if="!e.ok" class="pill cn red">失败</span></span>
          <span class="s">{{ e.user }}</span>
        </li>
      </ul>
      <p v-else class="s" style="margin-top:14px">暂无记录</p>
    </section>
  </div>
</template>
