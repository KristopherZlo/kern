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
  finishQueuedDraft,
  clearOfflineData,
  clearReadingCache,
  clearOfflineAccount as clearCachedAccount,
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
  delivery?: 'waiting' | 'sent' | 'failed' | 'unknown'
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
  draftRevision?: string
  accountId: string
  folderIds: string[]
  archived?: boolean
  spam?: boolean
  messages?: ApiMessage[]
  avatarUrl?: string
}

export type ConversationOrder = 'newest' | 'oldest' | 'pinned'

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
export type ApiAuthProviders = { google: boolean; microsoft: boolean }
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
  revision?: string
}

export type ApiDraft = DraftInput & { id: string; attachments?: ApiAttachment[]; updatedAt?: string; offline?: boolean }

export type OutgoingInput = {
  submissionId: string
  standaloneDraft?: boolean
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
  sendDelaySeconds?: number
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
let sessionOwnerPromise: Promise<string> | null = null
const draftRevisions = new Map<string, string>()
const standaloneDraftKey = '__new_message__'
const cachedOwnerKey = 'kern-cache-owner'
const pendingSubmissionKey = (owner: string) => `kern-pending-submission:${owner}`

const outgoingFingerprint = async (outgoing: OutgoingInput) => {
  const encoded = new TextEncoder().encode(JSON.stringify({ ...outgoing, submissionId: '', draftRevision: undefined }))
  const digest = await crypto.subtle.digest('SHA-256', encoded)
  return Array.from(new Uint8Array(digest), byte => byte.toString(16).padStart(2, '0')).join('')
}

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
    if (response.status === 401) sessionOwnerPromise = null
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

const currentUserID = () => {
  if (!sessionOwnerPromise) {
    sessionOwnerPromise = request<{ userId: string }>('/api/v1/auth/session').then(result => {
      localStorage.setItem(cachedOwnerKey, result.userId)
      return result.userId
    }).catch(error => {
      sessionOwnerPromise = null
      const cached = error instanceof MailApiError && error.status === 0 ? localStorage.getItem(cachedOwnerKey) : null
      if (cached) return cached
      throw error
    })
  }
  return sessionOwnerPromise
}

const revisionKey = (owner: string, conversationId: string) => `${owner}\u0000${conversationId}`

const rememberConversationRevision = (owner: string, conversation: ApiConversation) => {
  const key = revisionKey(owner, conversation.id)
  if (conversation.draftRevision) draftRevisions.set(key, conversation.draftRevision)
  else draftRevisions.delete(key)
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
  revision: draft.revision,
})

