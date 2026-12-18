<script setup lang="ts">
// A row of mutually exclusive choices, such as list filters.
const props = defineProps<{ options: { value: string; label: string; count?: number }[]; label: string }>()
const model = defineModel<string>({ required: true })

function key(e: KeyboardEvent) {
  const n = props.options.length
  const i = props.options.findIndex(o => o.value === model.value)
  const d = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: n - 1, ArrowUp: n - 1 }[e.key]
  if (!d) return
  e.preventDefault()
  const next = (i + d) % n
  model.value = props.options[next].value
  ;((e.currentTarget as HTMLElement).children[next] as HTMLElement)?.focus()
}
</script>

<template>
  <div class="seg" role="radiogroup" :aria-label="label" @keydown="key">
    <button
      v-for="o in options" :key="o.value" type="button" role="radio" :aria-checked="o.value === model"
      :tabindex="o.value === model ? 0 : -1" @click="model = o.value"
    >
      {{ o.label }}<b v-if="o.count != null">{{ o.count }}</b>
    </button>
  </div>
</template>
