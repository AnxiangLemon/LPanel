<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { session, route, offline, loadSession, connect, logout, toast, isDark, toggleTheme } from './state'
import Login from './views/Login.vue'
import Home from './views/Home.vue'
import ProjectPage from './views/Project.vue'
import ProjectForm from './views/ProjectForm.vue'
import Audit from './views/Audit.vue'
import SettingsPage from './views/Settings.vue'
import Dialog from './parts/Dialog.vue'

const failed = ref('')
async function start() {
  failed.value = ''
  try { await loadSession() } catch (e) { failed.value = (e as Error).message }
}
onMounted(start)
watch(() => session.value?.authed, a => a && connect(), { immediate: true })
const page = computed(() => route.parts[0] || '')
const nav = [['', '项目'], ['audit', '操作记录'], ['settings', '设置']]
const current = (k: string) => page.value === k || (k === '' && (page.value === 'p' || page.value === 'new'))
</script>

<template>
  <button
    v-if="!session || !session.authed" class="icon-btn float-theme"
    :aria-label="isDark ? '切换到浅色模式' : '切换到深色模式'" :title="isDark ? '切换到浅色模式' : '切换到深色模式'"
    @click="toggleTheme"
  >
    <svg v-if="isDark" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" aria-hidden="true"><circle cx="10" cy="10" r="3.6" /><path d="M10 2.5v2M10 15.5v2M2.5 10h2M15.5 10h2M4.7 4.7l1.4 1.4M13.9 13.9l1.4 1.4M15.3 4.7l-1.4 1.4M6.1 13.9l-1.4 1.4" /></svg>
    <svg v-else viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M16.5 12.6A6.8 6.8 0 0 1 7.4 3.5a7 7 0 1 0 9.1 9.1Z" /></svg>
  </button>
  <div v-if="!session" class="login card accent">
    <span class="logo"><i>L</i>LPanel</span>
    <p v-if="failed" class="s" style="margin-top:10px">{{ failed }}</p>
    <button v-if="failed" style="margin-top:16px" @click="start">重试</button>
  </div>
  <Login v-else-if="!session.authed" />
  <template v-else>
    <header>
      <div class="wrap">
        <a class="logo" href="#/"><i>L</i>LPanel<small v-if="session.version">{{ session.version }}</small></a>
        <nav>
          <a v-for="[k, n] in nav" :key="k" :href="'#/' + k" :aria-current="current(k) ? 'page' : undefined">{{ n }}</a>
        </nav>
        <span class="who">
          <span class="me">{{ session.can_change ? '管理员' : '管理员 · 远程（只能运维操作）' }}</span>
          <button
            class="sm icon-btn" :aria-label="isDark ? '切换到浅色模式' : '切换到深色模式'"
            :title="isDark ? '切换到浅色模式' : '切换到深色模式'" @click="toggleTheme"
          >
            <svg v-if="isDark" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" aria-hidden="true"><circle cx="10" cy="10" r="3.6" /><path d="M10 2.5v2M10 15.5v2M2.5 10h2M15.5 10h2M4.7 4.7l1.4 1.4M13.9 13.9l1.4 1.4M15.3 4.7l-1.4 1.4M6.1 13.9l-1.4 1.4" /></svg>
            <svg v-else viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M16.5 12.6A6.8 6.8 0 0 1 7.4 3.5a7 7 0 1 0 9.1 9.1Z" /></svg>
          </button>
          <button class="sm" title="退出当前浏览器的登录状态，不影响服务器上的面板和项目" @click="logout">退出登录</button>
        </span>
      </div>
    </header>
    <main class="wrap">
      <div v-if="offline" class="note warn">与面板的连接已断开，正在重连…</div>
      <Home v-if="page === ''" />
      <ProjectPage v-else-if="page === 'p' && route.parts[1]" :key="route.parts[1]" :id="route.parts[1]" :tab="route.parts[2] || 'overview'" />
      <ProjectForm v-else-if="page === 'new'" />
      <Audit v-else-if="page === 'audit'" />
      <SettingsPage v-else-if="page === 'settings'" />
      <p v-else class="s">页面不存在。<a href="#/">返回项目列表</a></p>
    </main>
  </template>
  <Dialog />
  <div class="toast" :class="{ on: toast.on, err: toast.error }" role="status" aria-live="polite">{{ toast.text }}</div>
</template>
