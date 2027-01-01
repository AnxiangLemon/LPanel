<script setup lang="ts">
import { computed } from 'vue'
import { snap, session, usePanelClock } from '../state'
import { modeName, modeTone, projectProblem, status } from '../fmt'
import { supportsReleases } from '../projectControls'
import Badge from '../parts/Badge.vue'
import PortConflict from '../parts/PortConflict.vue'
import ProjectActions from '../parts/ProjectActions.vue'
import Overview from './Overview.vue'
import Logs from './Logs.vue'
import Update from './Update.vue'
import ProjectForm from './ProjectForm.vue'

const props = defineProps<{ id: string; tab: string }>()
const v = computed(() => snap.value?.projects.find(p => p.id === props.id))
const now = usePanelClock()
const problem = computed(() => v.value && projectProblem(v.value, now.value))
const tabs = computed(() => [
  ['overview', '概况'],
  ['logs', '日志'],
  ...(supportsReleases(v.value) ? [['update', '更新']] : []),
  ['settings', session.value?.can_change ? '编辑设置' : '设置'],
])
const selected = computed(() => tabs.value.some(([key]) => key === props.tab) ? props.tab : 'overview')
function tabKey(e: KeyboardEvent) {
  if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || !(e.target instanceof HTMLAnchorElement)) return
  const items = Array.from((e.currentTarget as HTMLElement).querySelectorAll('a'))
  const i = items.indexOf(e.target)
  const n = items.length
  const to = { ArrowLeft: (i + n - 1) % n, ArrowRight: (i + 1) % n, Home: 0, End: n - 1 }[e.key]
  if (to !== undefined) {
    e.preventDefault()
    items[to].focus()
  } else if (e.key === ' ') {
    e.preventDefault()
    e.target.click()
  }
}
const sub = computed(() => {
  const p = v.value
  if (!p) return ''
  return [p.label, p.pid ? 'PID ' + p.pid : p.phase === 'unknown' ? '进程待确认' : '未运行', p.port ? 'PORT ' + p.port : ''].filter(Boolean).join(' · ')
})
</script>

<template>
  <a class="back" href="#/">← 返回项目列表</a>
  <p v-if="!snap" class="s">加载中…</p>
  <p v-else-if="!v" class="note off">找不到这个项目，可能已被移除。</p>
  <template v-else>
    <section class="card hero accent">
      <span class="avatar lg" :class="'st-' + status(v).tone" aria-hidden="true">{{ Array.from(v.name)[0]?.toUpperCase() }}</span>
      <div class="title">
        <p class="eyebrow">项目详情<em>Project</em></p>
        <h1>{{ v.name }}</h1>
        <p class="sub" style="margin-top:4px">{{ sub }}</p>
      </div>
      <div class="side">
        <div class="head">
          <Badge :v="v" />
          <span class="pill cn" :class="modeTone[v.mode]">{{ modeName[v.mode] }}</span>
        </div>
        <ProjectActions v-if="v.mode !== 'watch' || (session?.can_change && selected !== 'settings')" :v="v" :settings="selected === 'settings'" />
      </div>
    </section>
    <div v-if="v.pending" class="note warn" style="margin:16px 0 0">{{ selected === 'update' ? '启动设置尚未生效，请先重启项目再切换版本。' : '设置已修改，下次启动或重启后生效。' }}</div>
    <div v-if="problem" class="note warn" style="margin:16px 0 0">
      <div style="flex:1">
        {{ problem }}
        <PortConflict v-if="v.port_conflict && v.phase !== 'resolving'" :v="v" />
      </div>
    </div>
    <div class="tabs" role="tablist" aria-label="项目页面" @keydown="tabKey">
      <a v-for="[k, n] in tabs" :key="k" :id="'tab-' + k" role="tab" :href="`#/p/${v.id}/${k}`"
        aria-controls="project-panel" :aria-selected="selected === k" :tabindex="selected === k ? 0 : -1">
        {{ n }}<i v-if="k === 'update' && v.update?.status === 'running'" class="tab-dot" aria-hidden="true"></i>
      </a>
    </div>
    <div id="project-panel" role="tabpanel" :aria-labelledby="'tab-' + selected">
      <Overview v-if="selected === 'overview'" :v="v" :now="now" />
      <Logs v-else-if="selected === 'logs'" :v="v" />
      <Update v-else-if="selected === 'update'" :v="v" />
      <template v-else-if="selected === 'settings'">
        <ProjectForm v-if="session?.can_change" :v="v" />
        <div v-else class="note off">查看和修改项目设置需要在服务器本机操作，或在 config.toml 中开启 allow_remote_changes。远程可以启动、停止、重启、查看日志，以及在已上传的版本之间切换。</div>
      </template>
    </div>
  </template>
</template>
