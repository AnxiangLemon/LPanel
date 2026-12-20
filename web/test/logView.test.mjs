import assert from 'node:assert/strict'
import test from 'node:test'
import { LogTail, MAX } from '../src/logView.ts'

const line = (id, lv = '') => ({ id, lv, text: String(id) })

test('pausing freezes the viewed lines and counts new lines by the active filter', () => {
  const tail = new LogTail()
  tail.append([line(1)])
  tail.pause = 'scroll'
  const original = tail.lines
  tail.append([line(2, 'warn'), line(3), line(4, 'error')])
  tail.append([{ ...line(5), mark: true }, line(6, 'warn')])
  assert.equal(tail.lines, original)
  assert.equal(tail.unread(''), 4)
  assert.equal(tail.unread('warn'), 2)
  assert.equal(tail.unread('error'), 1)
  assert.equal(tail.unread('debug'), 0)
  tail.lines = [line(0), ...tail.lines] // older lines loaded while paused
  tail.resume()
  tail.resume()
  assert.deepEqual(tail.lines.map(l => l.id), [0, 1, 2, 3, 4, 5, 6])
  assert.equal(tail.unread(''), 0)
  assert.equal(tail.pause, null)
})

test('bursts evict only buffered rows until the reader resumes', () => {
  const tail = new LogTail()
  tail.append([line(0)])
  tail.pause = 'manual'
  tail.append(Array.from({ length: MAX + 7 }, (_, i) => line(i + 1, 'info')))
  tail.append([line(MAX + 8, 'error')])
  assert.deepEqual(tail.lines, [line(0)])
  assert.equal(tail.unread('info'), MAX + 7)
  assert.equal(tail.trimmed, false)
  tail.resume()
  assert.equal(tail.lines.length, MAX)
  assert.equal(tail.lines[0].id, 9)
  assert.equal(tail.lines.at(-1).id, MAX + 8)
  assert.equal(tail.trimmed, true)
})

test('clearing or switching sources drops buffered rows, level counts and truncation', () => {
  const tail = new LogTail()
  tail.append(Array.from({ length: MAX + 1 }, (_, i) => line(i)))
  assert.equal(tail.lines.length, MAX)
  assert.equal(tail.trimmed, true)
  tail.pause = 'manual'
  tail.append([line(-1, 'warn')])
  tail.clear()
  assert.equal(tail.pause, null)
  assert.equal(tail.trimmed, false)
  assert.equal(tail.unread('warn'), 0)
  tail.append([line(100)])
  tail.resume()
  assert.deepEqual(tail.lines, [line(100)])
})
