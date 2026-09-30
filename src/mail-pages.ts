// A refreshed first page owns the latest version of an item that also occurs on an older page.
export function mergePages<T extends { id: string }>(pages: T[][]): T[] {
  const items = new Map<string, T>()
  for (const page of pages) for (const item of page) {
    if (!items.has(item.id)) items.set(item.id, item)
  }
  return [...items.values()]
}

export function unreadDelta(messages: { id: string; sender: string; readState?: string }[], ids: ReadonlySet<string>, state: string): number {
  return messages.reduce((delta, message) => delta + (ids.has(message.id) && message.sender === 'them'
    ? Number(state !== 'read') - Number(message.readState !== 'read') : 0), 0)
}

export function unreadInboundMessageIDs(messages: { id: string; sender: string; readState?: string }[]): string[] {
  return messages.filter(message => message.sender === 'them' && message.readState === 'unread').map(message => message.id)
}

export function automaticReadMessageIDs(messageIDs: string[], manualUnreadMessageIDs: ReadonlySet<string>): string[] {
  return messageIDs.filter(id => !manualUnreadMessageIDs.has(id))
}

export function isEmailFillerText(value: string): boolean {
  return /[\u00ad\u034f\u200b-\u200d\u2060\ufeff]/u.test(value)
    && !/[^\s\u00ad\u034f\u200b-\u200d\u2060\ufeff]/u.test(value)
}
