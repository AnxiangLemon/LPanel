<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, reactive, ref, shallowRef, watch } from 'vue'
import { call, get, type Project, type View } from '../api'
import { confirm, go, guardLeave, route, say, session } from '../state'
import { projectControls } from '../projectControls'
import * as A from '../actions'
import { errorField, preset, projectFields, projectForSave, shouldConfirmExeSync, suggestedSlots } from '../projectForm'
import Pick from '../parts/Pick.vue'

const props = defineProps<{ v?: View }>()
const id = props.v?.id
const loaded = ref(!id)
const loadError = ref('')
const form = ref<HTMLFormElement>()
const saving = ref(false)
const savedProject = shallowRef<Project>()
const waits = [{ seconds: '30', label: '30 秒' }, { seconds: '120', label: '2 分钟' }, { seconds: '300', label: '5 分钟' }]

const f = reactive(projectFields())

// What was last loaded or saved; leaving with other input asks first.
const clean = ref(JSON.stringify(f))
const changed = computed(() => loaded.value && JSON.stringify(f) !== clean.value)
const settle = () => (clean.value = JSON.stringify(f))
onBeforeUnmount(guardLeave(() => changed.value))
async function restore() {
  if (!changed.value || !(await confirm('还原修改？', '将恢复到上次保存的设置，本次未保存的内容会丢失。', '还原', true))) return
  Object.assign(f, JSON.parse(clean.value))
  say('已还原到上次保存的设置')
}

async function load() {
  if (!id) return
  loadError.value = ''
  try {
    const p = await get<Project>(`projects/${encodeURIComponent(id)}`)
    savedProject.value = p
    Object.assign(f, projectFields(p))
    settle()
    loaded.value = true
  } catch (e) {
    loadError.value = (e as Error).message
  }
}
load()

const watchOnly = computed(() => f.mode === 'watch')
watch(() => f.up && !watchOnly.value, enabled => {
  if (!enabled) f.sync_exe = false
})
const clearingLaunch = computed(() => watchOnly.value && savedProject.value && savedProject.value.mode !== 'watch')
const modes = [
  { value: 'guard', label: '守护', hint: '意外退出后自动重启' },
  { value: 'manual', label: '手动', hint: '由我启动和停止，退出后不重启' },
  { value: 'watch', label: '只看不动', hint: '已经在运行的程序（如 Redis），只查看状态和日志' },
]
const checks = computed(() => [
  { value: '', label: watchOnly.value ? '连接端口（默认）' : f.up ? '仅在发布时检查端口' : '不检查' },
  { value: 'tcp', label: '连接端口', hint: '端口能连上就算正常' },
  { value: 'http', label: '访问网页（HTTP）', hint: '检查网页能否正常打开，也可核对返回的内容' },
])
// Common setups for a new project: each one fills the fields it needs, and
// everything it leaves alone keeps its default.
const scenes = [
  { value: 'plain', label: '普通程序', hint: '后台常驻运行，意外退出后自动重启' },
  { value: 'web', label: '普通网站', hint: '定时打开网页检查是否正常，适合只运行一份的网站' },
  { value: 'rollout', label: '网站 · 平滑更新', hint: '先检查新版，再让访客使用。适合能同时运行两份的网站' },
  { value: 'watch', label: '已经在运行的程序', hint: '例如 Redis，只查看状态和日志，不干涉启停' },
]
const sceneTips: Record<string, string> = {
  plain: '填写名称和可执行文件即可添加，其他设置保持默认即可。',
  web: '填写网站程序的路径和端口，默认检查首页。需要上传新版并自动切换时，选择“网站 · 平滑更新”。',
  rollout: '访客始终使用同一个端口。网站程序需要支持更换端口，第一次接入前请先停掉占用访问端口的程序。',
  watch: '只需填写名称和端口，面板不会启动、停止或修改它。',
}
const scene = ref('plain')
// Changing the management mode directly should also update the selected card.
// Do not reapply a preset here, as it would overwrite manual choices.
watch(watchOnly, watching => {
  if (id) return
  if (watching) scene.value = 'watch'
  else if (scene.value === 'watch') scene.value = f.up ? 'rollout' : f.htype === 'http' ? 'web' : 'plain'
})
function chooseScene(s: string) {
  if (scene.value === s) return
  const fresh = !changed.value
  scene.value = s
  Object.assign(f, preset(s))
  if (fresh) settle()
}
function moveScene(e: KeyboardEvent) {
  const delta = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 }[e.key]
  if (!delta) return
  e.preventDefault()
  const i = scenes.findIndex(s => s.value === scene.value)
  const next = (i + delta + scenes.length) % scenes.length
  chooseScene(scenes[next].value)
  const group = e.currentTarget as HTMLElement
  group.querySelectorAll('button')[next].focus()
}

