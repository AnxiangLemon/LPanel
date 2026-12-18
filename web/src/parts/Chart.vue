<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'

// A single line over the last half hour, with a value under the pointer.
const props = defineProps<{ values: number[]; times: number[]; format: (v: number) => string; label: string }>()
const el = ref<HTMLElement>()
const width = ref(300)
const hover = ref(-1)
const H = 140, L = 48, B = 22
const gid = 'g' + Math.random().toString(36).slice(2, 8)
let ro: ResizeObserver | undefined
onMounted(() => {
  ro = new ResizeObserver(() => (width.value = el.value?.clientWidth || 300))
  if (el.value) ro.observe(el.value)
})
onBeforeUnmount(() => ro?.disconnect())

const max = computed(() => Math.max(...props.values, 0) * 1.25 || 1)
const x = (i: number) => L + (i * (width.value - L - 6)) / Math.max(props.values.length - 1, 1)
const y = (v: number) => H - B - (v / max.value) * (H - B - 8)
const path = computed(() => props.values.map((v, i) => `${i ? 'L' : 'M'}${x(i).toFixed(1)} ${y(v).toFixed(1)}`).join(''))
const area = computed(() => `${path.value}L${x(props.values.length - 1).toFixed(1)} ${H - B}L${L} ${H - B}Z`)
const first = computed(() => props.times[0])
function ago(t: number) {
  const m = Math.round((Date.now() - t) / 60000)
  return m <= 0 ? '刚才' : m + ' 分钟前'
}
function move(e: PointerEvent) {
  const n = props.values.length
  if (n < 2 || !el.value) return
  const r = el.value.getBoundingClientRect()
  hover.value = Math.max(0, Math.min(n - 1, Math.round(((e.clientX - r.left - L) / (width.value - L - 6)) * (n - 1))))
}
// The tip is as wide as its text and stays inside the chart.
const tip = ref<HTMLElement>()
const tipW = ref(0)
watch(hover, () => nextTick(() => (tipW.value = Math.ceil(tip.value?.getBoundingClientRect().width || 0))))
const tipLeft = computed(() => Math.max(0, Math.min(width.value - tipW.value, x(hover.value) - tipW.value / 2)))
</script>

<template>
  <div ref="el" class="chart" @pointermove="move" @pointerleave="hover = -1">
    <div v-if="values.length < 2" class="empty-chart">正在收集数据，运行一会儿后显示</div>
    <template v-else>
      <svg role="img" :aria-label="`${label}，当前 ${format(values[values.length - 1])}`">
        <defs>
          <linearGradient :id="gid" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0" stop-opacity=".22" />
            <stop offset="1" stop-opacity="0" />
          </linearGradient>
        </defs>
        <g class="grid">
          <path v-for="k in [0, 0.5, 1]" :key="k" :d="`M${L} ${y(max * k)}H${width - 6}`" />
        </g>
        <g class="axis">
          <text v-for="k in [0, 0.5, 1]" :key="k" :x="L - 8" :y="y(max * k) + (k === 1 ? 9 : 4)" text-anchor="end">{{ format(max * k) }}</text>
          <text :x="L" :y="H - 4">{{ ago(first) }}</text>
          <text :x="width - 6" :y="H - 4" text-anchor="end">现在</text>
        </g>
        <path :d="area" :fill="`url(#${gid})`" />
        <path class="line" :d="path" />
        <path v-if="hover >= 0" class="cross" :d="`M${x(hover)} 8V${H - B}`" />
        <circle v-if="hover >= 0" class="dot" :cx="x(hover)" :cy="y(values[hover])" r="4.5" />
      </svg>
      <span v-if="hover >= 0" ref="tip" class="tip" :style="{ left: tipLeft + 'px' }">{{ ago(times[hover]) }} · {{ format(values[hover]) }}</span>
    </template>
  </div>
</template>
