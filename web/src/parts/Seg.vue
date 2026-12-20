<script setup lang="ts">
// A row of mutually exclusive choices, such as list filters.
const props = defineProps<{ options: { value: string; label: string; count?: number }[]; label: string }>()
const model = defineModel<string>({ required: true })

function key(e: KeyboardEvent) {
  const n = props.options.length
  const i = props.options.findIndex(o => o.value === model.value)
  const next = { ArrowRight: (i + 1) % n, ArrowDown: (i + 1) % n, ArrowLeft: (i + n - 1) % n, ArrowUp: (i + n - 1) % n, Home: 0, End: n - 1 }[e.key]
  if (next === undefined || !n) return
  e.preventDefault()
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
