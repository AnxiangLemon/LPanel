<script setup lang="ts">
import { ref, watch, nextTick } from 'vue'
import { asking } from '../state'

const el = ref<HTMLDialogElement>()
watch(asking, async a => {
  await nextTick()
  if (a && !el.value?.open) el.value?.showModal()
})
function answer(ok: boolean) {
  const a = asking.value
  asking.value = null
  el.value?.close()
  a?.resolve(ok)
}
</script>

<template>
  <dialog ref="el" @cancel.prevent="answer(false)">
    <template v-if="asking">
      <h2>{{ asking.title }}</h2>
      <p>{{ asking.text }}</p>
      <div class="acts">
        <button @click="answer(false)">取消</button>
        <button :class="asking.danger ? 'danger' : 'main'" @click="answer(true)">{{ asking.yes }}</button>
      </div>
    </template>
  </dialog>
</template>
