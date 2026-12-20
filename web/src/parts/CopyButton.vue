<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { say } from '../state'

const props = defineProps<{ text: string; label: string }>()
const copied = ref(false)
const busy = ref(false)
let reset = 0
onBeforeUnmount(() => clearTimeout(reset))

// Browsers may omit the Clipboard API on an HTTP intranet panel.
function copySelection(text: string) {
  const previous = document.activeElement
  const field = document.createElement('textarea')
  field.value = text
  field.readOnly = true
  field.style.cssText = 'position:fixed;left:-9999px;top:0;opacity:0'
  document.body.append(field)
  try {
    field.select()
    return document.execCommand('copy')
  } finally {
    field.remove()
    if (previous instanceof HTMLElement) previous.focus({ preventScroll: true })
  }
}

async function copy() {
  if (busy.value) return
  busy.value = true
  try {
    if (navigator.clipboard?.writeText) await navigator.clipboard.writeText(props.text)
    else if (!copySelection(props.text)) throw new Error()
    copied.value = true
    clearTimeout(reset)
    reset = window.setTimeout(() => (copied.value = false), 1800)
    say('已复制到剪贴板')
  } catch {
    say('无法访问剪贴板，请选中文字后手动复制。', true)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <button class="copy-value" type="button" :class="{ copied }" :aria-label="label" :title="copied ? '已复制' : label" @click="copy">
    <svg viewBox="0 0 20 20" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
      <path v-if="copied" d="m3 10 4.5 4.5L17 5" />
      <g v-else><rect x="7" y="7" width="10" height="10" rx="2" /><path d="M4 13a2 2 0 0 1-1.5-2V4.5a2 2 0 0 1 2-2H11A2 2 0 0 1 13 4" /></g>
    </svg>
  </button>
</template>

<style scoped>
.copy-value{display:inline-flex;vertical-align:middle;align-self:center;padding:0;margin:-4px 0;min-height:28px;width:28px;flex:none;box-shadow:none;color:var(--soft);background:none;border:1px solid transparent;border-radius:7px}
.copy-value:hover{color:var(--brand);background:var(--brandbg)}
.copy-value.copied{color:var(--ok)}
svg{width:16px;height:16px}
@media(max-width:820px){.copy-value{min-height:36px;width:36px}}
</style>
