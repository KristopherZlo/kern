import type { ApiAttachment, ApiConversation, ApiMailbox, DraftInput } from './mail-api'

const databaseName = 'kern-mail'
const databaseVersion = 2
const mailboxLimit = 12
const conversationLimit = 20

type CacheRecord<T> = {
  key: string
  savedAt: number
  value: T
}

export type QueuedDraft = CacheRecord<DraftInput> & { revision: string; attachments?: ApiAttachment[]; synced?: boolean }

let databasePromise: Promise<IDBDatabase> | undefined

const requestResult = <T>(request: IDBRequest<T>) => new Promise<T>((resolve, reject) => {
  request.onsuccess = () => resolve(request.result)
  request.onerror = () => reject(request.error ?? new Error('The offline cache request failed.'))
})

const transactionDone = (transaction: IDBTransaction) => new Promise<void>((resolve, reject) => {
  transaction.oncomplete = () => resolve()
  transaction.onerror = () => reject(transaction.error ?? new Error('The offline cache transaction failed.'))
  transaction.onabort = () => reject(transaction.error ?? new Error('The offline cache transaction was canceled.'))
})

const openDatabase = () => {
  if (!('indexedDB' in window)) return Promise.reject(new Error('This browser does not support the offline cache.'))
  if (!databasePromise) {
    databasePromise = new Promise<IDBDatabase>((resolve, reject) => {
      const request = indexedDB.open(databaseName, databaseVersion)
      request.onupgradeneeded = () => {
        const database = request.result
        if (!database.objectStoreNames.contains('mailboxes')) database.createObjectStore('mailboxes', { keyPath: 'key' })
        if (!database.objectStoreNames.contains('conversations')) database.createObjectStore('conversations', { keyPath: 'key' })
        if (!database.objectStoreNames.contains('drafts')) database.createObjectStore('drafts', { keyPath: 'key' })
      }
      request.onsuccess = () => {
        request.result.onversionchange = () => request.result.close()
        resolve(request.result)
      }
      request.onerror = () => reject(request.error ?? new Error('The offline cache is unavailable.'))
      request.onblocked = () => reject(new Error('Close other Kern tabs to update the offline cache.'))
    }).catch(error => {
      databasePromise = undefined
      throw error
    })
  }
  return databasePromise
}

const writeBounded = async <T>(storeName: 'mailboxes' | 'conversations', record: CacheRecord<T>, limit: number) => {
  const database = await openDatabase()
  const transaction = database.transaction(storeName, 'readwrite')
  const store = transaction.objectStore(storeName)
  store.put(record)
  const records = await requestResult(store.getAll()) as CacheRecord<T>[]
  records.sort((left, right) => right.savedAt - left.savedAt)
  records.slice(limit).forEach(item => store.delete(item.key))
  await transactionDone(transaction)
}

const read = async <T>(storeName: 'mailboxes' | 'conversations', key: string) => {
  const database = await openDatabase()
  const transaction = database.transaction(storeName, 'readonly')
  const record = await requestResult(transaction.objectStore(storeName).get(key)) as CacheRecord<T> | undefined
  await transactionDone(transaction)
  return record?.value
}

export const mailboxCacheKey = (folder: string, account: string) => `v2\u0000${folder}\u0000${account}`

export const cacheMailbox = (key: string, mailbox: ApiMailbox) => writeBounded('mailboxes', {
  key,
  savedAt: Date.now(),
  value: mailbox,
}, mailboxLimit)

export const cachedMailbox = (key: string) => read<ApiMailbox>('mailboxes', key)

export const cacheConversation = (conversation: ApiConversation, folder = 'all') => writeBounded('conversations', {
  key: mailboxCacheKey(folder, conversation.id),
  savedAt: Date.now(),
  value: conversation,
}, conversationLimit)

export const cachedConversation = (id: string, folder = 'all') => read<ApiConversation>('conversations', mailboxCacheKey(folder, id))

export const queueDraft = async (conversationId: string, draft: DraftInput, attachments?: ApiAttachment[], synced = false) => {
  const database = await openDatabase()
  const transaction = database.transaction('drafts', 'readwrite')
  const record: QueuedDraft = {
    key: conversationId,
    savedAt: Date.now(),
    revision: crypto.randomUUID(),
    value: draft,
    attachments,
    synced,
  }
  transaction.objectStore('drafts').put(record)
  await transactionDone(transaction)
  return record
}

