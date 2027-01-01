<script setup lang="ts">
import { computed } from 'vue'
import type { View } from '../api'
import { go, offline, route, session } from '../state'
import { projectControls, supportsReleases } from '../projectControls'
import * as A from '../actions'

const props = defineProps<{ v: View; compact?: boolean; settings?: boolean }>()
const controls = computed(() => projectControls(props.v, session.value?.can_change))
const size = computed(() => props.compact ? 'sm' : '')
const pending = computed(() => offline.value || A.pending(props.v))

async function remove() {
  if (await A.remove(props.v) && !props.compact && route.parts[0] === 'p' && route.parts[1] === props.v.id) go('')
}
</script>

<template>
  <div class="project-tools" :class="{ compact }" role="group" :aria-label="v.name + ' 的操作'" :aria-busy="A.pending(v)">
    <div class="acts">
      <span v-if="A.pending(v) && !v.task" class="s sending" role="status">提交中…</span>
      <span v-if="v.task && !controls.retrying" class="s">{{ v.task.name }}…<template v-if="!compact">（{{ v.task.user }}）</template></span>
      <button v-if="controls.cancel" :class="size" :disabled="pending" @click="A.cancel(v)">取消</button>
      <button v-if="controls.remove && !compact && !settings" class="danger" :disabled="pending" @click="remove">移除项目</button>
      <button v-if="controls.stop" :class="size" :disabled="pending" @click="A.stop(v)">{{ controls.stop }}</button>
      <button v-if="controls.restart" :class="size" :disabled="pending" @click="A.restart(v)">重启</button>
      <button v-if="controls.kill && (!compact || v.overdue || v.task?.can_kill)" class="danger" :class="size" :disabled="pending" @click="A.kill(v)">强制结束</button>
      <button v-if="controls.start || controls.retrying" :class="[size, { main: !compact || v.phase !== 'stopped' }]" :disabled="pending || !controls.start" @click="A.start(v)">{{ controls.start || '立即重试' }}</button>
    </div>
    <div v-if="compact" class="project-links">
      <a :href="`#/p/${v.id}/logs`">日志</a>
      <a v-if="supportsReleases(v)" :href="`#/p/${v.id}/update`">更新</a>
      <a v-if="controls.edit" :href="`#/p/${v.id}/settings`">编辑</a>
      <button v-if="controls.remove" class="link danger" :disabled="pending" @click="remove">移除</button>
    </div>
  </div>
</template>
