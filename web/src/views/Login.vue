<script setup lang="ts">
import { computed, ref } from 'vue'
import { post } from '../api'
import { act, session, loadSession } from '../state'

const password = ref('')
const again = ref('')
const error = ref('')
const busy = ref(false)
const setup = computed(() => session.value?.setup)

async function submit() {
  if (busy.value) return
  error.value = ''
  if (setup.value && password.value !== again.value) {
    error.value = '两次输入的密码不一致'
    return
  }
  busy.value = true
  try {
    await post(setup.value ? 'setup' : 'login', { password: password.value })
    await loadSession()
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="login card accent">
    <span class="logo"><i>L</i>LPanel</span>
    <p class="eyebrow">{{ setup ? '首次设置' : '管理员登录' }}<em>{{ setup ? 'Setup' : 'Sign in' }}</em></p>
    <h1 style="margin:6px 0 8px">{{ setup ? '设置管理员密码' : '欢迎回来' }}</h1>
    <template v-if="setup && !session?.local">
      <p class="s">还没有设置管理员密码。为了安全，第一次设置只能在服务器本机进行：</p>
      <ul class="s">
        <li>在服务器上用浏览器打开 <span class="mono">http://127.0.0.1:17880</span></li>
        <li>或在服务器上运行 <span class="mono">LPanel passwd</span></li>
      </ul>
      <button @click="act(loadSession)">已设置，刷新</button>
    </template>
    <form v-else :aria-busy="busy" @submit.prevent="submit" @input="error = ''">
      <p class="s">{{ setup ? '第一次使用，请设置管理员密码（至少 6 个字符）。' : '请输入管理员密码。' }}</p>
      <input v-model="password" type="password" :autocomplete="setup ? 'new-password' : 'current-password'" aria-label="密码" placeholder="密码" required autofocus>
      <input v-if="setup" v-model="again" type="password" autocomplete="new-password" aria-label="再输入一次" placeholder="再输入一次" required>
      <p v-if="error" class="note bad" style="margin:0" role="alert">{{ error }}</p>
      <button class="main" :disabled="busy">{{ busy ? '正在登录…' : setup ? '设置并登录' : '登录' }}</button>
    </form>
  </div>
</template>