const website = computed(() => !watchOnly.value && (f.up || f.htype === 'http' || scene.value === 'web'))
function toggleRollout() {
  if (!id) scene.value = f.up ? 'rollout' : 'web'
  if (f.up && !f.htype) f.htype = 'http'
}
const startup = ref<HTMLDetailsElement>()
const hasPort = computed(() => f.args.includes('{{port}}') || /^[^=\n]+=.*\{\{port\}\}/m.test(f.env))
const portHint = computed(() => f.portMethod === 'arg' ? '--port={{port}}' : 'PORT={{port}}')
function editPort() {
  if (!hasPort.value) f.portMethod = 'custom'
  if (startup.value) startup.value.open = true
  const env = f.env.includes('{{port}}') || /^\s*port\s*=/im.test(f.env)
  nextTick(() => document.getElementById(env ? 'f-env' : 'f-args')?.focus())
}
function useHTTP() {
  f.htype = 'http'
  nextTick(() => document.getElementById('f-hp')?.focus())
}

// The name follows the program's file name until the user types their own.
let autoName = ''
watch(() => f.exe, exe => {
  if (id || (f.name && f.name !== autoName)) return
  const base = exe.trim().replace(/["']/g, '').split(/[\\/]/).pop() || ''
  autoName = base.replace(/\.(exe|bat|cmd|ps1|sh|jar|py|js)$/i, '').slice(0, 60)
  f.name = autoName
})

const autoSlots = computed(() => suggestedSlots(Number(f.port)))

// Preview the directory derived from the executable path so "leave blank" is unambiguous.
const defaultWorkdir = computed(() => {
  const s = f.exe.trim().replace(/^["']|["']$/g, '')
  const i = Math.max(s.lastIndexOf('\\'), s.lastIndexOf('/'))
  return i > 0 ? s.slice(0, i) : ''
})

const stops = [
  { value: 'signal', label: '通知程序退出', hint: 'Windows 发送 Ctrl+C，Linux 发送 SIGTERM' },
  { value: 'file', label: '创建停止文件', hint: '程序发现文件后自行退出' },
]

const error = ref('')
const invalid = shallowRef<HTMLElement>()
const errorRow = computed(() => invalid.value?.closest('.field'))
function clearError() {
  invalid.value?.removeAttribute('aria-invalid')
  invalid.value?.removeAttribute('aria-errormessage')
  invalid.value = undefined
  error.value = ''
}
watch(f, clearError)
async function showError(e: Error, submitted?: Project) {
  const field = errorField(e, submitted)
  const input = field ? form.value?.querySelector<HTMLElement>('#' + field) : null
  if (input) {
    // An advanced option can be inside two collapsed sections.
    for (let d = input.closest('details'); d; d = d.parentElement?.closest('details') ?? null) d.open = true
    input.setAttribute('aria-invalid', 'true')
    input.setAttribute('aria-errormessage', 'project-error')
    invalid.value = input
  }
  error.value = e.message
  await nextTick()
  const target = input || form.value?.querySelector<HTMLElement>('#project-error')
  target?.focus({ preventScroll: true })
  target?.scrollIntoView({ block: 'center' })
}

const busy = computed(() => props.v?.task && !props.v.task.retry)
function saveKey(e: KeyboardEvent) {
  if (!(e.ctrlKey || e.metaKey) || e.altKey || e.shiftKey || e.isComposing || e.key.toLowerCase() !== 's') return
  e.preventDefault()
  if (!e.repeat) save()
}

async function save() {
  if (saving.value || busy.value || (props.v && A.pending(props.v))) return
  clearError()
  let p: Project | undefined
  try {
    p = projectForSave(f, savedProject.value)
    if (clearingLaunch.value && !(await confirm('改为只看不动？', '保存后会清除项目的启动、停止和平滑更新设置，包括启动参数和环境变量。程序文件和日志会保留。', '确认更改', true))) return
    if (shouldConfirmExeSync(p, savedProject.value)) {
      const text = `每次切换或回退成功后，面板会覆盖以下路径的主程序，文件不存在时会创建。\n${p.exe}\n\n本次保存不会改动文件。保存后可在“更新”页点“立即同步当前版本”。原配置和依赖文件保持不变。`
      if (!(await confirm('开启原程序同步？', text, '确认并保存', true))) return
    }
    if (!form.value) return
    const focus = document.activeElement
    saving.value = true
    const r = await call<{ id: string }>(id ? 'PUT' : 'POST', id ? `projects/${encodeURIComponent(id)}` : 'projects', p)
    if (!form.value) return
    if (clearingLaunch.value) {
      // The server has now discarded these fields. Keep drafts intact up to
      // this point, including on cancellation or a failed save.
      p = {
        ...p, exe: '', workdir: '', args: null, args_if_saved: null, wait_for: null, auto_start: false,
        logs: { ...p.logs, discard: false },
        update: { enabled: false, public: false, block: null, slots: null, keep: 0, start_timeout: 0, drain_timeout: 0 },
      }
      Object.assign(f, projectFields(p))
    } else if (id && f.up && !watchOnly.value && !hasPort.value) {
      // Show the saved shortcut in the actual start settings on subsequent edits.
      const launch = projectFields(p)
      f.args = launch.args
      f.env = launch.env
      f.portMethod = ''
    }
    savedProject.value = p
    settle()
    say(id ? '已保存' : '已添加')
    if (!id) go(`p/${r.id}`)
    else if (focus instanceof HTMLElement && form.value.contains(focus)) {
      saving.value = false
      await nextTick()
      if (document.activeElement === document.body) focus.focus({ preventScroll: true })
    }
  } catch (e) {
    saving.value = false
    await showError(e as Error, p)
  } finally {
    saving.value = false
  }
}

const controls = computed(() => props.v && projectControls(props.v, true))
const hint = computed(() => {
  const v = props.v
  if (!v) return ''
  if (v.waiting_child) return '正在确认子进程，请稍后再移除项目。'
  if (v.old_overdue) return '请先在“更新”页处理未退出的版本，再移除项目。'
  if (v.slots?.some(s => s.state === 'drain')) return '请等待旧版本退出，再移除项目。'
  if (v.phase === 'unknown') return '请先确认项目进程状态，再移除项目。'
  if (controls.value?.retrying) return f.mode === 'guard' ? '下次重试会使用新设置。也可以先在上方停止重试。' : '保存后将停止自动重试。'
  if (v.task) return '请等待当前操作完成，再保存或移除项目。'
  if (!controls.value?.remove) return '修改启动设置后需要重启才生效。移除前请先停止项目。'
  return ''
})
async function remove() {
  if (props.v && await A.remove(props.v)) {
    settle()
    if (route.parts[0] === 'p' && route.parts[1] === id) go('')
  }
}
const vars = '{{port}} {{deploy_id}} {{slot}} {{release_dir}}'
</script>

<template>
  <template v-if="!id">
    <a class="back" href="#/">← 返回项目列表</a>
    <div class="page-head">
      <div>
        <p class="eyebrow">新建项目<em>New project</em></p>
        <h1>添加项目</h1>
      </div>
    </div>
  </template>
  <p v-if="!loaded && !loadError" class="s">加载中…</p>
  <div v-if="loadError" class="note bad head" role="alert">
    <span>{{ loadError }}</span>
    <button class="sm" @click="load">重新加载</button>
  </div>
  <form v-if="loaded" ref="form" novalidate :inert="saving || (v && A.pending(v))" :aria-busy="saving" @submit.prevent="save" @keydown="saveKey">
    <section v-if="!id" class="card pad" style="margin-bottom:16px">
      <p class="eyebrow">第一步 · 选择场景<em>Preset</em></p>
      <div class="scenes" role="radiogroup" aria-label="这是什么程序" @keydown="moveScene">
        <button
          v-for="s in scenes" :key="s.value" type="button" role="radio"
          class="scene-card" :aria-checked="scene === s.value" :tabindex="scene === s.value ? 0 : -1" @click="chooseScene(s.value)"
        >
          <b>{{ s.label }}</b>
          <small>{{ s.hint }}</small>
        </button>
      </div>
      <p class="s" style="margin-top:12px">{{ sceneTips[scene] }}</p>
    </section>
    <section class="card">
      <div class="card-head"><h2>{{ website ? '网站设置' : '基本信息' }}<em>Basics</em></h2></div>
      <div class="field"><label for="f-name">名称</label><input id="f-name" v-model="f.name" required maxlength="60" :placeholder="watchOnly ? '例如 Redis' : '可自行命名，也可先填程序路径自动取名'"></div>
      <div class="field">
        <label for="f-mode">管理方式</label>
        <Pick id="f-mode" v-model="f.mode" :options="modes" wide />
        <small v-if="clearingLaunch" style="color:var(--warn)">保存后会清除面板中的启动、停止和平滑更新设置。程序文件和日志会保留。</small>
        <small v-else-if="watchOnly">面板只查看状态和日志，不干涉启停。</small>
      </div>
      <div v-if="!watchOnly" class="field">
        <label for="f-exe">{{ website ? '网站程序路径' : '可执行文件' }}</label>
        <input id="f-exe" v-model="f.exe" class="mono" required placeholder="服务器上的完整文件路径" aria-describedby="exe-hint">
        <small v-if="v?.updates && v.release && f.up" id="exe-hint">面板从版本目录启动。请保留登记路径和工作目录，{{ f.sync_exe ? '原文件删除后下次同步会重建' : '原文件可以删除' }}。改主程序名或关闭平滑更新时，这里的文件必须存在。</small>
        <small v-else-if="v?.updates && v.release" id="exe-hint">关闭平滑更新后，面板将直接启动这里的程序。保存前请确认文件存在且版本正确。</small>
        <small v-else id="exe-hint">Windows 例如 <span class="mono">D:\apps\site.exe</span>，Linux 例如 <span class="mono">/opt/site/site</span>。<template v-if="f.up">首次导入只复制主程序。需要随附依赖时，请在“更新”页上传压缩包。</template></small>
      </div>
      <div class="field">
        <label for="f-port">{{ website ? '访问端口' : '端口' }}</label>
        <input id="f-port" v-model="f.port" inputmode="numeric" placeholder="例如 8080" :required="(!watchOnly && f.up) || ((watchOnly || !!f.htype) && !f.haddr.trim())">
        <small>{{ watchOnly ? '用于检查是否在线' : f.up ? '访客使用的固定端口，由面板的流量入口监听。' : f.htype ? '填写程序实际监听的端口。面板会连接这个端口检查网站。' : '启动前检查端口是否被占用，可留空' }}</small>
      </div>
      <div v-if="f.up && !watchOnly" class="field">
        <span id="port-label">程序端口</span>
        <div class="head" role="group" aria-labelledby="port-label">
          <template v-if="!hasPort">
            <button id="port-arg" type="button" class="sm" :aria-pressed="f.portMethod === 'arg'" @click="f.portMethod = 'arg'">使用 --port 参数</button>
            <button type="button" class="sm" :aria-pressed="f.portMethod === 'env'" @click="f.portMethod = 'env'">使用 PORT 环境变量</button>
          </template>
          <span v-else class="pill green cn">已在启动设置中指定</span>
          <button type="button" class="sm" :aria-pressed="!hasPort && f.portMethod === 'custom'" @click="editPort">{{ hasPort ? '查看设置' : '自行填写' }}</button>
        </div>
        <small v-if="!hasPort && !f.portMethod">按网站支持的方式选一项。例如平时用 site --port=8080 启动，就选第一项。{{ id ? '端口不能改时请关闭平滑更新。' : '端口不能改时请选择“普通网站”。' }}</small>
        <small v-else-if="!hasPort && f.portMethod === 'custom'">在下方启动参数或环境变量中，把原端口号换成 <span v-pre>{{port}}</span>。</small>
        <small v-else>
          <template v-if="!hasPort">保存时自动添加 <span class="mono">{{ portHint }}</span>。</template>
          <template v-if="autoSlots[0]">新旧版本分别使用 {{ f.slot1 || autoSlots[0] }} 和 {{ f.slot2 || autoSlots[1] }}，可在平滑更新的高级选项中修改。</template>
        </small>
      </div>
      <div v-if="website && f.htype === 'http'" class="field">
        <label for="f-hp">检查页面</label>
        <input id="f-hp" v-model="f.hpath" class="mono" placeholder="/" pattern="/.*" title="填写以 / 开头的路径，如 /ready">
        <small>默认检查首页 /。如果首页会跳转或要登录，请填一个无需登录就能打开的路径，如 /ready。</small>
        <small v-if="f.up">新版连续 3 次返回 {{ f.hstatus || '200' }} 后才会接收新请求。{{ f.haddr ? '当前使用自定义检查地址，请确认它指向新版。' : '切换后会再从访问端口检查一次。' }}</small>
      </div>
      <div v-else-if="website && f.up" class="field">
        <span>检查页面</span>
        <div class="head"><span class="pill amber cn">仅检查端口</span><button class="sm" type="button" @click="useHTTP">改用网页检查</button></div>
        <small>即使网页显示错误，端口也可能连得上。建议改用网页检查。</small>
      </div>
      <template v-if="!watchOnly">
        <div class="field"><span>随面板启动</span><label class="check"><input v-model="f.auto_start" type="checkbox">面板启动时自动恢复运行（你手动停止的项目不会被拉起）</label></div>
        <div v-if="f.up" class="field"><span>访问范围</span><label class="check"><input v-model="f.public" type="checkbox">允许其他电脑访问这个端口（默认仅本机）</label></div>
      </template>
    </section>

    <details v-if="!watchOnly" ref="startup" class="card" style="margin-top:16px" :open="!website">
      <summary><b>启动设置</b><em>Launch</em><small>工作目录、启动参数和环境变量</small></summary>
      <div class="field"><label for="f-dir">工作目录</label><input id="f-dir" v-model="f.workdir" class="mono" :placeholder="defaultWorkdir ? `留空默认使用 ${defaultWorkdir}` : '留空使用程序所在的目录'"></div>
      <div v-if="session?.platform?.startsWith('linux/')" class="field">
        <label for="f-user">运行用户 / 组</label>
        <div class="row">
          <input id="f-user" v-model="f.user" class="mono" placeholder="用户名或 UID" aria-label="运行用户" aria-describedby="user-hint" autocomplete="off">
          <input id="f-group" v-model="f.group" class="mono" placeholder="组名或 GID" aria-label="运行组" aria-describedby="user-hint" autocomplete="off">
        </div>
        <small id="user-hint">留空沿用面板账号。可指定服务器上已有的用户，默认使用该用户的主组。</small>
      </div>
      <div class="field"><label for="f-args">启动参数</label><textarea id="f-args" v-model="f.args" rows="3" placeholder="每行写一个参数（参数名和值分两行，或写成 --key=value）"></textarea><small>逐项传入，不会按空格拆分。可用占位符 {{ vars }}</small></div>
      <div class="field"><label for="f-env">环境变量</label><textarea id="f-env" v-model="f.env" rows="3" placeholder="NAME=VALUE，每行一个"></textarea><small v-if="f.up">例如 <span v-pre>APP_PORT={{port}}</span>，变量名以程序说明为准。</small></div>
      <div class="field"><label for="f-wait">启动前等待</label><textarea id="f-wait" v-model="f.wait_for" rows="2" placeholder="127.0.0.1:6379"></textarea><small>这些地址能连通后才启动，每行一个。适合依赖 Redis、数据库的程序</small></div>
    </details>

    <details class="card" style="margin-top:16px">
      <summary><b>健康检查</b><em>Health</em><span class="pill cn">{{ checks.find(c => c.value === f.htype)?.label }}</span><small>运行期间检查失败只提示，不会自动重启</small></summary>
      <div class="field">
        <label for="f-ht">方式</label>
        <Pick id="f-ht" v-model="f.htype" :options="checks" wide />
      </div>
      <template v-if="f.htype">
        <div class="field"><label for="f-ha">检查地址</label><input id="f-ha" v-model="f.haddr" class="mono" placeholder="通常留空，自动检查本机的程序端口"><small v-if="f.up">建议留空。固定地址可能检查到旧版。如需指定主机，请用 <span v-pre>{{port}}</span> 表示程序端口。</small></div>
        <template v-if="f.htype === 'http'">
          <div v-if="watchOnly" class="field"><label for="f-hp">路径</label><input id="f-hp" v-model="f.hpath" class="mono"></div>
          <div class="field"><label for="f-hs">期望状态码</label><input id="f-hs" v-model="f.hstatus" inputmode="numeric"></div>
          <div class="field"><label for="f-hb">响应内容规则</label><input id="f-hb" v-model="f.hbody" class="mono" placeholder="正则，可留空"><small>可选正则。若含括号，第 1 个捕获组会作为数据标识，平滑更新时要求新旧两版一致（如数据库摘要）</small></div>
        </template>
        <div class="field"><label for="f-hi">间隔 / 超时（秒）</label><div class="row"><input id="f-hi" v-model="f.hinterval" inputmode="numeric" aria-label="间隔"><input id="f-htimeout" v-model="f.htimeout" inputmode="numeric" aria-label="超时"></div></div>
      </template>
    </details>

    <details v-if="!watchOnly" class="card" style="margin-top:16px">
      <summary><b>停止方式</b><em>Stop</em><small>默认通知程序自行退出，通常无需修改</small></summary>
      <div class="field">
        <label for="f-sm">停止方式</label>
        <Pick id="f-sm" v-model="f.stop_method" :options="stops" wide />
      </div>
      <div v-if="f.stop_method === 'file'" class="field"><label for="f-sf">停止文件路径</label><input id="f-sf" v-model="f.stop_file" class="mono" required placeholder="{{release_dir}}/stop-{{deploy_id}}.request"><small>停止时面板会创建此空文件通知程序自行退出，退出后自动清理</small></div>
      <div class="field"><label for="f-st">等待退出（秒）</label><input id="f-st" v-model="f.stop_timeout" inputmode="numeric"><small>超时后不会自动强制结束，由你决定是否强制结束</small></div>
    </details>

    <details class="card" style="margin-top:16px">
      <summary><b>日志</b><em>Logs</em><small>默认自动收集程序的控制台输出。程序另外写了日志文件、想在面板里一起看时再填</small></summary>
      <div v-if="!watchOnly" class="field"><span>控制台输出</span><label class="check"><input v-model="f.discard" type="checkbox">不收集控制台输出（程序已自行写日志文件时可勾选，节省磁盘）</label></div>
      <div class="field"><label for="f-files">日志文件</label><textarea id="f-files" v-model="f.files" rows="3" placeholder="D:\apps\demo\logs\*.log"></textarea><small>只读，可用 * 匹配，每行一个</small></div>
    </details>

    <details v-if="!watchOnly" class="card" style="margin-top:16px">
      <summary><b>平滑更新</b><em>Rollout</em><span class="pill cn">{{ f.up ? '已启用' : '关闭' }}</span><small>{{ f.up ? `等待已有请求完成，最多 ${f.drain_timeout || '—'} 秒` : '先启动新版，检查通过后再切换访问' }}</small></summary>
      <div class="field"><span>启用</span><label class="check"><input v-model="f.up" type="checkbox" @change="toggleRollout">网站支持同时运行两个版本，并能指定不同的端口</label></div>
      <template v-if="f.up">
        <div class="field">
          <span>独立运行</span>
          <label class="check"><input v-model="f.sync_exe" type="checkbox" aria-describedby="sync-hint">同步到原程序路径</label>
          <small id="sync-hint">切换或回退成功后会自动覆盖原主程序。保存设置不改动文件，需立即复制时请在“更新”页点“立即同步当前版本”。配置和依赖文件保持不变，独立启动时请自行准备所需参数。</small>
        </div>
        <div class="field">
          <label for="f-drain">等待请求完成（秒）</label>
          <div class="head">
            <input id="f-drain" v-model="f.drain_timeout" class="mono" inputmode="numeric" required style="max-width:104px" aria-describedby="drain-hint">
            <button v-for="w in waits" :key="w.seconds" type="button" class="sm" :aria-pressed="f.drain_timeout === w.seconds" @click="f.drain_timeout = w.seconds">{{ w.label }}</button>
          </div>
          <small id="drain-hint">默认 30 秒。经常上传或下载大文件时可以调长，最多 3600 秒。请求提前完成就提前退出，超过时限仍可能中断。</small>
          <small>切换和自动切回都使用这个时限。只改等待时间无需重启，从下次更新生效。</small>
        </div>
        <details class="adv">
          <summary>高级选项<small>一般不用改</small></summary>
          <div class="field"><label for="f-s1">内部端口</label><div class="row"><input id="f-s1" v-model="f.slot1" inputmode="numeric" :placeholder="autoSlots[0] || '8081'" aria-label="内部端口 1"><input id="f-s2" v-model="f.slot2" inputmode="numeric" :placeholder="autoSlots[1] || '8082'" aria-label="内部端口 2"></div><small>留空会建议两个相邻的端口。请确保其他程序没有使用它们。</small></div>
          <div class="field"><label for="f-kp">保留版本数</label><input id="f-kp" v-model="f.keep" inputmode="numeric"><small>可以回退到的旧版本数量</small></div>
          <div class="field">
            <label for="f-required">必需文件</label>
            <textarea id="f-required" v-model="f.required_files" rows="2" placeholder="static/index.html&#10;templates/main.html" aria-describedby="required-hint"></textarea>
            <small id="required-hint">可选。每行填写一个相对于版本目录的文件路径，最多 64 个。启动、重启、切换和回退都会检查，请确认当前版和回退版本都包含这些文件。</small>
          </div>
          <div class="field"><label for="f-sto">新版启动时限（秒）</label><input id="f-sto" v-model="f.start_timeout" inputmode="numeric" required><small>默认 60 秒。到时仍未通过检查，就保留当前版本。可填 1 到 3600。</small></div>
          <div class="field"><label for="f-bl">不对外的路径</label><textarea id="f-bl" v-model="f.block" rows="2" placeholder="/_lpanel"></textarea><small>以这些开头的路径外部访问会被拒绝，只有面板能访问，每行一个</small></div>
          <div class="field"><label for="f-asv">有数据标识时追加的参数</label><textarea id="f-asv" v-model="f.args_if_saved" rows="2" placeholder="-deploy-db&#10;{{saved}}"></textarea><small>配合健康检查的“数据标识”使用，防止新版连错数据库。不清楚可以留空</small></div>
        </details>
      </template>
    </details>

    <Teleport v-if="errorRow" :to="errorRow">
      <small id="project-error" class="field-error" role="alert">{{ error }}</small>
    </Teleport>
    <p v-else-if="error" id="project-error" tabindex="-1" role="alert" class="note bad" style="margin:16px 0 0">{{ error }}</p>
    <div v-if="v" class="form-foot">
      <small>{{ hint || '移除后，程序文件、日志和已上传的版本都会保留。' }}</small>
      <button type="button" class="danger push" :disabled="!controls?.remove || busy" title="只从面板列表中移除，不删除服务器上的程序文件和数据" @click="remove">移除项目</button>
    </div>
    <div class="form-foot save-bar">
      <button class="main" type="submit" :disabled="saving || busy" aria-keyshortcuts="Control+s Meta+s">{{ saving ? '保存中…' : id ? '保存' : '添加' }}</button>
      <small role="status" :class="{ changed }">{{ busy ? '操作完成后可保存' : changed ? '有未保存的修改' : id ? '已保存' : '新项目' }}</small>
      <small class="shortcut">Ctrl / ⌘ + S</small>
      <button v-if="id && changed" type="button" class="push" @click="restore">还原修改</button>
    </div>
  </form>
</template>

<style scoped>
.save-bar {
  position: sticky;
  bottom: max(10px, env(safe-area-inset-bottom));
  z-index: 4;
  padding: 10px 14px;
  background: var(--panel);
  border: 1px solid var(--line);
  border-radius: 14px;
  box-shadow: var(--shadow-hi);
}
.changed { color: var(--warn) }
.shortcut { font: 12px var(--mono); color: var(--soft) }
.field-error { color: var(--bad); overflow-wrap: anywhere }
.field :deep([aria-invalid=true]) { border-color: var(--bad); box-shadow: 0 0 0 3px var(--badbg) }
form :is(input, textarea, button, summary) { scroll-margin-block: 100px }
@media (max-width: 820px) {
  .save-bar { gap: 8px; padding: 8px }
  .save-bar button { padding-inline: 10px }
  .shortcut { display: none }
  .field input.mono { font-size: 16px }
}
@media (max-height: 440px) {
  .save-bar { position: static }
}
</style>
