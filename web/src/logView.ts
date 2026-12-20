export interface Line { id: number; text: string; lv: string; mark?: boolean }
export const MAX = 5000

// Pausing freezes the displayed rows. Buffer incoming lines separately so
// even a burst large enough to evict the entire tail cannot move the reader.
export class LogTail {
  lines: Line[] = []
  trimmed = false
  pause: 'manual' | 'scroll' | null = null
  private buffer: Line[] = []
  private dropped = false
  private counts: Record<string, number> = {}

  unread(level: string) {
    return this.counts[level] || 0
  }

  append(add: Line[]) {
    if (!add.length) return
    if (this.pause) {
      const counts = { ...this.counts }
      for (const l of add) {
        if (l.mark) continue
        counts[''] = (counts[''] || 0) + 1
        if (l.lv) counts[l.lv] = (counts[l.lv] || 0) + 1
      }
      this.counts = counts
      if (this.buffer.length + add.length > MAX) this.dropped = true
      this.buffer = this.buffer.concat(add).slice(-MAX)
      return
    }
    const all = this.lines.concat(add)
    if (all.length > MAX) this.trimmed = true
    this.lines = all.length > MAX ? all.slice(-MAX) : all
  }

  resume() {
    this.pause = null
    this.append(this.buffer)
    if (this.dropped) this.trimmed = true
    this.buffer = []
    this.dropped = false
    this.counts = {}
  }

  clear() {
    this.buffer = []
    this.resume()
    this.lines = []
    this.trimmed = false
  }
}
