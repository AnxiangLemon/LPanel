<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { get, q, type Entry } from '../api'
import { time } from '../fmt'
import { snap } from '../state'
import Pick from '../parts/Pick.vue'

const project = ref('')
const list = ref<Entry[]>([])
const loading = ref(true)
async function load() {
  loading.value = true
  list.value = await get<Entry[]>('audit' + q({ project: project.value, limit: 300 })).catch(() => [])
  loading.value = false
}
load()
watch(project, load)
const name = (id?: string) => (id ? snap.value?.projects.find(p => p.id === id)?.name || id : '')
const projects = computed(() => [{ value: '', label: '全部项目' }, ...(snap.value?.projects || []).map(p => ({ value: p.id, label: p.name }))])
const failed = computed(() => list.value.filter(e => !e.ok).length)
const onlyFailed = ref(false)
const shown = computed(() => (onlyFailed.value ? list.value.filter(e => !e.ok) : list.value))
watch(failed, n => n || (onlyFailed.value = false))
</script>

<template>
  <div class="page-head">
    <div>
      <p class="eyebrow">操作记录<em>Audit log</em></p>
      <h1>操作记录</h1>
      <p class="lead">谁在什么时候、从哪里做了什么。最多显示最近 300 条。</p>
    </div>
    <div class="acts push">
      <Pick v-model="project" :options="projects" label="按项目筛选" />
      <button @click="load">刷新</button>
    </div>
  </div>
  <section class="card">
    <div class="card-head">
      <h2>记录<em>Entries</em></h2>
      <span class="pill">{{ list.length }} 条</span>
      <button v-if="failed" class="sm only-failed" :aria-pressed="onlyFailed" :title="onlyFailed ? '显示全部记录' : '只看失败的记录'" @click="onlyFailed = !onlyFailed">
        {{ failed }} 条失败{{ onlyFailed ? ' · 只看失败' : '' }}
      </button>
    </div>
    <table class="stack">
      <thead><tr><th>时间</th><th>操作人</th><th>来源</th><th>项目</th><th>操作</th><th>结果</th></tr></thead>
      <tbody>
        <tr v-for="(e, i) in shown" :key="i">
          <td class="sub">{{ time(e.time, true) }}</td>
          <td>{{ e.user }}</td>
          <td data-l="来源" class="mono">{{ e.ip }}</td>
          <td data-l="项目">{{ name(e.project) }}</td>
          <td class="wide">{{ e.action }}<small v-if="e.detail"> · {{ e.detail }}</small></td>
          <td><span class="st" :class="e.ok ? 'ok' : 'bad'">{{ e.ok ? '成功' : '失败' }}</span></td>
        </tr>
        <tr v-if="!shown.length"><td colspan="6" class="s">{{ loading ? '加载中…' : '暂无记录' }}</td></tr>
      </tbody>
    </table>
  </section>
</template>
