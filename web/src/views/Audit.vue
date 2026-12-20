<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { searchEntries, useActivityList } from '../activity'
import { get, q, type Entry } from '../api'
import { time } from '../fmt'
import { go, route, snap } from '../state'
import Pick from '../parts/Pick.vue'

const project = computed({
  get: () => route.parts[1] || '',
  set: (id: string) => go(id ? 'audit/' + encodeURIComponent(id) : 'audit'),
})
const { rows: list, loading, error, load } = useActivityList(id => get<Entry[]>('audit' + q({ project: id, limit: 300 })))
watch(project, load, { immediate: true })
const names = computed(() => new Map(snap.value?.projects.map(p => [p.id, p.name])))
const projects = computed(() => {
  const options = [{ value: '', label: '全部项目' }]
  // Audit records survive project removal. Keep the selected ID visible.
  if (project.value && !names.value.has(project.value)) options.push({ value: project.value, label: project.value })
  for (const [value, label] of names.value) options.push({ value, label })
  return options
})
const query = ref('')
const onlyFailed = ref(false)
const matched = computed(() => searchEntries(list.value, query.value, names.value))
const failures = computed(() => matched.value.filter(e => !e.ok))
const shown = computed(() => onlyFailed.value ? failures.value : matched.value)
const filtered = computed(() => onlyFailed.value || !!query.value.trim())
function clearFilters() {
  query.value = ''
  onlyFailed.value = false
  if (project.value) project.value = ''
}
</script>

<template>
  <a v-if="names.has(project)" class="back" :href="`#/p/${project}`">← 返回 {{ names.get(project) }}</a>
  <div class="page-head">
    <div>
      <p class="eyebrow">操作记录<em>Audit log</em></p>
      <h1>操作记录</h1>
      <p class="lead">谁在什么时候、从哪里做了什么。最多显示最近 300 条。</p>
    </div>
    <div class="acts push audit-actions">
      <Pick v-model="project" :options="projects" label="按项目筛选" />
      <button :disabled="loading" @click="load(project)">{{ loading ? '加载中…' : error ? '重试' : '刷新' }}</button>
    </div>
  </div>
  <section class="card">
    <div class="card-head">
      <h2>记录<em>Entries</em></h2>
      <span v-if="list.length" class="pill" role="status">{{ filtered ? shown.length + ' / ' : '' }}{{ list.length }} 条</span>
      <button class="sm only-failed" :aria-pressed="onlyFailed" :disabled="!onlyFailed && !failures.length" @click="onlyFailed = !onlyFailed">
        只看失败 {{ failures.length }}
      </button>
      <button v-if="project || filtered" class="link clear" @click="clearFilters">清空筛选</button>
      <input v-model="query" class="push search" type="search" aria-label="搜索操作记录" placeholder="搜索操作、项目、操作人或 IP" />
    </div>
    <p v-if="error" class="note bad" role="alert">操作记录加载失败，{{ error }}{{ list.length ? '。已保留上次加载的记录。' : '' }}</p>
    <table v-if="shown.length" class="stack" :aria-busy="loading">
      <thead><tr><th>时间</th><th>操作人</th><th>来源</th><th>项目</th><th>操作</th><th>结果</th></tr></thead>
      <tbody>
        <tr v-for="(e, i) in shown" :key="i">
          <td class="sub">{{ time(e.time, true) }}</td>
          <td data-l="操作人">{{ e.user }}</td>
          <td data-l="来源" class="mono">{{ e.ip }}</td>
          <td data-l="项目">
            <a v-if="e.project && names.has(e.project)" :href="`#/p/${e.project}`">{{ names.get(e.project) }}</a>
            <template v-else>{{ e.project || '—' }}</template>
          </td>
          <td class="wide">{{ e.action }}<small v-if="e.detail"> · {{ e.detail }}</small></td>
          <td><span class="st" :class="e.ok ? 'ok' : 'bad'">{{ e.ok ? '成功' : '失败' }}</span></td>
        </tr>
      </tbody>
    </table>
    <p v-else-if="!error" class="pad s" role="status">{{ loading ? '正在加载操作记录…' : filtered ? '没有符合条件的记录，请调整或清空筛选。' : project ? '该项目暂无操作记录' : '暂无操作记录' }}</p>
  </section>
</template>

<style scoped>
.audit-actions{max-width:100%;min-width:0}
.audit-actions .pick{max-width:min(320px,65vw)}
.audit-actions :deep(.pick ul){inset-inline-start:auto;inset-inline-end:0}
.audit-actions :deep(.pick .lb){white-space:normal;overflow-wrap:anywhere}
.back,td,.note{overflow-wrap:anywhere}
.search{width:min(100%, 290px)}
.clear{font-size:13.5px;color:var(--brand);min-height:32px}
.note{margin:14px 16px}
@media(max-width:820px){
  .audit-actions,.search{width:100%}
  .audit-actions .pick{flex:1;max-width:none}
  .audit-actions :deep(.pick ul){min-width:100%;width:100%}
  .card-head{gap:8px 12px}
  .clear{margin-inline-start:auto}
  .stack{display:block}
  .stack tr{grid-template-columns:2fr 3fr;row-gap:6px}
  .stack td:first-child{grid-column:1/-1;grid-row:1;margin-inline-end:56px}
  .stack td:last-child{grid-column:2;grid-row:1;justify-self:end}
  .stack td:nth-child(4){grid-column:1/-1}
}
</style>
