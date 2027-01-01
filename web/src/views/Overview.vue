<script setup lang="ts">
import { computed, onBeforeUnmount, watch } from 'vue'
import { useActivityList } from '../activity'
import { get, q, type Entry, type Point, type View } from '../api'
import { bytes, pct, since, time, modeName } from '../fmt'
import Chart from '../parts/Chart.vue'
import CopyButton from '../parts/CopyButton.vue'

const props = defineProps<{ v: View; now: number }>()
const { rows: points, error: historyError, loading: historyLoading, load: loadHistory } =
  useActivityList(id => get<Point[]>(`projects/${encodeURIComponent(id)}/history`))
const { rows: events, error: eventsError, loading: eventsLoading, load: loadEvents } =
  useActivityList(id => get<Entry[]>('audit' + q({ project: id, limit: 8 })))
watch([() => props.v.id, () => props.v.pid, () => props.v.phase], () => {
  loadHistory(props.v.id)
  loadEvents(props.v.id)
}, { immediate: true })
const timer = setInterval(() => {
  if (!historyLoading.value) loadHistory(props.v.id)
  if (!eventsLoading.value) loadEvents(props.v.id)
}, 10000)
onBeforeUnmount(() => clearInterval(timer))

const chartMessage = computed(() => {
  if (points.value.length >= 2) return ''
  if (historyError.value) return '暂时无法读取历史数据'
  if (historyLoading.value && !points.value.length) return '正在加载历史数据…'
  return props.v.pid ? '' : '暂无运行数据'
})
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
  <div v-if="historyError" class="note bad" role="alert">
    <span>资源历史加载失败，{{ historyError }}{{ points.length >= 2 ? '。图表保留了上次加载的数据。' : '' }}</span>
    <button class="link push" :disabled="historyLoading" @click="loadHistory(v.id)">重试</button>
  </div>
  <div class="two">
    <section class="card pad">
      <div class="chart-top">
        <p class="eyebrow">处理器<em>CPU</em></p>
        <span class="big">{{ v.pid ? pct(v.cpu) : '—' }}</span>
      </div>
      <div v-if="chartMessage" class="chart empty-chart">{{ chartMessage }}</div>
      <Chart v-else :values="cpu" :times="times" :format="fmtCpu" label="处理器占用" />
    </section>
    <section class="card pad">
      <div class="chart-top">
        <p class="eyebrow">内存<em>Memory</em></p>
        <span class="big">{{ v.pid ? bytes(v.mem) : '—' }}</span>
      </div>
      <div v-if="chartMessage" class="chart empty-chart">{{ chartMessage }}</div>
      <Chart v-else :values="mem" :times="times" :format="fmtMem" label="内存占用" />
    </section>
    <section class="card pad">
      <p class="eyebrow">运行信息<em>Runtime</em></p>
      <dl>
        <dt>进程号</dt>
        <dd class="mono"><span>{{ v.pid || '无' }}</span><CopyButton v-if="v.pid" :text="String(v.pid)" label="复制进程号" /></dd>
        <template v-if="v.run_user && v.mode !== 'watch'">
          <dt>运行用户</dt>
          <dd class="mono"><span>{{ v.run_user }}</span><span v-if="v.run_user === 'root'" class="pill amber cn">超级用户</span></dd>
        </template>
        <dt>可执行文件</dt>
        <dd class="mono"><span>{{ v.exe || '—' }}</span><CopyButton v-if="v.exe" :text="v.exe" label="复制路径" /></dd>
        <dt>端口</dt>
        <dd class="mono"><span>{{ v.port || '—' }}</span><CopyButton v-if="v.port" :text="String(v.port)" label="复制端口" /></dd>
        <dt>已运行</dt><dd>{{ v.started ? since(v.started, now) : '未运行' }}</dd>
        <dt>管理方式</dt><dd>{{ modeName[v.mode] }}{{ v.mode === 'guard' ? '：意外退出后自动重启' : v.mode === 'manual' ? '：退出后不自动重启' : '' }}</dd>
        <template v-if="v.mode !== 'watch'"><dt>更新方式</dt><dd>{{ v.updates ? '平滑更新' : '重启更新' }}</dd></template>
        <dt>健康检查</dt><dd><span class="st" :class="health.tone" style="font-weight:500">{{ health.text }}</span></dd>
        <template v-if="v.failures"><dt>连续失败</dt><dd>{{ v.failures }} 次</dd></template>
        <template v-if="v.reason && v.phase === 'stopped'"><dt>原因</dt><dd>{{ v.reason }}</dd></template>
        <template v-if="v.mode !== 'watch'"><dt>随面板启动</dt><dd>{{ v.auto_start ? '是' : '否' }}</dd></template>
      </dl>
    </section>
    <section class="card pad">
      <div class="chart-top">
        <p class="eyebrow">最近操作<em>Activity</em></p>
        <a class="more" style="font-size:13.5px" :href="`#/audit/${v.id}`">项目记录 →</a>
      </div>
      <div v-if="eventsError" class="note bad" role="alert">
        <span>操作记录加载失败，{{ eventsError }}{{ events.length ? '。已保留上次加载的记录。' : '' }}</span>
        <button class="link push" :disabled="eventsLoading" @click="loadEvents(v.id)">重试</button>
      </div>
      <ul v-if="events.length" class="feed">
        <li v-for="(e, i) in events" :key="i">
          <span class="sub">{{ time(e.time) }}</span>
          <span>{{ e.action }}<span v-if="e.detail" class="s"> · {{ e.detail }}</span> <span v-if="!e.ok" class="pill cn red">失败</span></span>
          <span class="s">{{ e.user }}</span>
        </li>
      </ul>
      <p v-else-if="!eventsError" class="s" style="margin-top:14px">{{ eventsLoading ? '正在加载操作记录…' : '暂无记录' }}</p>
    </section>
  </div>
</template>

<style scoped>
.chart.empty-chart{height:140px}
.card .note{margin:14px 0 0}
.note button{flex:none}
dd.mono{display:flex;align-items:center;gap:8px;padding-block:5px}
dd.mono span{white-space:pre-wrap}
.st{white-space:normal}
.feed li{overflow-wrap:anywhere}
@media(max-width:520px){
  .feed li{grid-template-columns:1fr auto}
  .feed li>span:nth-child(2){grid-column:1/-1;grid-row:2}
  .chart-top{flex-wrap:wrap}
  dt{padding-inline-end:12px}
}
</style>
