import type { ApiConversation, ApiMailbox } from './mail-api'

const databaseName = 'kern-mail'
const databaseVersion = 1
const mailboxLimit = 12
const conversationLimit = 20

type CacheRecord<T> = {
  key: string
  savedAt: number
  value: T
}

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

export const mailboxCacheKey = (folder: string, account: string) => `${folder}\u0000${account}`

export const cacheMailbox = (key: string, mailbox: ApiMailbox) => writeBounded('mailboxes', {
  key,
  savedAt: Date.now(),
  value: mailbox,
}, mailboxLimit)

export const cachedMailbox = (key: string) => read<ApiMailbox>('mailboxes', key)

export const cacheConversation = (conversation: ApiConversation) => writeBounded('conversations', {
  key: conversation.id,
  savedAt: Date.now(),
  value: conversation,
}, conversationLimit)

export const cachedConversation = (id: string) => read<ApiConversation>('conversations', id)
