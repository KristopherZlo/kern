import {
  cacheConversation,
  cachedConversation,
  cacheMailbox,
  cachedMailbox,
  mailboxCacheKey,
  mergeQueuedConversationDraft,
  mergeQueuedMailboxDrafts,
  queueDraft,
  queuedDraft,
  queuedDrafts,
  removeQueuedDraft,
  clearOfflineData,
  clearOfflineAccount,
} from './offline-cache'

export type ApiAccount = {
  id: string
  name: string
  address: string
  provider: string
  defaultSender: boolean
  signature?: string
  signatureHtml?: string
  lastSyncAt?: string
  syncError?: string
  historyComplete?: boolean
  avatarUrl?: string
}

export type ApiAttachment = {
  id: string
  name: string
  size: number
  type: string
  inline?: boolean
  contentId?: string
}

export type ApiMessage = {
  id: string
  providerId?: string
  providerThreadId?: string
  threadId: string
  sender: 'them' | 'you'
  author: string
  address: string
  recipients?: string[]
  cc?: string[]
  bcc?: string[]
  topic: string
  sentAt: string
  body: string[]
  html?: string
  attachments?: ApiAttachment[]
  readState?: 'unread' | 'read' | 'keep'
  delivery?: 'waiting' | 'sent' | 'failed'
  unsubscribeUrl?: string
  oneClickUnsubscribe?: boolean
  avatarUrl?: string
}

export type ApiConversation = {
  nextCursor?: string
  id: string
  name: string
  address: string
  initials: string
  color: string
  preview: string
  updatedAt: string
  unreadCount: number
  pinned?: boolean
  pinnedFolderIds?: string[]
  muted?: boolean
  draft?: string
  draftHtml?: string
  draftAttachments?: ApiAttachment[]
  draftAccountId?: string
  draftRecipients?: string[]
  draftCc?: string[]
  draftBcc?: string[]
  draftSubject?: string
  draftThreadId?: string
  accountId: string
  folderIds: string[]
  archived?: boolean
  spam?: boolean
  messages?: ApiMessage[]
  avatarUrl?: string
}

export type ApiFolder = {
  id: string
  name: string
  icon: string
  order: number
  system: boolean
  unreadCount: number
  rules?: ApiFolderRule[]
}

export type ApiFolderRule = { field: string; value: string; exclude?: boolean }

export type ApiMailbox = {
  nextCursor?: string
  accounts: ApiAccount[]
  folders: ApiFolder[]
  conversations: ApiConversation[]
  offline?: boolean
}

export type ApiConversationPage = { items: ApiConversation[]; nextCursor?: string }

export type ApiPushConfiguration = { enabled: boolean; publicKey?: string }
export type ApiPushSubscription = { endpoint: string; keys: { p256dh: string; auth: string } }
export type ApiSession = { id: string; deviceName: string; expiresAt: string; createdAt: string; current?: boolean }
export type ApiEvent = { type: string; id?: string }

export type RecipientInput = { name?: string; address: string }

export type DraftInput = {
  accountId: string
  threadId?: string
  recipients: RecipientInput[]
  cc?: RecipientInput[]
  bcc?: RecipientInput[]
  subject: string
  body: string
  html?: string
  attachmentIds?: string[]
}

export type ApiDraft = DraftInput & { id: string; attachments?: ApiAttachment[]; updatedAt?: string; offline?: boolean }

export type OutgoingInput = {
  conversationId?: string
  threadId?: string
  replyToMessageId?: string
  accountId: string
  recipients: RecipientInput[]
  cc?: RecipientInput[]
  bcc?: RecipientInput[]
  subject: string
  body: string
  html?: string
  attachmentIds?: string[]
}

export type OutgoingResult = {
  conversationId: string
  outboxId: string
  queuedAt: string
  sendAt: string
  message: ApiMessage
}

type Envelope<T> = { data: T }
type ErrorEnvelope = { error?: { message?: string } }

let developmentSession: Promise<void> | null = null
const standaloneDraftKey = '__new_message__'

export class MailApiError extends Error {
  constructor(message: string, readonly status: number) {
    super(message)
    this.name = 'MailApiError'
  }
}

