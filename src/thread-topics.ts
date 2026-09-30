type TopicMessage = { threadId?: string; topic: string }

// Only local demo messages lack a thread ID.
export const messageTopicID = (message?: TopicMessage): string => message
  ? message.threadId ? `thread:${message.threadId}` : `demo:${message.topic}`
  : 'all'

export function conversationTopics(messages: TopicMessage[]) {
  const topics = new Map<string, { id: string; subject: string }>()
  for (const message of messages) {
    const id = messageTopicID(message)
    if (!topics.has(id)) topics.set(id, { id, subject: message.topic })
  }
  return [...topics.values()]
}

export const messagesForTopic = <T extends TopicMessage>(messages: T[], id: string): T[] =>
  id === 'all' ? messages : messages.filter(message => messageTopicID(message) === id)

export const resolveTopicSelection = (messages: TopicMessage[], current: string, draftThread?: string): string => {
  if (current === 'all' || messages.some(message => messageTopicID(message) === current)) return current
  return draftThread ? `thread:${draftThread}` : messageTopicID(messages.at(-1))
}