export const queuedDrafts = async () => {
  const database = await openDatabase()
  const transaction = database.transaction('drafts', 'readonly')
  const records = await requestResult(transaction.objectStore('drafts').getAll()) as QueuedDraft[]
  await transactionDone(transaction)
  return records.sort((left, right) => left.savedAt - right.savedAt)
}

export const queuedDraft = async (conversationId: string) => {
  const database = await openDatabase()
  const transaction = database.transaction('drafts', 'readonly')
  const record = await requestResult(transaction.objectStore('drafts').get(conversationId)) as QueuedDraft | undefined
  await transactionDone(transaction)
  return record
}

export const removeQueuedDraft = async (conversationId: string, revision?: string) => {
  const database = await openDatabase()
  const transaction = database.transaction('drafts', 'readwrite')
  const store = transaction.objectStore('drafts')
  if (!revision) {
    store.delete(conversationId)
  } else {
    const request = store.get(conversationId)
    request.onsuccess = () => {
      const current = request.result as QueuedDraft | undefined
      if (current?.revision === revision) store.delete(conversationId)
    }
  }
  await transactionDone(transaction)
}

const mergeDraft = (conversation: ApiConversation, drafts: Map<string, QueuedDraft>): ApiConversation => {
  const queued = drafts.get(conversation.id)?.value
  if (!queued) return conversation
  const attachmentIds = new Set(queued.attachmentIds ?? [])
  return {
    ...conversation,
    draft: queued.body || undefined,
    draftHtml: queued.html || undefined,
    draftAttachments: conversation.draftAttachments?.filter(attachment => attachmentIds.has(attachment.id)),
    draftAccountId: queued.accountId,
    draftRecipients: queued.recipients.map(recipient => recipient.address),
    draftCc: queued.cc?.map(recipient => recipient.address),
    draftBcc: queued.bcc?.map(recipient => recipient.address),
    draftSubject: queued.subject,
    draftThreadId: queued.threadId,
  }
}

export const mergeQueuedMailboxDrafts = async (mailbox: ApiMailbox) => {
  const drafts = new Map((await queuedDrafts()).map(draft => [draft.key, draft]))
  return { ...mailbox, conversations: mailbox.conversations.map(conversation => mergeDraft(conversation, drafts)) }
}

export const mergeQueuedConversationDraft = async (conversation: ApiConversation) => {
  const drafts = new Map((await queuedDrafts()).map(draft => [draft.key, draft]))
  return mergeDraft(conversation, drafts)
}

export const clearOfflineData = async () => {
  if (!('indexedDB' in window)) return
  const database = await databasePromise?.catch(() => undefined)
  database?.close()
  databasePromise = undefined
  await new Promise<void>((resolve, reject) => {
    const request = indexedDB.deleteDatabase(databaseName)
    request.onsuccess = () => resolve()
    request.onerror = () => reject(request.error ?? new Error('The offline cache could not be removed.'))
    request.onblocked = () => reject(new Error('Close other Kern tabs before you sign out.'))
  })
}

export const clearOfflineAccount = async (accountId: string) => {
  const database = await openDatabase()
  const transaction = database.transaction(['mailboxes', 'conversations', 'drafts'], 'readwrite')
  const removeMatches = <T extends { key: string }>(storeName: 'mailboxes' | 'conversations' | 'drafts', matches: (record: T) => boolean) => {
    const store = transaction.objectStore(storeName)
    const request = store.getAll()
    request.onsuccess = () => (request.result as T[]).filter(matches).forEach(record => store.delete(record.key))
  }
  removeMatches<CacheRecord<ApiMailbox>>('mailboxes', record => record.value.accounts.some(account => account.id === accountId) ||
    record.value.conversations.some(conversation => conversation.accountId === accountId))
  removeMatches<CacheRecord<ApiConversation>>('conversations', record => record.value.accountId === accountId)
  removeMatches<QueuedDraft>('drafts', record => record.value.accountId === accountId)
  await transactionDone(transaction)
}
