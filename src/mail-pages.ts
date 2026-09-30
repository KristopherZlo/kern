// A refreshed first page owns the latest version of an item that also occurs on an older page.
export function mergePages<T extends { id: string }>(pages: T[][]): T[] {
  const items = new Map<string, T>()
  for (const page of pages) for (const item of page) {
    if (!items.has(item.id)) items.set(item.id, item)
  }
  return [...items.values()]
}

export function keepActiveItem<T extends { id: string }>(listed: T[], current: T[], activeID: string): T[] {
  if (!activeID || listed.some(item => item.id === activeID)) return listed
  const active = current.find(item => item.id === activeID)
  if (!active) return listed
  const result = [...listed]
  const position = Math.min(current.indexOf(active), result.length)
  result.splice(position, 0, active)
  return result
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

export const autoReadDelayMilliseconds = (delay: string): number | null => delay === 'off' ? null : Number(delay) * 1_000

export const scrollAnimationDuration = (distance: number, reducedMotion = false): number =>
  reducedMotion || distance === 0 ? 0 : Math.min(900, Math.max(120, Math.abs(distance) / 2))

export function isEmailFillerText(value: string): boolean {
  return /[\u00ad\u034f\u200b-\u200d\u2060\ufeff]/u.test(value)
    && !/[^\s\u00ad\u034f\u200b-\u200d\u2060\ufeff]/u.test(value)
}