const cookieValue = (name: string) => document.cookie
  .split('; ')
  .find(cookie => cookie.startsWith(`${name}=`))
  ?.slice(name.length + 1)

async function ensureDevelopmentSession() {
  if (!developmentSession) {
    developmentSession = fetch('/api/v1/auth/development', {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ deviceName: 'Development browser' }),
    }).then(response => {
      if (response.status === 404) throw new MailApiError('Sign in to continue.', 401)
      if (!response.ok) throw new MailApiError('The development session is unavailable.', response.status)
    })
  }
  try {
    await developmentSession
  } catch (error) {
    developmentSession = null
    throw error
  }
}

async function request<T>(path: string, init?: RequestInit, canCreateDevelopmentSession = true, timeoutMs = 8_000): Promise<T> {
  const controller = new AbortController()
  const timeout = window.setTimeout(() => controller.abort(), timeoutMs)
  try {
    const headers = new Headers(init?.headers)
    headers.set('Accept', 'application/json')
    if (init?.method && !['GET', 'HEAD', 'OPTIONS'].includes(init.method)) {
      const token = cookieValue('kern_csrf')
      if (token) headers.set('X-CSRF-Token', token)
    }
    const response = await fetch(path, {
      ...init,
      credentials: 'include',
      headers,
      signal: controller.signal,
    })
    if (response.status === 401 && import.meta.env.DEV && canCreateDevelopmentSession) {
      await ensureDevelopmentSession()
      return request<T>(path, init, false, timeoutMs)
    }
    if (response.status === 401 && import.meta.env.DEV) developmentSession = null
    if (response.status === 204) return undefined as T
    const payload = await response.json().catch(() => null) as Envelope<T> | ErrorEnvelope | null
    if (!response.ok) {
      const message = payload && 'error' in payload ? payload.error?.message : undefined
      throw new MailApiError(message ?? 'The mail service did not accept the request.', response.status)
    }
    if (!payload || !('data' in payload)) {
      throw new MailApiError('The mail service returned an invalid response.', response.status)
    }
    return payload.data
  } catch (error) {
    if (error instanceof MailApiError) throw error
    throw new MailApiError(error instanceof DOMException && error.name === 'AbortError'
      ? 'The mail service did not respond in time.'
      : 'The mail service is unavailable.', 0)
  } finally {
    window.clearTimeout(timeout)
  }
}

const jsonRequest = (method: string, body: unknown): RequestInit => ({
  method,
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify(body),
})

const draftInput = (draft: DraftInput): DraftInput => ({
  accountId: draft.accountId,
  threadId: draft.threadId,
  recipients: draft.recipients,
  cc: draft.cc,
  bcc: draft.bcc,
  subject: draft.subject,
  body: draft.body,
  html: draft.html,
  attachmentIds: draft.attachmentIds,
})

