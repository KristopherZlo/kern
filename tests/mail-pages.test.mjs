import assert from 'node:assert/strict'
import test from 'node:test'
import { automaticReadMessageIDs, autoReadDelayMilliseconds, isEmailFillerText, keepActiveItem, mergePages, scrollAnimationDuration, unreadDelta, unreadInboundMessageIDs } from '../.tools/tests/mail-pages.js'

test('new pages keep their order and a refreshed item replaces its stale duplicate', () => {
  const recent = { id: 'one', read: true }
  const older = { id: 'two', read: false }
  assert.deepEqual(mergePages([[recent], [{ id: 'one', read: false }, older]]), [recent, older])
  assert.deepEqual(mergePages([[]]), [])
})

test('an open item stays at its list position when a filtered refresh omits it', () => {
  const current = [{ id: 'one' }, { id: 'open' }, { id: 'two' }]
  assert.deepEqual(keepActiveItem([{ id: 'one' }, { id: 'two' }], current, 'open'), current)
  assert.deepEqual(keepActiveItem([{ id: 'open' }], current, 'open'), [{ id: 'open' }])
  assert.deepEqual(keepActiveItem([], current, ''), [])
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
  assert.deepEqual(unreadInboundMessageIDs(messages), ['1'])
})

test('automatic read does not override messages manually kept unread', () => {
  assert.deepEqual(automaticReadMessageIDs(['1', '2', '3'], new Set(['2'])), ['1', '3'])
  assert.equal(autoReadDelayMilliseconds('off'), null)
  assert.equal(autoReadDelayMilliseconds('3'), 3_000)
})

test('message scrolling never animates longer than one second', () => {
  assert.equal(scrollAnimationDuration(0), 0)
  assert.equal(scrollAnimationDuration(100), 120)
  assert.equal(scrollAnimationDuration(100_000), 900)
  assert.equal(scrollAnimationDuration(-100_000), 900)
  assert.equal(scrollAnimationDuration(500, true), 0)
})

test('email preheader filler has no visible text', () => {
  assert.equal(isEmailFillerText('\u034f \u200c \u00a0 \u2007 \ufeff'), true)
  assert.equal(isEmailFillerText('\u034f Renewal reminder'), false)
  assert.equal(isEmailFillerText('Regular message'), false)
})
