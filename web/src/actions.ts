import type { View } from './api'
import { post } from './api'
import { act, confirm } from './state'

const base = (v: View) => `projects/${encodeURIComponent(v.id)}/`

export async function start(v: View) {
  await act(() => post(base(v) + 'start'), `正在启动 ${v.name}`)
}

export async function stop(v: View) {
  if (!(await confirm(`停止 ${v.name}？`, '会先通知程序正常退出，超时也不会自动强杀。\n停止后不会自动拉起，面板或服务器重启后也保持停止，直到你手动启动。', '停止'))) return
  await act(() => post(base(v) + 'stop'), `正在停止 ${v.name}`)
}

export async function restart(v: View) {
  const text = v.updates
    ? '会先停止再启动，这段时间请求会失败。\n更换版本请使用“更新”页，那里可以先启动新版再切换访问。'
    : '会先停止再启动，服务会短暂中断。'
  if (!(await confirm(`重启 ${v.name}？`, text, '重启'))) return
  await act(() => post(base(v) + 'restart'), `正在重启 ${v.name}`)
}

export async function kill(v: View, old = false) {
  const what = old ? '待退出版本' : v.name
  if (!(await confirm(`强制结束${what}？`, '会立即结束这个进程和它启动的子进程，未保存的数据可能丢失。', '强制结束', true))) return
  await act(() => post(base(v) + (old ? 'kill-old' : 'kill')), '已强制结束')
}

export async function cancel(v: View) {
  await act(() => post(base(v) + 'cancel'), '已取消')
}