export const mailApi = {
  async loadMailbox(folder = 'all', account = 'all', cursor = ''): Promise<ApiMailbox> {
    const cacheKey = mailboxCacheKey(folder, account)
    try {
      const [accounts, folders, page] = await Promise.all([
        request<ApiAccount[]>('/api/v1/accounts'),
        request<ApiFolder[]>(`/api/v1/folders?account=${encodeURIComponent(account)}`),
        request<ApiConversationPage>(`/api/v1/conversations?folder=${encodeURIComponent(folder)}&account=${encodeURIComponent(account)}&cursor=${encodeURIComponent(cursor)}`),
      ])
      const mailbox: ApiMailbox = { accounts, folders, conversations: page.items, nextCursor: page.nextCursor }
      if (!cursor) void cacheMailbox(cacheKey, mailbox).catch(() => undefined)
      return mergeQueuedMailboxDrafts(mailbox).catch(() => mailbox)
    } catch (error) {
      if (cursor || !(error instanceof MailApiError) || error.status !== 0) throw error
      const mailbox = await cachedMailbox(cacheKey).catch(() => undefined)
      if (!mailbox) throw error
      const merged = await mergeQueuedMailboxDrafts(mailbox).catch(() => mailbox)
      return { ...merged, offline: true }
    }
  },

  createFolder(name: string, icon: string, rules: ApiFolderRule[] = []) {
    return request<ApiFolder>('/api/v1/folders', jsonRequest('POST', { name, icon, rules }))
  },

  updateFolder(id: string, name: string, icon: string, rules: ApiFolderRule[] = []) {
    return request<ApiFolder>(`/api/v1/folders/${encodeURIComponent(id)}`, jsonRequest('PATCH', { name, icon, rules }))
  },

  startGoogleAccount() {
    return request<{ authorizationUrl: string }>('/api/v1/accounts/google/start', jsonRequest('POST', {}))
  },

  setDefaultAccount(id: string) {
    return request<ApiAccount>(`/api/v1/accounts/${encodeURIComponent(id)}`, jsonRequest('PATCH', { defaultSender: true }))
  },

  setAccountSignature(id: string, signature: string) {
    return request<ApiAccount>(`/api/v1/accounts/${encodeURIComponent(id)}`, jsonRequest('PATCH', { signature, signatureHtml: '' }))
  },

  pushConfiguration() {
    return request<ApiPushConfiguration>('/api/v1/settings/push')
  },

  savePushSubscription(subscription: ApiPushSubscription) {
    return request<void>('/api/v1/settings/push-subscription', jsonRequest('PUT', subscription))
  },

  deletePushSubscription(endpoint: string) {
    return request<void>('/api/v1/settings/push-subscription', jsonRequest('DELETE', { endpoint }))
  },

  sessions() {
    return request<ApiSession[]>('/api/v1/sessions')
  },

  revokeSession(id: string) {
    return request<void>(`/api/v1/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  logout() {
    return request<void>('/api/v1/auth/logout', jsonRequest('POST', {}), false)
  },

  clearOfflineData,

  clearOfflineAccount,

  syncAccount(id: string) {
    return request<{ status: string }>(`/api/v1/accounts/${encodeURIComponent(id)}/sync`, jsonRequest('POST', {}))
  },

  deleteAccount(id: string) {
    return request<void>(`/api/v1/accounts/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  patchConversation(id: string, patch: { pinned?: boolean; pinFolderId?: string; muted?: boolean; archived?: boolean; spam?: boolean; folderIds?: string[] }) {
    return request<ApiConversation>(`/api/v1/conversations/${encodeURIComponent(id)}`, jsonRequest('PATCH', patch))
  },

  async loadConversation(id: string, cursor = '', folder = 'all') {
    if (!id.trim()) throw new MailApiError('Choose a conversation first.', 400)
    try {
      const conversation = await request<ApiConversation>(`/api/v1/conversations/${encodeURIComponent(id)}?cursor=${encodeURIComponent(cursor)}&folder=${encodeURIComponent(folder)}`)
      if (!cursor) void cacheConversation(conversation, folder).catch(() => undefined)
      return mergeQueuedConversationDraft(conversation).catch(() => conversation)
    } catch (error) {
      if (cursor || !(error instanceof MailApiError) || error.status !== 0) throw error
      const conversation = await cachedConversation(id, folder).catch(() => undefined)
      if (!conversation) throw error
      return mergeQueuedConversationDraft(conversation).catch(() => conversation)
    }
  },

  searchConversations(query: string, account = 'all', cursor = '') {
    return request<ApiConversationPage>(`/api/v1/conversations?folder=everything&account=${encodeURIComponent(account)}&q=${encodeURIComponent(query)}&cursor=${encodeURIComponent(cursor)}`)
  },

  setReadState(id: string, state: 'unread' | 'read' | 'keep') {
    return request<ApiMessage>(`/api/v1/messages/${encodeURIComponent(id)}/read-state`, jsonRequest('PATCH', { state }))
  },

  setReadStates(ids: string[], state: 'unread' | 'read' | 'keep') {
    return request<void>('/api/v1/messages/read-state', jsonRequest('PATCH', { ids, state }))
  },

  loadOriginal(id: string) {
    return request<{ source: string }>(`/api/v1/messages/${encodeURIComponent(id)}/original`)
  },

  async saveDraft(conversationId: string, draft: DraftInput, offline = false) {
    const previous = await queuedDraft(conversationId).catch(() => undefined)
    if (offline) {
      await queueDraft(conversationId, draft)
      return { offline: true }
    }
    try {
      const result = await request(`/api/v1/drafts/${encodeURIComponent(conversationId)}`, jsonRequest('PUT', draft))
      if (previous) await removeQueuedDraft(conversationId, previous.revision).catch(() => undefined)
      return result
    } catch (error) {
      if (!(error instanceof MailApiError) || error.status !== 0) throw error
      try {
        await queueDraft(conversationId, draft)
      } catch {
        throw new MailApiError('The draft could not be saved on this device.', 0)
      }
      return { offline: true }
    }
  },

  async loadStandaloneDraft(offline = false): Promise<ApiDraft | null> {
    const queued = await queuedDraft(standaloneDraftKey).catch(() => undefined)
    if (queued && (offline || !queued.synced)) return { id: standaloneDraftKey, ...queued.value, attachments: queued.attachments, offline }
    if (offline) return null
    const draft = await request<ApiDraft | null>('/api/v1/drafts/new')
    if (draft) {
      await queueDraft(standaloneDraftKey, draftInput(draft), draft.attachments, true).catch(() => undefined)
    } else if (queued) {
      await removeQueuedDraft(standaloneDraftKey, queued.revision).catch(() => undefined)
    }
    return draft
  },

  async saveStandaloneDraft(draft: DraftInput, attachments: ApiAttachment[] = [], offline = false) {
    if (offline) {
      await queueDraft(standaloneDraftKey, draft, attachments)
      return { id: standaloneDraftKey, ...draft, attachments, offline: true }
    }
    try {
      const result = await request<ApiDraft>('/api/v1/drafts/new', jsonRequest('PUT', draft))
      await queueDraft(standaloneDraftKey, draft, result.attachments ?? attachments, true).catch(() => undefined)
      return result
    } catch (error) {
      if (!(error instanceof MailApiError) || error.status !== 0) throw error
      await queueDraft(standaloneDraftKey, draft, attachments)
      return { id: standaloneDraftKey, ...draft, attachments, offline: true }
    }
  },

  async flushDrafts() {
    let synchronized = 0
    for (const draft of (await queuedDrafts().catch(() => [])).filter(draft => !draft.synced)) {
      const path = draft.key === standaloneDraftKey ? '/api/v1/drafts/new' : `/api/v1/drafts/${encodeURIComponent(draft.key)}`
      await request(path, jsonRequest('PUT', draft.value))
      if (draft.key === standaloneDraftKey) {
        await queueDraft(draft.key, draft.value, draft.attachments, true)
      } else {
        await removeQueuedDraft(draft.key, draft.revision)
      }
      synchronized += 1
    }
    return synchronized
  },

  uploadAttachment(file: File, inline = false) {
    const form = new FormData()
    form.append('file', file, file.name)
    return request<ApiAttachment>(`/api/v1/attachments${inline ? '?inline=true' : ''}`, { method: 'POST', body: form }, true, 60_000)
  },

  attachmentURL(id: string, inline = false) {
    return `/api/v1/attachments/${encodeURIComponent(id)}${inline ? '?inline=true' : ''}`
  },

  createOutgoing(outgoing: OutgoingInput) {
    return request<OutgoingResult>('/api/v1/outbox', jsonRequest('POST', outgoing))
  },

  cancelOutgoing(outboxId: string) {
    return request<void>(`/api/v1/outbox/${encodeURIComponent(outboxId)}`, { method: 'DELETE' })
  },

  subscribe(onChange: (event: ApiEvent) => void) {
    if (typeof EventSource === 'undefined') return () => undefined
    const source = new EventSource('/api/v1/events', { withCredentials: true })
    source.addEventListener('change', event => {
      try {
        onChange(JSON.parse((event as MessageEvent<string>).data) as ApiEvent)
      } catch {
        onChange({ type: 'change' })
      }
    })
    return () => source.close()
  },
}