export const mailApi = {
  authProviders() {
    return request<ApiAuthProviders>('/api/v1/auth/providers', undefined, false)
  },

  async loadMailbox(folder = 'all', account = 'all', cursor = '', order: ConversationOrder = 'newest'): Promise<ApiMailbox> {
    const owner = await currentUserID()
    const cacheKey = mailboxCacheKey(owner, folder, account, order)
    try {
      const [accounts, folders, page] = await Promise.all([
        request<ApiAccount[]>('/api/v1/accounts'),
        request<ApiFolder[]>(`/api/v1/folders?account=${encodeURIComponent(account)}`),
        request<ApiConversationPage>(`/api/v1/conversations?folder=${encodeURIComponent(folder)}&account=${encodeURIComponent(account)}&order=${encodeURIComponent(order)}&cursor=${encodeURIComponent(cursor)}`),
      ])
      const mailbox: ApiMailbox = { accounts, folders, conversations: page.items, nextCursor: page.nextCursor }
      page.items.forEach(conversation => rememberConversationRevision(owner, conversation))
      if (!cursor) void cacheMailbox(owner, cacheKey, mailbox).catch(() => undefined)
      return mergeQueuedMailboxDrafts(owner, mailbox).catch(() => mailbox)
    } catch (error) {
      if (cursor || !(error instanceof MailApiError) || error.status !== 0) throw error
      const mailbox = await cachedMailbox(cacheKey).catch(() => undefined)
      if (!mailbox) throw error
      const merged = await mergeQueuedMailboxDrafts(owner, mailbox).catch(() => mailbox)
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

  startMicrosoftAccount() {
    return request<{ authorizationUrl: string }>('/api/v1/accounts/microsoft/start', jsonRequest('POST', {}))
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

  async logout() {
    await request<void>('/api/v1/auth/logout', jsonRequest('POST', {}), false)
    sessionOwnerPromise = null
    localStorage.removeItem(cachedOwnerKey)
  },

  async clearOfflineData() {
    sessionOwnerPromise = null
    localStorage.removeItem(cachedOwnerKey)
    draftRevisions.clear()
    return clearOfflineData()
  },

  clearReadingCache() {
    return clearReadingCache()
  },

  async clearOfflineAccount(id: string) {
    return clearCachedAccount(await currentUserID(), id)
  },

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
    const owner = await currentUserID()
    try {
      const conversation = await request<ApiConversation>(`/api/v1/conversations/${encodeURIComponent(id)}?cursor=${encodeURIComponent(cursor)}&folder=${encodeURIComponent(folder)}`)
      rememberConversationRevision(owner, conversation)
      if (!cursor) void cacheConversation(owner, conversation, folder).catch(() => undefined)
      return mergeQueuedConversationDraft(owner, conversation).catch(() => conversation)
    } catch (error) {
      if (cursor || !(error instanceof MailApiError) || error.status !== 0) throw error
      const conversation = await cachedConversation(owner, id, folder).catch(() => undefined)
      if (!conversation) throw error
      return mergeQueuedConversationDraft(owner, conversation).catch(() => conversation)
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

  setConversationReadStates(ids: string[], state: 'unread' | 'read' | 'keep') {
    return request<void>('/api/v1/conversations/read-state', jsonRequest('PATCH', { ids, state }))
  },

  setFolderRead(folderId: string, accountId = 'all') {
    return request<void>(`/api/v1/folders/${encodeURIComponent(folderId)}/read-state`, jsonRequest('PATCH', { accountId, state: 'read' }))
  },

  trashConversations(ids: string[]) {
    return request<void>('/api/v1/conversations', jsonRequest('DELETE', { ids }))
  },

  loadOriginal(id: string) {
    return request<{ source: string }>(`/api/v1/messages/${encodeURIComponent(id)}/original`)
  },

  async saveDraft(conversationId: string, draft: DraftInput, offline = false) {
    const owner = await currentUserID()
    const key = revisionKey(owner, conversationId)
    const submitted = { ...draft, revision: draftRevisions.get(key) }
    const queued = await queueDraft(owner, conversationId, submitted)
    if (offline) {
      return { offline: true }
    }
    try {
      const result = await request<ApiDraft>(`/api/v1/drafts/${encodeURIComponent(conversationId)}`, jsonRequest('PUT', submitted))
      if (result.revision) draftRevisions.set(key, result.revision)
      await finishQueuedDraft(owner, conversationId, queued.revision, submitted.revision, result.revision).catch(() => undefined)
      return result
    } catch (error) {
      if (!(error instanceof MailApiError) || error.status !== 0) throw error
      return { offline: true }
    }
  },

  async loadStandaloneDraft(offline = false): Promise<ApiDraft | null> {
    const owner = await currentUserID()
    const key = revisionKey(owner, standaloneDraftKey)
    const queued = await queuedDraft(owner, standaloneDraftKey).catch(() => undefined)
    if (queued && (offline || !queued.synced)) return { id: standaloneDraftKey, ...queued.value, attachments: queued.attachments, offline }
    if (offline) return null
    const draft = await request<ApiDraft | null>('/api/v1/drafts/new')
    if (draft) {
      if (draft.revision) draftRevisions.set(key, draft.revision)
      if (queued) await finishQueuedDraft(owner, standaloneDraftKey, queued.revision, queued.value.revision, draft.revision,
        { draft: draftInput(draft), attachments: draft.attachments }).catch(() => undefined)
      else await queueDraft(owner, standaloneDraftKey, draftInput(draft), draft.attachments, true).catch(() => undefined)
    } else if (queued) {
      draftRevisions.delete(key)
      await finishQueuedDraft(owner, standaloneDraftKey, queued.revision).catch(() => undefined)
    }
    return draft
  },

  async saveStandaloneDraft(draft: DraftInput, attachments: ApiAttachment[] = [], offline = false) {
    const owner = await currentUserID()
    const key = revisionKey(owner, standaloneDraftKey)
    const submitted = { ...draft, revision: draftRevisions.get(key) }
    const queued = await queueDraft(owner, standaloneDraftKey, submitted, attachments)
    if (offline) {
      return { id: standaloneDraftKey, ...submitted, attachments, offline: true }
    }
    try {
      const result = await request<ApiDraft>('/api/v1/drafts/new', jsonRequest('PUT', submitted))
      if (result.revision) draftRevisions.set(key, result.revision)
      await finishQueuedDraft(owner, standaloneDraftKey, queued.revision, submitted.revision, result.revision,
        { draft: draftInput(result), attachments: result.attachments ?? attachments }).catch(() => undefined)
      return result
    } catch (error) {
      if (!(error instanceof MailApiError) || error.status !== 0) throw error
      return { id: standaloneDraftKey, ...submitted, attachments, offline: true }
    }
  },

  async flushDrafts() {
    const owner = await currentUserID()
    let synchronized = 0
    for (const draft of (await queuedDrafts(owner).catch(() => [])).filter(draft => !draft.synced)) {
      const path = draft.conversationId === standaloneDraftKey ? '/api/v1/drafts/new' : `/api/v1/drafts/${encodeURIComponent(draft.conversationId)}`
      const result = await request<ApiDraft>(path, jsonRequest('PUT', draft.value))
      const key = revisionKey(owner, draft.conversationId)
      if (result.revision) draftRevisions.set(key, result.revision)
      if (draft.conversationId === standaloneDraftKey) {
        await finishQueuedDraft(owner, draft.conversationId, draft.revision, draft.value.revision, result.revision,
          { draft: draftInput(result), attachments: result.attachments ?? draft.attachments })
      } else {
        await finishQueuedDraft(owner, draft.conversationId, draft.revision, draft.value.revision, result.revision)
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

  async createOutgoing(outgoing: OutgoingInput) {
    const owner = await currentUserID()
    const source = outgoing.standaloneDraft ? standaloneDraftKey : outgoing.conversationId ?? standaloneDraftKey
    const payload = {
      ...outgoing,
      draftRevision: draftRevisions.get(revisionKey(owner, source)),
    }
    const fingerprint = await outgoingFingerprint(payload)
    const storageKey = pendingSubmissionKey(owner)
    let submissionId = outgoing.submissionId
    try {
      const previous = JSON.parse(localStorage.getItem(storageKey) ?? 'null') as { fingerprint?: string; submissionId?: string } | null
      if (previous?.fingerprint === fingerprint && previous.submissionId) submissionId = previous.submissionId
      localStorage.setItem(storageKey, JSON.stringify({ fingerprint, submissionId }))
    } catch {
      // The server still enforces idempotency for retries made before this page is closed.
    }
    try {
      const result = await request<OutgoingResult>('/api/v1/outbox', jsonRequest('POST', { ...payload, submissionId }))
      try {
        const current = JSON.parse(localStorage.getItem(storageKey) ?? 'null') as { submissionId?: string } | null
        if (current?.submissionId === submissionId) localStorage.removeItem(storageKey)
      } catch {
        // Storage is optional.
      }
      return result
    } catch (error) {
      if (!(error instanceof MailApiError) || error.status !== 0) {
        try { localStorage.removeItem(storageKey) } catch { /* Storage is optional. */ }
      }
      throw error
    }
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
