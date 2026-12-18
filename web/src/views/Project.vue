<script setup lang="ts">
import { computed } from 'vue'
import { snap, session } from '../state'
import { modeName, modeTone, status } from '../fmt'
import Badge from '../parts/Badge.vue'
import Overview from './Overview.vue'
import Logs from './Logs.vue'
import Update from './Update.vue'
import ProjectForm from './ProjectForm.vue'
import * as A from '../actions'

const props = defineProps<{ id: string; tab: string }>()
const v = computed(() => snap.value?.projects.find(p => p.id === props.id))
const tabs = computed(() => [
  ['overview', '概况'],
  ['logs', '日志'],
  ...(v.value?.updates ? [['update', '更新']] : []),
  ['settings', '设置'],
])
const sub = computed(() => {
  const p = v.value
  if (!p) return ''
  return [p.label, p.pid ? 'PID ' + p.pid : '未运行', p.port ? 'PORT ' + p.port : ''].filter(Boolean).join(' · ')
})
</script>

<template>
  <a class="back" href="#/">← 全部项目</a>
  <p v-if="!snap" class="s">加载中…</p>
  <p v-else-if="!v" class="note off">找不到这个项目，可能已被移除。</p>
  <template v-else>
    <section class="card hero accent">
      <span class="avatar lg" :class="'st-' + status(v).tone" aria-hidden="true">{{ v.name.slice(0, 1).toUpperCase() }}</span>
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
        <div v-if="v.mode !== 'watch'" class="acts">
          <template v-if="v.task">
            <span class="s">{{ v.task.name }}…（{{ v.task.user }}）</span>
            <button v-if="v.task.cancel" @click="A.cancel(v)">取消</button>
          </template>
          <button v-if="v.overdue" class="danger" @click="A.kill(v)">强制结束</button>
          <button v-if="!v.pid" :disabled="!!v.task" class="main" @click="A.start(v)">启动</button>
          <template v-else>
            <button :disabled="!!v.task" @click="A.stop(v)">停止</button>
            <button :disabled="!!v.task" @click="A.restart(v)">重启</button>
          </template>
        </div>
      </div>
    </section>
    <div v-if="v.pending" class="note warn" style="margin:16px 0 0">设置已修改，下次启动或重启后生效。</div>
    <div v-if="v.phase === 'unknown'" class="note warn" style="margin:16px 0 0">{{ v.reason }}</div>
    <div class="tabs" role="tablist">
      <a v-for="[k, n] in tabs" :key="k" role="tab" :href="`#/p/${v.id}/${k}`" :aria-selected="tab === k">
        {{ n }}<i v-if="k === 'update' && v.update?.status === 'running'" class="tab-dot" aria-hidden="true"></i>
      </a>
    </div>
    <Overview v-if="tab === 'overview'" :v="v" />
    <Logs v-else-if="tab === 'logs'" :v="v" />
    <Update v-else-if="tab === 'update' && v.updates" :v="v" />
    <template v-else-if="tab === 'settings'">
      <ProjectForm v-if="session?.can_change" :id="v.id" />
      <div v-else class="note off">查看和修改项目设置需要在服务器本机操作，或在 config.toml 中开启 allow_remote_changes。远程可以启动、停止、重启、查看日志，以及在已上传的版本之间切换。</div>
    </template>
  </template>
</template>
