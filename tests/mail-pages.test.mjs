import assert from 'node:assert/strict'
import test from 'node:test'
import { mergePages, unreadDelta } from '../.tools/tests/mail-pages.js'

test('new pages keep their order and a refreshed item replaces its stale duplicate', () => {
  const recent = { id: 'one', read: true }
  const older = { id: 'two', read: false }
  assert.deepEqual(mergePages([[recent], [{ id: 'one', read: false }, older]]), [recent, older])
  assert.deepEqual(mergePages([[]]), [])
})

test('read actions change the total only for affected inbound messages', () => {
  const messages = [
    { id: '1', sender: 'them', readState: 'unread' },
    { id: '2', sender: 'them', readState: 'keep' },
    { id: '3', sender: 'them', readState: 'read' },
    { id: '4', sender: 'you' },
  ]
  assert.equal(unreadDelta(messages, new Set(['1', '2', '3', '4', 'unloaded']), 'read'), -2)
  assert.equal(unreadDelta(messages, new Set(['1', '3']), 'keep'), 1)
  assert.equal(unreadDelta(messages, new Set(['1']), 'unread'), 0)
})
