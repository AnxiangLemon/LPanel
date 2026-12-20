<script setup lang="ts">
import { computed } from 'vue'
import type { View } from '../api'
import { offline, session } from '../state'
import { portResolution } from '../projectControls'
import * as A from '../actions'
import CopyButton from './CopyButton.vue'

const props = defineProps<{ v: View }>()
const resolution = computed(() => portResolution(props.v, session.value?.can_change))
</script>

<template>
  <div class="port-conflict" role="group" :aria-label="v.name + ' 的端口占用'">
    <div class="port-owner">
      <template v-if="session?.can_change && v.conflict?.exe">
        <span class="s">占用程序路径</span>
        <div class="path"><code class="mono" dir="ltr"><template v-for="(part, i) in v.conflict.exe.split(/(?<=[\\/])/)" :key="i">{{ part }}<wbr></template></code>
          <CopyButton :text="v.conflict.exe" label="复制占用程序路径" />
        </div>
      </template>
      <small v-if="resolution.blocked">{{ resolution.blocked }}</small>
    </div>
    <button v-if="resolution.target" class="sm danger" :disabled="offline || A.pending(v)" @click="A.resolvePort(v)">结束占用并启动</button>
  </div>
</template>

<style scoped>
.path{display:flex;align-items:baseline;gap:6px}
</style>
