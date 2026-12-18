<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { call, get, type Project } from '../api'
import { act, confirm, go, guardLeave, say } from '../state'
import { preset, projectFields, readProject, suggestedSlots, withWebsitePort } from '../projectForm'
import Pick from '../parts/Pick.vue'

const props = defineProps<{ id?: string }>()
const loaded = ref(!props.id)
const error = ref('')
const saving = ref(false)
let savedProject: Project | undefined
const waits = [{ seconds: '30', label: '30 秒' }, { seconds: '120', label: '2 分钟' }, { seconds: '300', label: '5 分钟' }]

const f = reactive(projectFields())

// What was last loaded or saved; leaving with other input asks first.
let clean = ''
const settle = () => (clean = JSON.stringify(f))
onBeforeUnmount(guardLeave(() => loaded.value && JSON.stringify(f) !== clean))
if (!props.id) settle()

if (props.id) {
  get<Project>(`projects/${encodeURIComponent(props.id)}`).then(p => {
    savedProject = p
    Object.assign(f, projectFields(p))
    settle()
    loaded.value = true
  }).catch(e => (error.value = e.message))
}

const watchOnly = computed(() => f.mode === 'watch')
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
function chooseScene(s: string) {
  if (scene.value === s) return
  const fresh = JSON.stringify(f) === clean
  scene.value = s
  Object.assign(f, preset(s))
  if (fresh) settle()
}

const website = computed(() => !watchOnly.value && (f.up || f.htype === 'http' || scene.value === 'web'))
function toggleRollout() {
  if (!props.id) scene.value = f.up ? 'rollout' : 'web'
  if (f.up && !f.htype) f.htype = 'http'
}
const startup = ref<HTMLDetailsElement>()
const hasPort = computed(() => f.args.includes('{{port}}') || /^[^=\n]+=.*\{\{port\}\}/m.test(f.env))
const portHint = computed(() => f.portMethod === 'arg' ? '--port={{port}}' : 'PORT={{port}}')
const portError = ref('')
watch(() => [f.up, f.portMethod, f.args, f.env, f.mode], () => { portError.value = '' })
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
  if (props.id || (f.name && f.name !== autoName)) return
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

function build(): Project {
  const p = readProject(f, savedProject)
  if (!p.update.enabled) return p
  try {
    return { ...p, ...withWebsitePort(f.portMethod, p.args, p.env) }
  } catch (e) {
    portError.value = (e as Error).message
    throw e
  }
}

async function save() {
  if (saving.value) return
  error.value = ''
  portError.value = ''
  try {
    const p = build()
    saving.value = true
    const r = await call<{ id: string }>(props.id ? 'PUT' : 'POST', props.id ? `projects/${encodeURIComponent(props.id)}` : 'projects', p)
    savedProject = p
    if (props.id && f.up && !watchOnly.value && !hasPort.value) {
      // Show the saved shortcut in the actual start settings on subsequent edits.
      const launch = projectFields(p)
      f.args = launch.args
      f.env = launch.env
      f.portMethod = ''
    }
    settle()
    say(props.id ? '已保存' : '已添加')
    if (!props.id) go(`p/${r.id}`)
  } catch (e) {
    if (portError.value) document.getElementById('port-arg')?.focus()
    else error.value = (e as Error).message
  } finally {
    saving.value = false
  }
}

async function remove() {
  if (!(await confirm(`移除 ${f.name}？`, '面板不再管理这个项目。程序文件、日志和已上传的版本都会保留。', '移除', true))) return
  if (await act(() => call('DELETE', `projects/${encodeURIComponent(props.id!)}`), '已移除')) {
    settle()
    go('')
  }
}
const vars = '{{port}} {{deploy_id}} {{slot}} {{release_dir}}'
</script>

