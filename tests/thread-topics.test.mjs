import assert from 'node:assert/strict'
import test from 'node:test'
import { conversationTopics, messageTopicID, messagesForTopic, resolveTopicSelection } from '../.tools/tests/thread-topics.js'

test('topics use thread identity across changed and duplicate subjects', () => {
  const messages = [
    { threadId: 'one', topic: 'Plan', id: 'first' },
    { threadId: 'one', topic: 'Re: Plan', id: 'reply' },
    { threadId: 'two', topic: 'Plan', id: 'different-thread' },
  ]
  assert.deepEqual(conversationTopics(messages), [
    { id: 'thread:one', subject: 'Plan' },
    { id: 'thread:two', subject: 'Plan' },
  ])
  assert.deepEqual(messagesForTopic(messages, messageTopicID(messages[0])).map(message => message.id), ['first', 'reply'])
  assert.deepEqual(messagesForTopic(messages, messageTopicID(messages[2])).map(message => message.id), ['different-thread'])
  assert.deepEqual(messagesForTopic(messages, 'all'), messages)
  assert.equal(messageTopicID({ topic: 'all' }), 'demo:all')
})

test('all messages stays selected when a draft belongs to one topic', () => {
  const messages = [
    { threadId: 'one', topic: 'First' },
    { threadId: 'two', topic: 'Second' },
  ]
  assert.equal(resolveTopicSelection(messages, 'all', 'one'), 'all')
  assert.equal(resolveTopicSelection(messages, 'thread:missing', 'one'), 'thread:one')
})
