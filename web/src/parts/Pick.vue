<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref } from 'vue'

// A dropdown that looks the same on every system, used instead of <select>.
export interface Opt { value: string; label: string; hint?: string; extra?: string }
const props = defineProps<{ options: Opt[]; id?: string; label?: string; wide?: boolean }>()
const model = defineModel<string>({ required: true })
const emit = defineEmits<{ open: [] }>()

const open = ref(false)
const up = ref(false)
const active = ref(0)
const root = ref<HTMLElement>()
const list = ref<HTMLElement>()
const uid = 'pick-' + Math.random().toString(36).slice(2, 8)
const current = computed(() => props.options.find(o => o.value === model.value))

function show() {
  if (open.value || !root.value) return
  active.value = Math.max(0, props.options.findIndex(o => o.value === model.value))
  const r = root.value.getBoundingClientRect()
  const need = Math.min(320, props.options.length * 44 + 12)
  up.value = innerHeight - r.bottom < need + 12 && r.top > innerHeight - r.bottom
  open.value = true
  emit('open')
  document.addEventListener('pointerdown', outside, true)
  nextTick(reveal)
}
function hide() {
  open.value = false
  document.removeEventListener('pointerdown', outside, true)
}
function outside(e: Event) {
  if (!root.value?.contains(e.target as Node)) hide()
}
function choose(i: number) {
  const o = props.options[i]
  if (o) model.value = o.value
  hide()
  root.value?.querySelector('button')?.focus()
}
function reveal() {
  list.value?.children[active.value]?.scrollIntoView({ block: 'nearest' })
}
function key(e: KeyboardEvent) {
  const n = props.options.length
  if (!n) return
  switch (e.key) {
    case 'ArrowDown':
    case 'ArrowUp':
      e.preventDefault()
      if (!open.value) return show()
      active.value = (active.value + (e.key === 'ArrowDown' ? 1 : n - 1)) % n
      reveal()
      break
    case 'Home':
    case 'End':
      if (!open.value) return
      e.preventDefault()
      active.value = e.key === 'Home' ? 0 : n - 1
      reveal()
      break
    case 'Enter':
    case ' ':
      e.preventDefault()
      if (open.value) choose(active.value)
      else show()
      break
    case 'Escape':
      if (open.value) {
        e.preventDefault()
        e.stopPropagation()
        hide()
      }
      break
    case 'Tab':
      hide()
  }
}
onBeforeUnmount(hide)
</script>

<template>
  <div ref="root" class="pick" :class="{ open, wide }">
    <button
      :id="id" type="button" role="combobox" aria-haspopup="listbox" :aria-expanded="open" :aria-controls="uid"
      :aria-activedescendant="open ? `${uid}-${active}` : undefined" :aria-label="label"
      @click="open ? hide() : show()" @keydown="key"
    >
      <span>{{ current?.label ?? '' }}<em v-if="current?.extra">{{ current.extra }}</em></span>
      <svg viewBox="0 0 12 12" aria-hidden="true"><path d="M3 4.5l3 3 3-3" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" /></svg>
    </button>
    <ul v-if="open" :id="uid" ref="list" role="listbox" :aria-label="label" :class="{ up }">
      <li
        v-for="(o, i) in options" :id="`${uid}-${i}`" :key="o.value" role="option" :aria-selected="o.value === model"
        :class="{ on: i === active }" @pointerenter="active = i" @click="choose(i)"
      >
        <span class="lb">{{ o.label }}<small v-if="o.hint">{{ o.hint }}</small></span>
        <small v-if="o.extra" class="num">{{ o.extra }}</small>
        <svg v-if="o.value === model" viewBox="0 0 12 12" aria-hidden="true"><path d="M2.5 6.2l2.3 2.3 4.7-5" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" /></svg>
      </li>
    </ul>
  </div>
</template>
