import { ref, shallowRef } from 'vue'
import type { Entry } from './api'

// Keep a previous result visible during refresh, but never across projects.
// A slower response from an earlier selection must not replace the current one.
export function useActivityList<T>(fetchList: (project: string) => Promise<T[]>) {
  const rows = shallowRef<T[]>([])
  const loading = ref(false)
  const error = ref('')
  let current = ''
  let request = 0
  async function load(project: string) {
    const id = ++request
    if (current !== project) {
      rows.value = []
      error.value = ''
      current = project
    }
    loading.value = true
    try {
      const data = await fetchList(project)
      if (id !== request) return
      if (!Array.isArray(data)) throw new Error('面板返回的记录格式有误')
      rows.value = data
      error.value = ''
    } catch (e) {
      if (id === request) error.value = e instanceof Error ? e.message : '请求失败'
    } finally {
      if (id === request) loading.value = false
    }
  }
  return { rows, error, loading, load }
}

const normalize = (s: string) => s.normalize('NFKC').toLowerCase()

export function searchEntries(list: Entry[], query: string, names: ReadonlyMap<string, string>) {
  const words = normalize(query).trim().split(/\s+/).filter(Boolean)
  if (!words.length) return list
  return list.filter(e => {
    const project = e.project && names.get(e.project)
    const text = normalize([e.user, e.ip, e.project, project, e.action, e.detail, e.ok ? '成功' : '失败'].join(' '))
    return words.every(word => text.includes(word))
  })
}
