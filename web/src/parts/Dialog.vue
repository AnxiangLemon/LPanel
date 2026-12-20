<script setup lang="ts">
import { ref, watch, nextTick } from 'vue'
import { asking } from '../state'

const el = ref<HTMLDialogElement>()
const cancel = ref<HTMLButtonElement>()
watch(asking, async a => {
  if (!a) {
    el.value?.close()
    return
  }
  await nextTick()
  if (a !== asking.value) return
  if (!el.value?.open) el.value?.showModal()
  cancel.value?.focus({ preventScroll: true })
  if (el.value) el.value.scrollTop = 0
})
function answer(ok: boolean) {
  const a = asking.value
  asking.value = null
  el.value?.close()
  a?.resolve(ok)
}
</script>

<template>
  <dialog ref="el" aria-labelledby="confirm-title" aria-describedby="confirm-text" @cancel.prevent="answer(false)">
    <template v-if="asking">
      <h2 id="confirm-title">{{ asking.title }}</h2>
      <p id="confirm-text">{{ asking.text }}</p>
      <div class="acts">
        <button ref="cancel" autofocus @click="answer(false)">取消</button>
        <button :class="asking.danger ? 'danger' : 'main'" @click="answer(true)">{{ asking.yes }}</button>
      </div>
    </template>
  </dialog>
</template>
