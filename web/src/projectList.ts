import type { View } from './api'

export const sortOptions = [
  { value: 'attention', label: '异常优先' },
  { value: 'name', label: '项目名称' },
  { value: 'cpu', label: 'CPU 最高' },
  { value: 'mem', label: '内存最高' },
  { value: 'uptime', label: '运行最久' },
  { value: 'recent', label: '最近启动' },
]

const normalize = (s: string) => s.normalize('NFKC').toLowerCase().trim()
const names = new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'base' })
const basename = (path?: string) => path?.split(/[\\/]/).pop()

// Include both the configured port and the actual conflicting listener.
// Never search the confirmation token or other hidden snapshot fields.
export function findProjects(list: View[], query: string) {
  const q = normalize(query)
  if (!q) return list
  const terms = q.split(/\s+/)
  return list.filter(v => {
    if (normalize(v.id) === q) return true
    const fields = [v.name, v.label, basename(v.exe), basename(v.conflict?.exe)]
    for (const item of [v, v.conflict, ...(v.slots || [])]) {
      if (item?.port) fields.push(':' + item.port)
      if (item?.pid) fields.push('PID ' + item.pid)
    }
    const text = normalize(fields.join(' '))
    return terms.every(term => text.includes(term))
  })
}

export function sortProjects(list: View[], sort: string, attention: (v: View) => boolean) {
  if (sort === 'name') return [...list].sort((a, b) => names.compare(a.name, b.name))
  function score(v: View): number {
    switch (sort) {
      case 'mem': return v.mem ?? -1
      case 'cpu': return v.cpu ?? -1
      case 'uptime': return v.started ? -v.started : -Infinity
      case 'recent': return v.started || 0
      default: return Number(attention(v))
    }
  }
  // Stable sorting keeps the server order for ties and unavailable metrics.
  return [...list].sort((a, b) => score(b) - score(a))
}