<template>
  <template v-if="!id">
    <a class="back" href="#/">← 全部项目</a>
    <div class="page-head">
      <div>
        <p class="eyebrow">新建项目<em>New project</em></p>
        <h1>添加项目</h1>
      </div>
    </div>
  </template>
  <p v-if="!loaded && !error" class="s">加载中…</p>
  <p v-if="!loaded && error" class="note bad">{{ error }}</p>
  <form v-if="loaded" :inert="saving" @submit.prevent="save">
    <section v-if="!id" class="card pad" style="margin-bottom:16px">
      <p class="eyebrow">第一步 · 选择场景<em>Preset</em></p>
      <div class="scenes" role="radiogroup" aria-label="这是什么程序">
        <button
          v-for="s in scenes" :key="s.value" type="button" role="radio"
          class="scene-card" :aria-checked="scene === s.value" @click="chooseScene(s.value)"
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
        <small v-if="watchOnly">面板不会启动、停止或修改它，也不会改动它的配置。</small>
      </div>
      <div v-if="!watchOnly" class="field">
        <label for="f-exe">{{ website ? '网站程序路径' : '可执行文件' }}</label>
        <input id="f-exe" v-model="f.exe" class="mono" required placeholder="服务器上的完整文件路径">
        <small>Windows 例如 <span class="mono">D:\apps\site.exe</span>，Linux 例如 <span class="mono">/opt/site/site</span></small>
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
        <small v-if="portError" style="color:var(--bad)" role="alert">{{ portError }}</small>
        <small v-else-if="!hasPort && !f.portMethod">按网站支持的方式选一项。例如平时用 site --port=8080 启动，就选第一项。{{ id ? '端口不能改时请关闭平滑更新。' : '端口不能改时请选择“普通网站”。' }}</small>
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
        <div class="field"><label for="f-hi">间隔 / 超时（秒）</label><div class="row"><input id="f-hi" v-model="f.hinterval" inputmode="numeric" aria-label="间隔"><input v-model="f.htimeout" inputmode="numeric" aria-label="超时"></div></div>
      </template>
    </details>

    <details v-if="!watchOnly" class="card" style="margin-top:16px">
      <summary><b>停止方式</b><em>Stop</em><small>默认通知程序自行退出，通常无需修改</small></summary>
      <div class="field">
        <label for="f-sm">停止方式</label>
        <Pick id="f-sm" v-model="f.stop_method" :options="stops" wide />
      </div>
      <div v-if="f.stop_method === 'file'" class="field"><label for="f-sf">停止文件路径</label><input id="f-sf" v-model="f.stop_file" class="mono" placeholder="{{release_dir}}/stop-{{deploy_id}}.request"><small>停止时面板会创建此空文件通知程序自行退出，退出后自动清理</small></div>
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
          <div class="field"><label for="f-s1">内部端口</label><div class="row"><input id="f-s1" v-model="f.slot1" inputmode="numeric" :placeholder="autoSlots[0] || '8081'" aria-label="内部端口 1"><input v-model="f.slot2" inputmode="numeric" :placeholder="autoSlots[1] || '8082'" aria-label="内部端口 2"></div><small>留空会建议两个相邻的端口。请确保其他程序没有使用它们。</small></div>
          <div class="field"><label for="f-kp">保留版本数</label><input id="f-kp" v-model="f.keep" inputmode="numeric"><small>可以回退到的旧版本数量</small></div>
          <div class="field"><label for="f-sto">新版启动时限（秒）</label><input id="f-sto" v-model="f.start_timeout" inputmode="numeric" required><small>默认 60 秒。到时仍未通过检查，就保留当前版本。可填 1 到 3600。</small></div>
          <div class="field"><label for="f-bl">不对外的路径</label><textarea id="f-bl" v-model="f.block" rows="2" placeholder="/_lpanel"></textarea><small>以这些开头的路径外部访问会被拒绝，只有面板能访问，每行一个</small></div>
          <div class="field"><label for="f-asv">有数据标识时追加的参数</label><textarea id="f-asv" v-model="f.args_if_saved" rows="2" placeholder="-deploy-db&#10;{{saved}}"></textarea><small>配合健康检查的“数据标识”使用，防止新版连错数据库。不清楚可以留空</small></div>
        </details>
      </template>
    </details>

    <p v-if="error" role="alert" class="note bad" style="margin:16px 0 0">{{ error }}</p>
    <div class="form-foot">
      <button class="main" :disabled="saving">{{ saving ? '保存中…' : id ? '保存' : '添加' }}</button>
      <small v-if="id">正在运行的项目，修改启动设置后需要重启才生效</small>
      <button v-if="id" type="button" class="danger push" title="只从面板列表中移除，不删除服务器上的程序文件和数据" @click="remove">移除项目</button>
    </div>
  </form>
</template>
