<script setup lang="ts">
import { computed } from 'vue'
import type { View } from '../api'
import { status } from '../fmt'

const props = defineProps<{ v: View }>()
const s = computed(() => status(props.v))
</script>

<template>
  <span class="st" :class="[s.tone, { busy: s.busy }]">{{ s.text }}</span>
</template>
