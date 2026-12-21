<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { get, post, type Settings } from '../api'
import { act, confirm, guardLeave, offline, say, snap } from '../state'
import CopyButton from '../parts/CopyButton.vue'

const s = ref<Settings | null>(null)
const loadError = ref('')
async function load() {
  loadError.value = ''
  try {
    s.value = await get<Settings>('settings')
  } catch (e) {
    loadError.value = (e as Error).message
  }
}
load()
const old = ref('')
const next = ref('')
const again = ref('')
const error = ref('')
const changing = ref(false)
const restarting = ref(false)
const repeat = ref<HTMLInputElement>()
onBeforeUnmount(guardLeave(() => !!(next.value || again.value), '新密码尚未提交，离开后需要重新填写。'))

const exposed = computed(() => s.value && !/^(127\.|localhost|\[::1\])/.test(s.value.listen))
const ver = (v?: string) => (v && /^\d/.test(v) ? 'v' + v : v || '')

async function change() {
  if (changing.value) return
  error.value = ''
  if (next.value !== again.value) {
    error.value = '两次输入的新密码不一致'
    repeat.value?.focus()
    return
  }
  changing.value = true
  try {
    await post('password', { password: old.value, new: next.value })
    old.value = next.value = again.value = ''
    say('密码已修改，其他浏览器需要重新登录')
  } catch (e) {
    error.value = (e as Error).message // shown beside the form, like the check above
  } finally {
    changing.value = false
  }
}

async function restartGate() {
  if (restarting.value || !snap.value?.gate) return
  const pid = snap.value.gate.pid
  if (!(await confirm('重启流量入口？', '所有启用平滑更新的项目，入口端口会中断约 1 秒，已连接的 WebSocket 会断开；被管理的业务程序本身不会重启。一般只在升级面板后需要。', '重启'))) return
  if (offline.value || snap.value?.gate?.pid !== pid) return say('流量入口状态已变化，请重新确认。', true)
  restarting.value = true
  try { await act(() => post('gate/restart'), '流量入口已重启') }
  finally { restarting.value = false }
}
</script>

<template>
  <div class="page-head">
    <div>
      <p class="eyebrow">面板设置<em>Settings</em></p>
      <h1>设置</h1>
      <p class="lead">下面的配置只能在服务器上修改 <span class="mono">config.toml</span>，重启面板后生效，正在运行的项目不受影响。</p>
    </div>
  </div>
  <template v-if="s">
    <div v-if="exposed && !s.https" class="note warn">面板对外开放且未启用 HTTPS，同一网络中的人可能截获登录密码。建议只在可信内网或 VPN 中使用，或配置证书。</div>
    <section class="card">
      <div class="card-head">
        <h2>面板配置<em>Config</em></h2>
        <span class="pill" :class="s.service ? 'green' : ''">{{ s.service ? '系统服务' : '普通程序' }}</span>
        <span class="pill gold push">{{ ver(s.version) }}</span>
      </div>
      <div class="field"><span>监听地址</span><span><span class="mono">{{ s.listen }}</span> <span class="pill cn" :class="s.https ? 'green' : exposed ? 'amber' : ''">{{ s.https ? 'HTTPS' : exposed ? '对外开放 · HTTP' : '仅本机' }}</span></span></div>
      <div class="field"><span>远程变更</span><span>{{ s.allow_remote_changes ? '已开启：远程也能添加项目、修改启动命令、上传版本' : '未开启：只有在服务器本机才能添加项目、修改启动命令、上传版本' }}</span></div>
      <div class="field"><span>允许的来源</span><span class="mono">{{ s.allow_ips?.length ? s.allow_ips.join(', ') : '不限制' }}</span></div>
      <div class="field"><span>登录有效期</span><span>{{ s.session_hours }} 小时</span></div>
      <div class="field">
        <span>控制台日志</span><span>单个 {{ s.log_size_mb }} MB，保留 {{ s.log_keep }} 份</span>
        <small v-if="s.log_total_mb">各项目合计超过 {{ s.log_total_mb }} MB 时优先清理旧归档，保留正在写入的日志。</small>
      </div>
      <div class="field"><span>面板数据目录</span><span class="mono">{{ s.dir }} <CopyButton v-if="s.dir" :text="s.dir" label="复制面板数据目录" /></span></div>
    </section>
  </template>
  <div v-else-if="loadError" class="note bad head" role="alert">
    <span>面板配置加载失败，{{ loadError }}</span>
    <button type="button" class="sm push" @click="load">重试</button>
  </div>
  <p v-else class="s" role="status">正在读取面板配置…</p>

  <div class="two" style="margin-top:18px">
    <section class="card pad">
      <p class="eyebrow">修改密码<em>Password</em></p>
      <form style="display:grid;gap:10px;margin-top:16px" :inert="changing" :aria-busy="changing" @submit.prevent="change" @input="error = ''">
        <input v-model="old" type="password" autocomplete="current-password" placeholder="当前密码" aria-label="当前密码" required>
        <input v-model="next" type="password" autocomplete="new-password" placeholder="新密码（至少 6 个字符）" aria-label="新密码" required>
        <input ref="repeat" v-model="again" type="password" autocomplete="new-password" placeholder="再输入一次新密码" aria-label="再输入一次新密码" required>
        <p v-if="error" class="note bad" style="margin:0" role="alert">{{ error }}</p>
        <button class="main" :disabled="changing" style="justify-self:start">{{ changing ? '提交中…' : '修改密码' }}</button>
      </form>
      <p class="s" style="margin-top:14px">忘记密码时，在服务器上运行 <span class="mono">LPanel passwd</span> 重新设置。</p>
    </section>
    <section class="card pad">
      <div class="chart-top">
        <p class="eyebrow">流量入口<em>Gate</em></p>
        <span v-if="snap?.gate" class="st ok">运行中</span>
        <span v-else class="st off">未运行</span>
      </div>
      <template v-if="snap?.gate">
        <p class="sub" style="margin-top:6px">PID {{ snap.gate.pid }} · {{ ver(snap.gate.version) }}</p>
        <p v-if="s && snap.gate.version !== s.version" class="note warn" style="margin:12px 0 0;font-size:13.5px">
          流量入口还是 {{ ver(snap.gate.version) }}，面板已升级到 {{ ver(s.version) }}。可以在访问少的时候点下面的“重启流量入口”同步版本。
        </p>
        <ul class="feed">
          <li v-for="r in snap.gate.routes" :key="r.id">
            <b>{{ r.id }}</b>
            <span class="mono">{{ r.listen }} → {{ r.target || '暂停接收' }}<span v-if="r.error" class="s"> · {{ r.error }}</span></span>
            <span class="s num">进行中 {{ r.inflight }} · 长连接 {{ r.upgraded }}</span>
          </li>
        </ul>
        <button style="margin-top:14px" :disabled="restarting || offline" @click="restartGate">{{ restarting ? '正在重启…' : '重启流量入口' }}</button>
      </template>
      <p v-else class="s" style="margin-top:12px">启用了平滑更新的项目启动时，面板会自动启动它。</p>
    </section>
  </div>
</template>
