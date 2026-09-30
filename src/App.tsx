import { FormEvent, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import {
  Archive,
  ArchiveRestore,
  ArrowDown,
  ArrowUp,
  AtSign,
  Bell,
  BellOff,
  Bold,
  BriefcaseBusiness,
  Check,
  ChevronDown,
  ChevronLeft,
  Circle,
  CircleCheck,
  Clock3,
  Download,
  Ellipsis,
  FileText,
  Folder,
  FolderPlus,
  Forward,
  GraduationCap,
  GripHorizontal,
  Image as ImageIcon,
  Inbox,
  Info,
  Italic,
  Link,
  LoaderCircle,
  Languages,
  List,
  ListFilter,
  ListOrdered,
  Mail,
  MailCheck,
  Menu,
  Newspaper,
  Paperclip,
  Pencil,
  Pin,
  PinOff,
  PanelLeftClose,
  PanelLeftOpen,
  Plus,
  ReceiptText,
  RemoveFormatting,
  Reply,
  ReplyAll,
  RefreshCw,
  RotateCcw,
  Search,
  Send,
  Settings,
  ShieldAlert,
  Sparkles,
  Star,
  Trash2,
  Underline,
  UserMinus,
  UserRound,
  Quote,
  X,
} from 'lucide-react'
import { ApiAccount, ApiAttachment, ApiConversation, ApiConversationPage, ApiFolderRule, ApiMailbox, ApiMessage, ConversationOrder, MailApiError, mailApi } from './mail-api'
import { conversationTopics, messageTopicID, messagesForTopic, resolveTopicSelection } from './thread-topics'
import { automaticReadMessageIDs, autoReadDelayMilliseconds, isEmailFillerText, keepActiveItem, mergePages, scrollAnimationDuration, unreadDelta, unreadInboundMessageIDs } from './mail-pages'
import { MailSearch, TopicSpotlight } from './MailSearch'
import type { TopicOption } from './MailSearch'
import { browserTranslationAvailable, browserTranslationTarget, supportedTranslationLanguages, translateMessageInBrowser, translationErrorMessage, translationTargetName } from './browser-translation'

type AccountId = string
type FolderId = string

type Attachment = {
  id?: string
  name: string
  size: string
  bytes?: number
  mimeType?: string
  type: 'pdf' | 'image' | 'document'
  inline?: boolean
  contentId?: string
}

type MailMessage = {
  id: string
  providerId?: string
  threadId?: string
  sender: 'them' | 'you'
  author: string
  address: string
  recipients?: string[]
  cc?: string[]
  bcc?: string[]
  topic: string
  date: string
  time: string
  body: string[]
  html?: string
  attachments?: Attachment[]
  readState?: 'unread' | 'read' | 'keep'
  delivery?: 'waiting' | 'sent' | 'failed' | 'unknown'
  unsubscribeUrl?: string
  oneClickUnsubscribe?: boolean
  avatarURL?: string
}

type Conversation = {
  id: string
  name: string
  address: string
  initials: string
  color: string
  preview: string
  time: string
  unreadTotal?: number
  pinned?: boolean
  pinnedFolders?: FolderId[]
  muted?: boolean
  draft?: string
  draftHTML?: string
  draftAttachments?: Attachment[]
  draftAccount?: AccountId
  draftRecipients?: string[]
  draftCc?: string[]
  draftBcc?: string[]
  draftSubject?: string
  draftThread?: string
  account: AccountId
  folders: FolderId[]
  archived?: boolean
  spam?: boolean
  messages: MailMessage[]
  avatarURL?: string
}

type SendReview = {
  submissionId: string
  source: 'composer' | 'new-mail'
  conversationId: string
  accountId: AccountId
  conversationTemplate?: Conversation
  message: MailMessage
  draft: string
  wasNewTopic: boolean
  subjectDraft: string
  previousTopic: string
  recipients?: MailRecipient[]
  cc?: MailRecipient[]
  bcc?: MailRecipient[]
  threadId?: string
  replyToMessageId?: string
  replyMode?: 'reply' | 'reply-all'
  attachments: Attachment[]
}

type PendingSend = SendReview & {
  deadline: number
  outboxId?: string
  removeConversationOnUndo: boolean
  previousPreview: string
  previousTime: string
}

type MailRecipient = {
  address: string
  name: string
}

type NewMailDraft = {
  recipients: MailRecipient[]
  recipientQuery: string
  cc: string
  bcc: string
  subject: string
  body: string
  html: string
  account: AccountId
  attachments: Attachment[]
}

type SharedLink = { href: string; label: string; message: MailMessage }

type FolderIconId = 'folder' | 'work' | 'school' | 'important' | 'receipts' | 'people' | 'services' | 'newsletters' | 'documents' | 'archive' | 'images' | 'mail'
type CustomFolder = { id: FolderId; label: string; iconId: FolderIconId }
type FolderRuleDraft = ApiFolderRule & { id: string }
type MailAccount = { id: AccountId; name: string; address: string; provider: string; defaultSender: boolean; signature?: string; signatureHTML?: string; lastSyncAt?: string; syncError?: string; historyComplete?: boolean; avatarURL?: string; letter: string; color: string }
type PushStatus = 'checking' | 'enabled' | 'disabled' | 'denied' | 'unsupported' | 'unavailable' | 'offline'
type SettingsSection = 'appearance' | 'reading' | 'accounts' | 'composer' | 'folders' | 'notifications' | 'language' | 'application' | 'security'
type ThemePreference = 'system' | 'light' | 'dark'
type DensityPreference = 'compact' | 'comfortable'
type AccentPreference = 'blue' | 'violet' | 'orange' | 'rose' | 'green'
type ReplyPreference = 'reply' | 'reply-all'
type SendDelayPreference = '5' | '10' | '30' | '60'
type RemoteImagePreference = 'ask' | 'always'
type AutoReadPreference = 'off' | '1' | '3' | '5' | '10'
type ConfirmationRequest = { title: string; message: string; confirmLabel: string; action: () => void | Promise<void> }
type RowMenuState = { conversationId: string; top: number; left: number }
type MessageTranslation = { status: 'loading' | 'translated'; body?: string[]; html?: string }
type SelectOption = { value: string; label: string; detail?: string; color?: string; icon?: React.ReactNode }
type InstallPromptEvent = Event & { prompt: () => Promise<void>; userChoice: Promise<{ outcome: 'accepted' | 'dismissed' }> }

const readPreference = <T extends string>(key: string, allowed: readonly T[], fallback: T) => {
  try {
    const value = window.localStorage.getItem(key) as T | null
    return value && allowed.includes(value) ? value : fallback
  } catch {
    return fallback
  }
}

const storePreference = (key: string, value: string) => {
  try {
    window.localStorage.setItem(key, value)
  } catch {
    // The interface still works when browser storage is unavailable.
  }
}

const defaultConversationListWidth = 348
const minimumConversationListWidth = 280
const maximumConversationListWidth = 680
const defaultSharedContentWidth = 276
const minimumSharedContentWidth = 220
const maximumSharedContentWidth = 520
const emptyMessageIDs = new Set<string>()
const scrollAnimations = new WeakMap<HTMLElement, number>()
const conversationOrderOptions: SelectOption[] = [
  { value: 'newest', label: 'Newest first', detail: 'Latest activity at the top', icon: <ArrowDown size={15} /> },
  { value: 'oldest', label: 'Oldest first', detail: 'Earliest activity at the top', icon: <ArrowUp size={15} /> },
]

const animateScroll = (element: HTMLElement, requestedTop: number) => {
  const previous = scrollAnimations.get(element)
  if (previous !== undefined) window.cancelAnimationFrame(previous)
  const top = Math.max(0, Math.min(requestedTop, element.scrollHeight - element.clientHeight))
  const start = element.scrollTop
  const distance = top - start
  const duration = scrollAnimationDuration(distance, window.matchMedia('(prefers-reduced-motion: reduce)').matches)
  if (duration === 0) {
    element.scrollTop = top
    scrollAnimations.delete(element)
    return
  }
  const startedAt = window.performance.now()
  const step = (now: number) => {
    const progress = Math.min(1, (now - startedAt) / duration)
    element.scrollTop = start + distance * (1 - (1 - progress) ** 3)
    if (progress < 1) scrollAnimations.set(element, window.requestAnimationFrame(step))
    else scrollAnimations.delete(element)
  }
  scrollAnimations.set(element, window.requestAnimationFrame(step))
}

const readConversationListWidth = () => {
  try {
    const value = Number(window.localStorage.getItem('kern-conversation-list-width'))
    return Number.isFinite(value) && value > 0
      ? Math.min(maximumConversationListWidth, Math.max(minimumConversationListWidth, value))
      : defaultConversationListWidth
  } catch {
    return defaultConversationListWidth
  }
}

const readSharedContentWidth = () => {
  try {
    const value = Number(window.localStorage.getItem('kern-shared-content-width'))
    return Number.isFinite(value) && value > 0
      ? Math.min(maximumSharedContentWidth, Math.max(minimumSharedContentWidth, value))
      : defaultSharedContentWidth
  } catch {
    return defaultSharedContentWidth
  }
}

const emptyNewMail: NewMailDraft = { recipients: [], recipientQuery: '', cc: '', bcc: '', subject: '', body: '', html: '', account: 'gmail', attachments: [] }

const seedAccounts: MailAccount[] = [
  { id: 'gmail' as const, name: 'Personal Gmail', address: 'emma.laine@gmail.com', provider: 'google', defaultSender: true, letter: 'G', color: '#a74e35' },
  { id: 'school' as const, name: 'VAMK School', address: 'e2200123@edu.vamk.fi', provider: 'google', defaultSender: false, letter: 'V', color: '#417164' },
]

const folderItems: { id: FolderId; label: string; icon: typeof Inbox }[] = [
  { id: 'all', label: 'All mail', icon: Inbox },
  { id: 'unread', label: 'Unread', icon: Mail },
  { id: 'important', label: 'Important', icon: Star },
  { id: 'people', label: 'People', icon: UserRound },
  { id: 'work', label: 'Work', icon: BriefcaseBusiness },
  { id: 'school', label: 'School', icon: GraduationCap },
  { id: 'services', label: 'Services', icon: AtSign },
  { id: 'newsletters', label: 'Newsletters', icon: Newspaper },
  { id: 'receipts', label: 'Receipts', icon: ReceiptText },
]

const folderIconOptions: { id: FolderIconId; label: string; icon: typeof Inbox }[] = [
  { id: 'folder', label: 'Folder', icon: Folder },
  { id: 'work', label: 'Work', icon: BriefcaseBusiness },
  { id: 'school', label: 'School', icon: GraduationCap },
  { id: 'important', label: 'Important', icon: Star },
  { id: 'receipts', label: 'Receipts', icon: ReceiptText },
  { id: 'people', label: 'People', icon: UserRound },
  { id: 'services', label: 'Services', icon: AtSign },
  { id: 'newsletters', label: 'Newsletters', icon: Newspaper },
  { id: 'documents', label: 'Documents', icon: FileText },
  { id: 'archive', label: 'Archive', icon: Archive },
  { id: 'images', label: 'Images', icon: ImageIcon },
  { id: 'mail', label: 'Mail', icon: Mail },
]

const folderIconMap = Object.fromEntries(folderIconOptions.map(item => [item.id, item.icon])) as Record<FolderIconId, typeof Inbox>

const folderRuleOptions = [
  { field: 'account', label: 'Account', placeholder: 'Account address' },
  { field: 'sender', label: 'Sender', placeholder: 'name@example.com' },
  { field: 'sender_domain', label: 'Sender domain', placeholder: 'example.com' },
  { field: 'recipient', label: 'Recipient', placeholder: 'name@example.com' },
  { field: 'unread', label: 'Unread', placeholder: 'true or false' },
  { field: 'important', label: 'Important', placeholder: 'true or false' },
  { field: 'starred', label: 'Starred', placeholder: 'true or false' },
  { field: 'has_attachment', label: 'Has attachment', placeholder: 'true or false' },
  { field: 'automated', label: 'Automated sender', placeholder: 'true or false' },
  { field: 'provider_label', label: 'Provider label', placeholder: 'Label name' },
  { field: 'message_category', label: 'Message category', placeholder: 'promotions' },
] as const

const accentOptions: { id: AccentPreference; label: string; color: string }[] = [
  { id: 'blue', label: 'Blue', color: '#4daaf0' },
  { id: 'violet', label: 'Violet', color: '#a78bfa' },
  { id: 'orange', label: 'Orange', color: '#e38b68' },
  { id: 'rose', label: 'Rose', color: '#e8799a' },
  { id: 'green', label: 'Green', color: '#61c49d' },
]

const booleanFolderRuleFields = new Set(['unread', 'important', 'starred', 'has_attachment', 'automated'])
const fixedFolderIds = new Set<FolderId>(['all', 'unread', 'archive', 'spam'])

const defaultFolderRuleValue = (field: string, accounts: MailAccount[]) => {
  if (booleanFolderRuleFields.has(field)) return 'true'
  if (field === 'account') return accounts[0]?.id ?? ''
  if (field === 'message_category') return 'promotions'
  return ''
}

const seedConversations: Conversation[] = [
  {
    id: 'antti', name: 'Antti Virtanen', address: 'antti.virtanen@edu.vamk.fi', initials: 'AV', color: '#8d5d49',
    preview: 'Yes. B201. See you tomorrow.', time: '08:31', pinned: true, pinnedFolders: ['all'], account: 'school',
    folders: ['people', 'school', 'important'],
    messages: [
      { id: 'a1', sender: 'them', author: 'Antti Virtanen', address: 'antti.virtanen@edu.vamk.fi', topic: 'TCP/IP Course', date: '12 Aug', time: '10:42', body: ['The first lesson starts at 10:00 tomorrow.', 'Room B201. The schedule for the first module is attached.'], attachments: [{ name: 'course-schedule.pdf', size: '284 KB', type: 'pdf' }], readState: 'read' },
      { id: 'a2', sender: 'you', author: 'You', address: 'e2200123@edu.vamk.fi', topic: 'TCP/IP Course', date: '12 Aug', time: '11:03', body: ['Thank you. Is the room B201 in the main building?'] },
      { id: 'a3', sender: 'them', author: 'Antti Virtanen', address: 'antti.virtanen@edu.vamk.fi', topic: 'Assignment deadline', date: '14 Aug', time: '15:18', body: ['I moved the first assignment deadline to Friday, 22 August.', 'Please submit one PDF in Moodle before 16:00.'], readState: 'read' },
      { id: 'a4', sender: 'you', author: 'You', address: 'e2200123@edu.vamk.fi', topic: 'Assignment deadline', date: '14 Aug', time: '15:46', body: ['That works for me. Thank you for the update.'] },
      { id: 'a5', sender: 'them', author: 'Antti Virtanen', address: 'antti.virtanen@edu.vamk.fi', topic: 'TCP/IP Course', date: 'Today', time: '08:31', body: ['Yes. B201. See you tomorrow.'], readState: 'read' },
    ],
  },
  {
    id: 'kela', name: 'Kela', address: 'no-reply@kela.fi', initials: 'K', color: '#526754',
    preview: 'A new decision is available in OmaKela', time: 'Yesterday', pinned: true, pinnedFolders: ['all'], account: 'gmail',
    folders: ['services', 'important'],
    messages: [
      { id: 'k1', sender: 'them', author: 'Kela', address: 'no-reply@kela.fi', topic: 'Decision available in OmaKela', date: 'Yesterday', time: '14:06', body: ['A new decision is available in OmaKela.', 'Sign in to OmaKela to read the decision. For privacy, the decision is not attached to this email.'], readState: 'unread' },
      { id: 'k2', sender: 'them', author: 'Kela', address: 'no-reply@kela.fi', topic: 'Application received', date: 'Yesterday', time: '14:08', body: ['We have received your application. You can follow its status in OmaKela.'], readState: 'keep' },
    ],
  },
  {
    id: 'github', name: 'GitHub', address: 'notifications@github.com', initials: 'GH', color: '#45484b',
    preview: 'Mira requested changes on your pull request', time: 'Monday', muted: true, draft: 'I can reproduce this issue…', account: 'gmail',
    folders: ['work', 'services'],
    messages: [
      { id: 'g1', sender: 'them', author: 'GitHub', address: 'notifications@github.com', topic: '[kern/web] Improve thread grouping (#184)', date: 'Monday', time: '17:22', body: ['Mira Salonen requested changes on your pull request.', 'The subject normalization handles Re:, but not localized prefixes. Could you add one case for VS:?'], attachments: [{ name: 'review-notes.txt', size: '3 KB', type: 'document' }], readState: 'read' },
    ],
  },
  {
    id: 'maya', name: 'Maya Salonen', address: 'maya@northline.fi', initials: 'MS', color: '#78566f',
    preview: 'The revised plan is attached. Let me know…', time: 'Monday', account: 'gmail',
    folders: ['people', 'work', 'important'],
    messages: [
      { id: 'm1', sender: 'you', author: 'You', address: 'emma.laine@gmail.com', topic: 'Q3 project plan', date: '8 Aug', time: '09:12', body: ['Hi Maya,', 'I added the delivery milestones we agreed on. Could you check the September dates?'] },
      { id: 'm2', sender: 'them', author: 'Maya Salonen', address: 'maya@northline.fi', topic: 'Q3 project plan', date: 'Monday', time: '10:04', body: ['The revised plan is attached. Let me know if the new review date works for you.'], attachments: [{ name: 'Q3-project-plan.docx', size: '86 KB', type: 'document' }], readState: 'read' },
    ],
  },
  {
    id: 'nordea', name: 'Nordea', address: 'info@nordea.fi', initials: 'N', color: '#5a636b',
    preview: 'Your monthly statement is ready', time: '11 Aug', account: 'gmail',
    folders: ['services', 'receipts'],
    messages: [
      { id: 'n1', sender: 'them', author: 'Nordea', address: 'info@nordea.fi', topic: 'Monthly statement', date: '11 Aug', time: '07:45', body: ['Your monthly statement is ready in Nordea Netbank.', 'For your security, we never include a direct sign-in link in these messages.'], readState: 'read' },
    ],
  },
  {
    id: 'mikko', name: 'Mikko Lehto', address: 'mikko.lehto@gmail.com', initials: 'ML', color: '#7b6648',
    preview: 'Here are the photos from Saturday', time: '9 Aug', account: 'gmail',
    folders: ['people'],
    messages: [
      { id: 'mi1', sender: 'them', author: 'Mikko Lehto', address: 'mikko.lehto@gmail.com', topic: 'Photos from Saturday', date: '9 Aug', time: '19:20', body: ['Here are the photos from Saturday. The originals are in the shared folder.'], attachments: [{ name: 'harbour-01.jpg', size: '2.1 MB', type: 'image' }, { name: 'harbour-02.jpg', size: '1.8 MB', type: 'image' }], readState: 'read' },
    ],
  },
  {
    id: 'notion', name: 'Notion', address: 'team@makenotion.com', initials: 'N', color: '#494846',
    preview: 'Five changes in Product planning', time: '8 Aug', muted: true, account: 'gmail',
    folders: ['services', 'newsletters'],
    messages: [
      { id: 'no1', sender: 'them', author: 'Notion', address: 'team@makenotion.com', topic: 'Product planning updates', date: '8 Aug', time: '16:10', body: ['There were five changes in Product planning this week.', 'Open Notion to review the updated tasks and decisions.'], readState: 'keep' },
    ],
  },
  {
    id: 'library', name: 'VAMK Library', address: 'library@vamk.fi', initials: 'VL', color: '#47706b',
    preview: 'Your reserved book is ready for collection', time: '7 Aug', account: 'school',
    folders: ['school', 'services'], archived: true,
    messages: [
      { id: 'l1', sender: 'them', author: 'VAMK Library', address: 'library@vamk.fi', topic: 'Reservation available', date: '7 Aug', time: '11:30', body: ['Your reserved book is ready for collection.', 'Please collect it from the main library by 21 August.'], readState: 'read' },
    ],
  },
]

const emptyConversation: Conversation = {
  id: '', name: '', address: '', initials: '', color: '#5f6f78', preview: '', time: '', account: '', folders: [], messages: [],
}

const avatarPalette = [
  { backgroundColor: '#2f6f9f', color: '#fff' }, { backgroundColor: '#7255a5', color: '#fff' },
  { backgroundColor: '#9b4f66', color: '#fff' }, { backgroundColor: '#97601f', color: '#fff' },
  { backgroundColor: '#337665', color: '#fff' }, { backgroundColor: '#4f669f', color: '#fff' },
  { backgroundColor: '#d8b35f', color: '#251d0d' }, { backgroundColor: '#83c6ba', color: '#102824' },
  { backgroundColor: '#d39aaa', color: '#321820' }, { backgroundColor: '#9fbbe2', color: '#14253b' },
]

const avatarAppearance = (address: string) => {
  let hash = 2166136261
  for (const character of address.trim().toLowerCase()) {
    hash ^= character.charCodeAt(0)
    hash = Math.imul(hash, 16777619)
  }
  return avatarPalette[(hash >>> 0) % avatarPalette.length]
}

function AddressAvatar({ className, address, initials, avatarURL }: { className: string; address: string; initials: string; avatarURL?: string }) {
  return <span className={className} style={avatarAppearance(address)} aria-hidden="true">
    <b>{initials}</b>
    {avatarURL && <img src={avatarURL} alt="" referrerPolicy="no-referrer" onError={event => { event.currentTarget.hidden = true }} />}
  </span>
}

function Avatar({ conversation, size = 'normal' }: { conversation: Conversation; size?: 'normal' | 'small' }) {
  return <AddressAvatar className={`avatar ${size}`} address={conversation.address} initials={conversation.initials} avatarURL={conversation.avatarURL} />
}

function IconButton({ label, children, onClick, active = false, className = '', disabled = false }: { label: string; children: React.ReactNode; onClick?: React.MouseEventHandler<HTMLButtonElement>; active?: boolean; className?: string; disabled?: boolean }) {
  return <button className={`icon-button${active ? ' active' : ''}${className ? ` ${className}` : ''}`} type="button" aria-label={label} title={label} onClick={onClick} disabled={disabled}>{children}</button>
}

function AIButton({ label, className = '' }: { label: string; className?: string }) {
  return <button className={`ai-action ${className}`} type="button" disabled title={`${label} — coming soon`} aria-label={`${label} — coming soon`}>
    <Sparkles size={16} /><span>{label} <small>Soon</small></span>
  </button>
}

function CustomSelect({ value, options, onChange, label, className = '', placement = 'bottom', renderValue }: {
  value: string
  options: SelectOption[]
  onChange: (value: string) => void
  label: string
  className?: string
  placement?: 'top' | 'bottom'
  renderValue?: (option: SelectOption) => React.ReactNode
}) {
  const [open, setOpen] = useState(false)
  const root = useRef<HTMLDivElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const menu = useRef<HTMLDivElement>(null)
  const selected = options.find(option => option.value === value) ?? options[0]

  useEffect(() => {
    if (!open) return
    const frame = window.requestAnimationFrame(() => menu.current?.querySelector<HTMLButtonElement>('[aria-selected="true"]')?.focus())
    const closeOutside = (event: PointerEvent) => {
      if (!root.current?.contains(event.target as Node)) setOpen(false)
    }
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setOpen(false)
        trigger.current?.focus()
      }
    }
    document.addEventListener('pointerdown', closeOutside)
    document.addEventListener('keydown', closeOnEscape)
    return () => {
      window.cancelAnimationFrame(frame)
      document.removeEventListener('pointerdown', closeOutside)
      document.removeEventListener('keydown', closeOnEscape)
    }
  }, [open])

  const moveFocus = (event: React.KeyboardEvent<HTMLDivElement>) => {
    if (!open || !['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
    const items = Array.from(menu.current?.querySelectorAll<HTMLButtonElement>('[role="option"]') ?? [])
    if (items.length === 0) return
    event.preventDefault()
    const current = Math.max(0, items.indexOf(document.activeElement as HTMLButtonElement))
    const next = event.key === 'Home' ? 0 : event.key === 'End' ? items.length - 1 : (current + (event.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length
    items[next].focus()
  }

  if (!selected) return null
  return (
    <div className={`custom-select ${className}${open ? ' open' : ''}`} ref={root} onKeyDown={moveFocus}>
      <button className="custom-select-trigger" ref={trigger} type="button" aria-label={label} aria-haspopup="listbox" aria-expanded={open} onClick={() => setOpen(value => !value)}>
        {renderValue ? renderValue(selected) : <><span className="custom-select-option-icon">{selected.color ? <i style={{ backgroundColor: selected.color }} /> : selected.icon}</span><span className="custom-select-value"><strong>{selected.label}</strong>{selected.detail && <small>{selected.detail}</small>}</span></>}
        <ChevronDown className="custom-select-chevron" size={14} />
      </button>
      {open && <div className={`custom-select-menu ${placement}`} ref={menu} role="listbox" aria-label={label}>
        {options.map(option => <button type="button" role="option" aria-selected={option.value === value} className={option.value === value ? 'selected' : ''} key={option.value} onClick={() => { onChange(option.value); setOpen(false); trigger.current?.focus() }}>
          <span className="custom-select-option-icon">{option.color ? <i style={{ backgroundColor: option.color }} /> : option.icon}</span>
          <span><strong>{option.label}</strong>{option.detail && <small>{option.detail}</small>}</span>
          {option.value === value && <Check size={14} />}
        </button>)}
      </div>}
    </div>
  )
}

function AttachmentChips({ items, onRemove, disabled }: { items: Attachment[]; onRemove: (id: string | undefined) => void; disabled: boolean }) {
  if (items.length === 0) return null
  return <div className="composer-attachments" aria-label="Attached files">
    {items.map(attachment => (
      <span key={attachment.id ?? attachment.name}>
        {attachment.type === 'image' && attachment.inline && attachment.id
          ? <img className="composer-attachment-preview" src={mailApi.attachmentURL(attachment.id, true)} alt="" />
          : attachment.type === 'image' ? <ImageIcon size={15} /> : <FileText size={15} />}
        <strong>{attachment.name}</strong>
        <small>{attachment.size}</small>
        <button type="button" aria-label={`Remove ${attachment.name}`} disabled={disabled} onClick={() => onRemove(attachment.id)}><X size={14} /></button>
      </span>
    ))}
  </div>
}

function AttachmentDownloadLink({ attachment }: { attachment: Attachment }) {
  const content = <>
    <span className="file-icon">{attachment.type === 'image' ? <ImageIcon size={20} /> : <FileText size={20} />}</span>
    <span><strong>{attachment.name}</strong><small>{attachment.size} · {attachment.type === 'pdf' ? 'PDF document' : attachment.type}</small></span>
    <Download size={17} />
  </>
  return attachment.id
    ? <a className="attachment-card" href={mailApi.attachmentURL(attachment.id)} download={attachment.name}>{content}</a>
    : <span className="attachment-card unavailable" aria-label={`${attachment.name} is unavailable in demo mode`}>{content}</span>
}

const emailPattern = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

const escapeEditorText = (value: string) => value
  .replaceAll('&', '&amp;')
  .replaceAll('<', '&lt;')
  .replaceAll('>', '&gt;')
  .replaceAll('\n', '<br>')

const normalizeLinkAddress = (input: string) => {
  const trimmed = input.trim()
  if (!trimmed) return null
  const value = emailPattern.test(trimmed)
    ? `mailto:${trimmed}`
    : /^(https?:|mailto:)/i.test(trimmed) ? trimmed : `https://${trimmed}`
  try {
    const protocol = new URL(value).protocol
    return protocol === 'http:' || protocol === 'https:' || protocol === 'mailto:' ? value : null
  } catch {
    return null
  }
}

function RichTextEditor({ text, html, onChange, placeholder, label, initialHeight, maxHeight, toolbar, toolbarEnd, attachments = [], insertImage, onImageInserted }: {
  text: string
  html: string
  onChange: (text: string, html: string) => void
  placeholder: string
  label: string
  initialHeight: number
  maxHeight: number
  toolbar: boolean
  toolbarEnd?: React.ReactNode
  attachments?: Attachment[]
  insertImage?: Attachment | null
  onImageInserted?: () => void
}) {
  const [height, setHeight] = useState(initialHeight)
  const [linkEditorOpen, setLinkEditorOpen] = useState(false)
  const [linkAddress, setLinkAddress] = useState('')
  const [linkError, setLinkError] = useState('')
  const editor = useRef<HTMLDivElement>(null)
  const savedSelection = useRef<Range | null>(null)
  useEffect(() => {
    if (!editor.current) return
    const nextHTML = hydrateInlineImages(html || escapeEditorText(text), attachments)
    if (editor.current.innerHTML !== nextHTML) editor.current.innerHTML = nextHTML
  }, [attachments, html, text])

  const emitChange = () => {
    if (!editor.current) return
    const nextText = editor.current.innerText.replaceAll('\u00a0', ' ').replaceAll('\r', '')
    onChange(nextText, nextText.trim() ? editor.current.innerHTML : '')
  }

  useEffect(() => {
    if (!editor.current || !insertImage?.id || !insertImage.contentId) return
    const image = document.createElement('img')
    image.src = mailApi.attachmentURL(insertImage.id, true)
    image.alt = insertImage.name
    image.dataset.kernContentId = insertImage.contentId
    const trailingBreak = document.createElement('br')
    const selection = window.getSelection()
    const range = selection?.rangeCount ? selection.getRangeAt(0) : null
    if (range && editor.current.contains(range.commonAncestorContainer)) {
      range.deleteContents()
      range.insertNode(trailingBreak)
      range.insertNode(image)
      range.setStartAfter(trailingBreak)
      range.collapse(true)
      selection?.removeAllRanges()
      selection?.addRange(range)
    } else {
      editor.current.append(image, trailingBreak)
    }
    editor.current.focus()
    emitChange()
    onImageInserted?.()
  }, [insertImage])

  const format = (command: 'bold' | 'italic' | 'underline' | 'insertUnorderedList' | 'insertOrderedList' | 'formatBlock' | 'removeFormat', value?: string) => {
    if (!editor.current) return
    editor.current.focus()
    document.execCommand(command, false, value)
    emitChange()
  }

  const openLinkEditor = () => {
    if (!editor.current) return
    const selection = window.getSelection()
    const range = selection?.rangeCount ? selection.getRangeAt(0).cloneRange() : null
    savedSelection.current = range && editor.current.contains(range.commonAncestorContainer) ? range : null
    setLinkAddress('')
    setLinkError('')
    setLinkEditorOpen(true)
  }

  const closeLinkEditor = () => {
    setLinkEditorOpen(false)
    setLinkError('')
    savedSelection.current = null
  }

  const applyLink = () => {
    if (!editor.current) return
    const address = normalizeLinkAddress(linkAddress)
    if (!address) {
      setLinkError('Enter a valid web or email address.')
      return
    }
    editor.current.focus()
    const selection = window.getSelection()
    const range = savedSelection.current
    if (range && editor.current.contains(range.commonAncestorContainer)) {
      selection?.removeAllRanges()
      selection?.addRange(range)
    }
    if (!range || range.collapsed) {
      const insertionRange = range ?? document.createRange()
      if (!range) {
        insertionRange.selectNodeContents(editor.current)
        insertionRange.collapse(false)
      }
      const anchor = document.createElement('a')
      anchor.href = address
      anchor.textContent = address.replace(/^mailto:/i, '')
      insertionRange.insertNode(anchor)
      insertionRange.setStartAfter(anchor)
      insertionRange.collapse(true)
      selection?.removeAllRanges()
      selection?.addRange(insertionRange)
    } else {
      document.execCommand('createLink', false, address)
    }
    emitChange()
    closeLinkEditor()
  }

  const startResize = (event: React.PointerEvent<HTMLButtonElement>) => {
    event.preventDefault()
    const startY = event.clientY
    const startHeight = height
    const move = (moveEvent: PointerEvent) => setHeight(Math.min(maxHeight, Math.max(64, startHeight + startY - moveEvent.clientY)))
    const stop = () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', stop)
      window.removeEventListener('pointercancel', stop)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', stop)
    window.addEventListener('pointercancel', stop)
  }
  return <div className="rich-editor">
    {toolbar && <div className="rich-editor-toolbar" role="toolbar" aria-label="Text formatting">
      <button type="button" aria-label="Bold" title="Bold" onMouseDown={event => { event.preventDefault(); format('bold') }}><Bold size={17} /></button>
      <button type="button" aria-label="Italic" title="Italic" onMouseDown={event => { event.preventDefault(); format('italic') }}><Italic size={17} /></button>
      <button type="button" aria-label="Underline" title="Underline" onMouseDown={event => { event.preventDefault(); format('underline') }}><Underline size={17} /></button>
      <i className="rich-toolbar-divider" aria-hidden="true" />
      <button type="button" aria-label="Bulleted list" title="Bulleted list" onMouseDown={event => { event.preventDefault(); format('insertUnorderedList') }}><List size={17} /></button>
      <button type="button" aria-label="Numbered list" title="Numbered list" onMouseDown={event => { event.preventDefault(); format('insertOrderedList') }}><ListOrdered size={17} /></button>
      <button type="button" aria-label="Quote" title="Quote" onMouseDown={event => { event.preventDefault(); format('formatBlock', 'blockquote') }}><Quote size={17} /></button>
      <i className="rich-toolbar-divider" aria-hidden="true" />
      <button type="button" aria-label="Add link" title="Add link" aria-expanded={linkEditorOpen} onMouseDown={event => { event.preventDefault(); openLinkEditor() }}><Link size={17} /></button>
      <button type="button" aria-label="Clear formatting" title="Clear formatting" onMouseDown={event => { event.preventDefault(); format('removeFormat') }}><RemoveFormatting size={17} /></button>
      <span className="rich-toolbar-spacer" />
      {toolbarEnd}
      {linkEditorOpen && <div className="link-editor-popover" role="dialog" aria-label="Add link" onKeyDown={event => {
        if (event.key === 'Escape') { event.preventDefault(); closeLinkEditor() }
        if (event.key === 'Enter') { event.preventDefault(); applyLink() }
      }}>
        <label><span>Link address</span><input autoFocus value={linkAddress} onChange={event => { setLinkAddress(event.target.value); setLinkError('') }} placeholder="https://example.com" aria-invalid={Boolean(linkError)} /></label>
        {linkError && <small>{linkError}</small>}
        <div><button type="button" onClick={closeLinkEditor}>Cancel</button><button type="button" className="link-apply" onClick={applyLink}>Add link</button></div>
      </div>}
    </div>}
    <div className="resizable-textarea" style={{ height }}>
      <div
        ref={editor}
        className="rich-editor-input"
        contentEditable
        suppressContentEditableWarning
        role="textbox"
        aria-multiline="true"
        aria-label={label}
        data-placeholder={placeholder}
        onInput={emitChange}
        onPaste={event => {
          event.preventDefault()
          document.execCommand('insertText', false, event.clipboardData.getData('text/plain'))
          window.requestAnimationFrame(emitChange)
        }}
      />
      <button
        type="button"
        className="textarea-resize"
        role="slider"
        aria-label="Message editor height"
        aria-orientation="vertical"
        aria-valuemin={64}
        aria-valuemax={maxHeight}
        aria-valuenow={height}
        title="Drag up to expand"
        onPointerDown={startResize}
        onDoubleClick={() => setHeight(initialHeight)}
        onKeyDown={event => {
          if (event.key === 'ArrowUp') setHeight(value => Math.min(maxHeight, value + 24))
          else if (event.key === 'ArrowDown') setHeight(value => Math.max(64, value - 24))
          else if (event.key === 'Home') setHeight(64)
          else if (event.key === 'End') setHeight(maxHeight)
          else return
          event.preventDefault()
        }}
      ><GripHorizontal size={16} /></button>
    </div>
  </div>
}

const mapAccount = (account: ApiAccount): MailAccount => ({
  id: account.id,
  name: account.name,
  address: account.address,
  provider: account.provider,
  defaultSender: account.defaultSender,
  signature: account.signature,
  signatureHTML: account.signatureHtml,
  lastSyncAt: account.lastSyncAt,
  syncError: account.syncError,
  historyComplete: account.historyComplete,
  letter: account.name.trim().charAt(0).toUpperCase() || '@',
  color: avatarAppearance(account.address).backgroundColor,
  avatarURL: account.avatarUrl,
})

const formatBytes = (bytes: number) => {
  if (bytes < 1_000) return `${bytes} B`
  if (bytes < 1_000_000) return `${Math.round(bytes / 1_000)} KB`
  return `${(bytes / 1_000_000).toFixed(1)} MB`
}

const formatSyncTime = (value?: string) => {
  if (!value) return 'Not synchronized yet'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return 'Synchronization time is unavailable'
  return `Last synchronized ${new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(date)}`
}

const formatSessionTime = (value: string) => {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? 'Unknown start time' : `Started ${new Intl.DateTimeFormat('en', { dateStyle: 'medium' }).format(date)}`
}

const maxAttachmentCount = 10
const maxAttachmentBytes = 18 * 1024 * 1024

const mapApiAttachment = (attachment: ApiAttachment): Attachment => ({
  id: attachment.id,
  name: attachment.name,
  size: formatBytes(attachment.size),
  bytes: attachment.size,
  mimeType: attachment.type,
  type: attachment.type.includes('image') ? 'image' : attachment.type.includes('pdf') ? 'pdf' : 'document',
  inline: attachment.inline,
  contentId: attachment.contentId,
})

const toApiAttachment = (attachment: Attachment): ApiAttachment | null => attachment.id ? {
  id: attachment.id,
  name: attachment.name,
  size: attachment.bytes ?? 0,
  type: attachment.mimeType ?? 'application/octet-stream',
  inline: attachment.inline,
  contentId: attachment.contentId,
} : null

const hydrateInlineImages = (source: string, attachments: Attachment[], loadRemote = false) => {
  if (!source || (!source.includes('data-kern-content-id') && (!loadRemote || !source.includes('data-kern-remote-src')))) return source
  const document = new DOMParser().parseFromString(source, 'text/html')
  const byContentID = new Map(attachments.filter(attachment => attachment.id && attachment.contentId)
    .map(attachment => [attachment.contentId, attachment]))
  document.querySelectorAll<HTMLImageElement>('img[data-kern-content-id]').forEach(image => {
    const attachment = byContentID.get(image.dataset.kernContentId)
    if (!attachment?.id) return
    image.src = mailApi.attachmentURL(attachment.id, true)
    image.loading = 'lazy'
  })
  if (loadRemote) document.querySelectorAll<HTMLImageElement>('img[data-kern-remote-src]').forEach(image => {
    const source = image.dataset.kernRemoteSrc
    if (!source) return
    try {
      const url = new URL(source)
      if (url.protocol !== 'http:' && url.protocol !== 'https:') return
      image.src = url.href
    } catch {
      return
    }
    image.loading = 'lazy'
    image.referrerPolicy = 'no-referrer'
  })
  return document.body.innerHTML
}

const remoteImageCount = (source?: string) => {
  if (!source?.includes('data-kern-remote-src')) return 0
  return new DOMParser().parseFromString(source, 'text/html').querySelectorAll('img[data-kern-remote-src]').length
}

const removeInlineImage = (source: string, contentID?: string) => {
  if (!source || !contentID) return source
  const document = new DOMParser().parseFromString(source, 'text/html')
  document.querySelectorAll<HTMLImageElement>('img[data-kern-content-id]').forEach(image => {
    if (image.dataset.kernContentId === contentID) image.remove()
  })
  return document.body.innerHTML
}

const formatMessageMoment = (value: string) => {
  const date = new Date(value)
  const today = new Date()
  const sameDay = date.getFullYear() === today.getFullYear() && date.getMonth() === today.getMonth() && date.getDate() === today.getDate()
  return {
    date: sameDay ? 'Today' : new Intl.DateTimeFormat('en', { day: 'numeric', month: 'short' }).format(date),
    time: new Intl.DateTimeFormat('en', { hour: '2-digit', minute: '2-digit', hour12: false }).format(date),
  }
}

const splitAddresses = (value: string) => value
  .split(/[,;\n]+/)
  .map(address => address.trim().toLowerCase())
  .filter(Boolean)

const validAddressField = (value: string) => splitAddresses(value).every(address => emailPattern.test(address))
const normalizeAddressField = (value: string) => splitAddresses(value).join(', ')

const recipientName = (address: string, conversations: Conversation[]) => conversations
  .find(conversation => conversation.address.toLowerCase() === address)?.name
  ?? address.split('@')[0].split(/[._-]/).filter(Boolean).map(part => part[0].toUpperCase() + part.slice(1)).join(' ')

const recipientsFromAddresses = (addresses: string[], conversations: Conversation[]) => addresses.map(address => ({
  address,
  name: recipientName(address, conversations),
}))

const uniqueExternalAddresses = (addresses: string[], accounts: MailAccount[]) => {
  const own = new Set(accounts.map(account => account.address.toLowerCase()))
  return Array.from(new Set(addresses.map(address => address.trim().toLowerCase()).filter(address => emailPattern.test(address) && !own.has(address))))
}

const hasDuplicateEnvelopeAddress = (...groups: MailRecipient[][]) => {
  const addresses = groups.flat().map(recipient => recipient.address.trim().toLowerCase())
  return new Set(addresses).size !== addresses.length
}

const openRichLink = (event: React.MouseEvent<HTMLDivElement>) => {
  const link = (event.target as HTMLElement).closest('a')
  if (!link?.href) return
  event.preventDefault()
  window.open(link.href, '_blank', 'noopener,noreferrer')
}

type MessageSections = {
  main: string[]
  quoted: string[]
  signature: string[]
  mainHTML?: string
  quotedHTML?: string
  signatureHTML?: string
}

const splitPlainMessage = (body: string[]): MessageSections => {
  const quoteIndex = body.findIndex(line => /^\s*>/.test(line) || /^On .{3,} wrote:\s*$/i.test(line.trim()) ||
    /^-{2,}\s*Original Message\s*-{2,}$/i.test(line.trim()))
  const signatureIndex = body.findIndex((line, index) => index > 0 && (/^--\s*$/.test(line) ||
    /^Sent from my\b/i.test(line.trim()) || /^Get Outlook for\b/i.test(line.trim())))
  const hasSignature = signatureIndex >= 0 && (quoteIndex < 0 || signatureIndex < quoteIndex)
  const mainEnd = Math.min(quoteIndex < 0 ? body.length : quoteIndex, hasSignature ? signatureIndex : body.length)
  return {
    main: body.slice(0, mainEnd),
    signature: hasSignature ? body.slice(signatureIndex, quoteIndex < 0 ? body.length : quoteIndex) : [],
    quoted: quoteIndex < 0 ? [] : body.slice(quoteIndex),
  }
}

const extractHTMLSection = (document: Document, selector: string) => {
  const elements = Array.from(document.body.querySelectorAll<HTMLElement>(selector))
    .filter(element => !element.parentElement?.closest(selector))
  const html = elements.map(element => element.outerHTML).join('')
  elements.forEach(element => element.remove())
  return html
}

const splitHTMLMessage = (source: string): MessageSections => {
  const document = new DOMParser().parseFromString(source, 'text/html')
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
  const fillerNodes: Node[] = []
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    if (isEmailFillerText(node.textContent ?? '')) fillerNodes.push(node)
  }
  fillerNodes.forEach(node => node.parentNode?.removeChild(node))
  const quotedHTML = extractHTMLSection(document, '[data-kern-section="quoted"], blockquote')
  const signatureHTML = extractHTMLSection(document, '[data-kern-section="signature"]')
  return { main: [], quoted: [], signature: [], mainHTML: document.body.innerHTML, quotedHTML, signatureHTML }
}

function MessageContent({ message, loadRemoteByDefault, language }: { message: MailMessage; loadRemoteByDefault: boolean; language?: string }) {
  const [loadRemote, setLoadRemote] = useState(loadRemoteByDefault)
  const [imageFailed, setImageFailed] = useState(false)
  const [imageAttempt, setImageAttempt] = useState(0)
  const contentRef = useRef<HTMLDivElement>(null)
  const sections = useMemo(() => message.html ? splitHTMLMessage(message.html) : splitPlainMessage(message.body), [message.body, message.html])
  const blockedImages = useMemo(() => remoteImageCount(message.html), [message.html])
  useEffect(() => setLoadRemote(loadRemoteByDefault), [loadRemoteByDefault])
  const richPart = (html: string) => <div key={imageAttempt} className="message-html" onClick={openRichLink}
    onErrorCapture={event => { if (event.target instanceof HTMLImageElement) { event.target.hidden = true; setImageFailed(true) } }}
    dangerouslySetInnerHTML={{ __html: hydrateInlineImages(html, message.attachments ?? [], loadRemote) }} />
  return <div ref={contentRef} className="message-content" lang={language}>
    {blockedImages > 0 && !loadRemote && <button className="remote-image-control" type="button" onClick={() => setLoadRemote(true)}>
      <ImageIcon size={14} /> Load {blockedImages} external {blockedImages === 1 ? 'image' : 'images'}
    </button>}
    {imageFailed && <button className="remote-image-control" type="button" onClick={() => { setImageFailed(false); setImageAttempt(value => value + 1) }}>
      <RefreshCw size={14} /> Some images did not load. Retry
    </button>}
    {sections.mainHTML !== undefined
      ? richPart(sections.mainHTML)
      : sections.main.map((paragraph, index) => <p key={index}>{paragraph}</p>)}
    {(sections.signatureHTML || sections.signature.length > 0) && <details className="collapsed-email-section">
      <summary>Show signature</summary>
      {sections.signatureHTML ? richPart(sections.signatureHTML) : sections.signature.map((paragraph, index) => <p key={index}>{paragraph}</p>)}
    </details>}
    {(sections.quotedHTML || sections.quoted.length > 0) && <details className="collapsed-email-section quoted-section">
      <summary>Show quoted text</summary>
      {sections.quotedHTML ? richPart(sections.quotedHTML) : sections.quoted.map((paragraph, index) => <p key={index}>{paragraph}</p>)}
    </details>}
  </div>
}

const linksFromMessage = (message: MailMessage): SharedLink[] => {
  const links = new Map<string, string>()
  const add = (href: string, label = '') => {
    try {
      const url = new URL(href)
      if (url.protocol !== 'http:' && url.protocol !== 'https:') return
      links.set(url.href, label.trim() || url.hostname)
    } catch {
      return
    }
  }
  if (message.html) {
    const document = new DOMParser().parseFromString(message.html, 'text/html')
    document.querySelectorAll<HTMLAnchorElement>('a[href]').forEach(link => add(link.href, link.textContent ?? ''))
  }
  message.body.join('\n').match(/https?:\/\/[^\s<>"']+/gi)?.forEach(href => add(href.replace(/[),.;!?]+$/, '')))
  return Array.from(links, ([href, label]) => ({ href, label, message }))
}

const messageMatchesSearch = (message: MailMessage, query: string) => {
  const htmlText = message.html ? new DOMParser().parseFromString(message.html, 'text/html').body.textContent ?? '' : ''
  return [message.author, message.address, message.topic, ...message.body, htmlText,
    ...(message.attachments ?? []).map(attachment => attachment.name)].join(' ').toLowerCase().includes(query)
}

const mapApiMessage = (message: ApiMessage): MailMessage => {
  const moment = formatMessageMoment(message.sentAt)
  return {
    id: message.id,
    providerId: message.providerId,
    threadId: message.threadId,
    sender: message.sender,
    author: message.author,
    address: message.address,
    recipients: message.recipients,
    cc: message.cc,
    bcc: message.bcc,
    topic: message.topic,
    date: moment.date,
    time: moment.time,
    body: message.body,
    html: message.html,
    attachments: message.attachments?.map(mapApiAttachment),
    readState: message.readState,
    delivery: message.delivery,
    unsubscribeUrl: message.unsubscribeUrl,
    oneClickUnsubscribe: message.oneClickUnsubscribe,
    avatarURL: message.avatarUrl,
  }
}

const mapApiConversation = (conversation: ApiConversation, folder: FolderId = 'all'): Conversation => ({
  id: conversation.id,
  name: conversation.name,
  address: conversation.address,
  initials: conversation.initials,
  color: avatarAppearance(conversation.address).backgroundColor,
  preview: conversation.preview,
  time: formatMessageMoment(conversation.updatedAt).time,
  unreadTotal: conversation.unreadCount,
  pinned: conversation.pinnedFolderIds?.includes(folder === 'everything' ? 'all' : folder) ?? conversation.pinned,
  pinnedFolders: conversation.pinnedFolderIds,
  muted: conversation.muted,
  draft: conversation.draft,
  draftHTML: conversation.draftHtml,
  draftAttachments: conversation.draftAttachments?.map(mapApiAttachment),
  draftAccount: conversation.draftAccountId,
  draftRecipients: conversation.draftRecipients,
  draftCc: conversation.draftCc,
  draftBcc: conversation.draftBcc,
  draftSubject: conversation.draftSubject,
  draftThread: conversation.draftThreadId,
  account: conversation.accountId,
  folders: conversation.folderIds,
  archived: conversation.archived,
  spam: conversation.spam,
  messages: (conversation.messages ?? []).map(mapApiMessage),
  avatarURL: conversation.avatarUrl,
})

const apiErrorMessage = (error: unknown) => error instanceof MailApiError ? error.message : 'The mail service request failed.'

const initialConversationID = () => {
  const value = new URL(window.location.href).searchParams.get('conversation') ?? ''
  return /^[a-z0-9-]{1,80}$/i.test(value) ? value : 'antti'
}

const decodeApplicationServerKey = (value: string) => {
  const padding = '='.repeat((4 - value.length % 4) % 4)
  const binary = window.atob((value + padding).replace(/-/g, '+').replace(/_/g, '/'))
  return Uint8Array.from(binary, character => character.charCodeAt(0))
}

const subscriptionUsesKey = (subscription: PushSubscription, key: Uint8Array) => {
  const current = subscription.options.applicationServerKey
  if (!current) return false
  const bytes = new Uint8Array(current)
  return bytes.length === key.length && bytes.every((value, index) => value === key[index])
}

const unreadCount = (conversation: Conversation) => conversation.unreadTotal
  ?? conversation.messages.filter(message => message.sender === 'them' && message.readState !== 'read').length

const selectMailboxPages = (result: { pages: ApiMailbox[] }) => ({
  ...result.pages[0], conversations: mergePages(result.pages.map(page => page.conversations)),
})
const selectConversationPages = (result: { pages: ApiConversation[] }) => ({
  ...result.pages[0], messages: mergePages(result.pages.map(page => page.messages ?? []))
    .sort((left, right) => Date.parse(left.sentAt) - Date.parse(right.sentAt) || (left.id < right.id ? -1 : left.id > right.id ? 1 : 0)),
})
const selectSearchPages = (result: { pages: ApiConversationPage[] }) => mergePages(result.pages.map(page => page.items))

export default function App() {
  const [accounts, setAccounts] = useState(seedAccounts)
  const [conversations, setConversations] = useState(seedConversations)
  const [activeFolder, setActiveFolder] = useState<FolderId>('all')
  const [accountFilter, setAccountFilter] = useState<'all' | AccountId>('all')
  const [conversationOrder, setConversationOrder] = useState<ConversationOrder>(() => readPreference('kern-conversation-order', ['newest', 'oldest'], 'newest'))
  const [activeId, setActiveId] = useState(initialConversationID)
  const [activeTopic, setActiveTopic] = useState('all')
  const [replyTargetId, setReplyTargetId] = useState<string | null>(seedConversations[0]?.messages.at(-1)?.id ?? null)
  const [highlightedMessageId, setHighlightedMessageId] = useState<string | null>(null)
  const [messageTranslations, setMessageTranslations] = useState<Record<string, MessageTranslation>>({})
  const [visibleTranslationTargets, setVisibleTranslationTargets] = useState<Record<string, string>>({})
  const [translationTarget, setTranslationTarget] = useState(() => readPreference('kern-translation-target', supportedTranslationLanguages, browserTranslationTarget()))
  const [defaultReplyAction, setDefaultReplyAction] = useState<ReplyPreference>(() => readPreference('kern-default-reply', ['reply', 'reply-all'], 'reply'))
  const [sendDelay, setSendDelay] = useState<SendDelayPreference>(() => readPreference('kern-send-delay', ['5', '10', '30', '60'], '10'))
  const [remoteImagePreference, setRemoteImagePreference] = useState<RemoteImagePreference>(() => readPreference('kern-remote-images', ['ask', 'always'], 'ask'))
  const [autoReadDelay, setAutoReadDelay] = useState<AutoReadPreference>(() => readPreference('kern-auto-read-delay', ['off', '1', '3', '5', '10'], '1'))
  const [searchQuery, setSearchQuery] = useState('')
  const [searchOpen, setSearchOpen] = useState(false)
  const [topicSpotlightOpen, setTopicSpotlightOpen] = useState(false)
  const searchSelectedID = useRef('')
  const [conversationSearchOpen, setConversationSearchOpen] = useState(false)
  const [conversationSearch, setConversationSearch] = useState('')
  const [debouncedSearch, setDebouncedSearch] = useState('')
  const [composerText, setComposerText] = useState('')
  const [composerHTML, setComposerHTML] = useState('')
  const [composerAttachments, setComposerAttachments] = useState<Attachment[]>([])
  const [composerInsertImage, setComposerInsertImage] = useState<Attachment | null>(null)
  const [composerUploading, setComposerUploading] = useState(false)
  const [composerAccount, setComposerAccount] = useState<AccountId>('school')
  const [newTopic, setNewTopic] = useState(false)
  const [newSubject, setNewSubject] = useState('')
  const [filesOpen, setFilesOpen] = useState(false)
  const [showJumpToLatest, setShowJumpToLatest] = useState(false)
  const [fileFilter, setFileFilter] = useState<'files' | 'images' | 'links'>('files')
  const [sidebarOpen, setSidebarOpen] = useState(false)
  const [mobilePane, setMobilePane] = useState<'list' | 'conversation'>('list')
  const [metadataId, setMetadataId] = useState<string | null>(null)
  const [originalMessage, setOriginalMessage] = useState<{ id: string; source: string } | null>(null)
  const [confirmation, setConfirmation] = useState<ConfirmationRequest | null>(null)
  const [originalLoadingId, setOriginalLoadingId] = useState<string | null>(null)
  const [statusMenuId, setStatusMenuId] = useState<string | null>(null)
  const [showCopies, setShowCopies] = useState(false)
  const [composerCc, setComposerCc] = useState('')
  const [composerBcc, setComposerBcc] = useState('')
  const [composeMode, setComposeMode] = useState<'reply' | 'reply-all'>('reply')
  const [sendReview, setSendReview] = useState<SendReview | null>(null)
  const [pendingSend, setPendingSend] = useState<PendingSend | null>(null)
  const [pendingSeconds, setPendingSeconds] = useState(0)
  const [sendSubmitting, setSendSubmitting] = useState(false)
  const [sendCanceling, setSendCanceling] = useState(false)
  const [newMailOpen, setNewMailOpen] = useState(false)
  const [newMail, setNewMail] = useState<NewMailDraft>(emptyNewMail)
  const [newMailDraftReady, setNewMailDraftReady] = useState(false)
  const [newMailUploading, setNewMailUploading] = useState(false)
  const [newMailInsertImage, setNewMailInsertImage] = useState<Attachment | null>(null)
  const [newMailCopiesOpen, setNewMailCopiesOpen] = useState(false)
  const [recipientMenuOpen, setRecipientMenuOpen] = useState(false)
  const [sidebarCollapsed, setSidebarCollapsed] = useState(false)
  const [showAllFolders, setShowAllFolders] = useState(false)
  const [rowMenu, setRowMenu] = useState<RowMenuState | null>(null)
  const [listMenuOpen, setListMenuOpen] = useState(false)
  const [selectionMode, setSelectionMode] = useState(false)
  const [selectedConversationIDs, setSelectedConversationIDs] = useState<Set<string>>(() => new Set())
  const [bulkAction, setBulkAction] = useState<'read' | 'unread' | 'trash' | 'folder-read' | null>(null)
  const [conversationMenuOpen, setConversationMenuOpen] = useState(false)
  const [composerDetailsOpen, setComposerDetailsOpen] = useState(false)
  const [formattingOpen, setFormattingOpen] = useState(false)
  const [customFolders, setCustomFolders] = useState<CustomFolder[]>([])
  const [newFolderOpen, setNewFolderOpen] = useState(false)
  const [editingFolderId, setEditingFolderId] = useState<FolderId | null>(null)
  const [folderManagerMode, setFolderManagerMode] = useState<'conversation' | 'settings' | null>(null)
  const [folderSelection, setFolderSelection] = useState<FolderId[]>([])
  const [accountSettingsOpen, setAccountSettingsOpen] = useState(false)
  const [settingsSection, setSettingsSection] = useState<SettingsSection>('appearance')
  const [themePreference, setThemePreference] = useState<ThemePreference>(() => readPreference('kern-theme', ['system', 'light', 'dark'], 'system'))
  const [accentPreference, setAccentPreference] = useState<AccentPreference>(() => readPreference('kern-accent', ['blue', 'violet', 'orange', 'rose', 'green'], 'blue'))
  const [densityPreference, setDensityPreference] = useState<DensityPreference>(() => readPreference('kern-density', ['compact', 'comfortable'], 'compact'))
  const [showConversationPreviews, setShowConversationPreviews] = useState(() => readPreference('kern-previews', ['show', 'hide'], 'show') === 'show')
  const [accountAction, setAccountAction] = useState<string | null>(null)
  const [accountNotice, setAccountNotice] = useState<string | null>(null)
  const [settingsNotice, setSettingsNotice] = useState<string | null>(null)
  const [pushStatus, setPushStatus] = useState<PushStatus>('checking')
  const [pushAction, setPushAction] = useState(false)
  const [installPrompt, setInstallPrompt] = useState<InstallPromptEvent | null>(null)
  const [appInstalled, setAppInstalled] = useState(() => window.matchMedia('(display-mode: standalone)').matches)
  const [sessionAction, setSessionAction] = useState<string | null>(null)
  const [signatureAccountId, setSignatureAccountId] = useState<AccountId | null>(null)
  const [signatureDraft, setSignatureDraft] = useState('')
  const [folderDraft, setFolderDraft] = useState<{ name: string; iconId: FolderIconId; addCurrent: boolean; rules: FolderRuleDraft[] }>({ name: '', iconId: 'folder', addCurrent: true, rules: [] })
  const [syncError, setSyncError] = useState<string | null>(null)
  const [unsubscribePending, setUnsubscribePending] = useState<string | null>(null)
  const [unsubscribeRequests, setUnsubscribeRequests] = useState<Set<string>>(() => new Set())
  const [conversationListWidth, setConversationListWidth] = useState(readConversationListWidth)
  const [sharedContentWidth, setSharedContentWidth] = useState(readSharedContentWidth)
  const [retainedUnreadMessages, setRetainedUnreadMessages] = useState<{ conversationId: string; ids: Set<string> }>({ conversationId: '', ids: new Set() })
  const composerFileInput = useRef<HTMLInputElement>(null)
  const composerImageInput = useRef<HTMLInputElement>(null)
  const newMailFileInput = useRef<HTMLInputElement>(null)
  const newMailImageInput = useRef<HTMLInputElement>(null)
  const activeIdRef = useRef(activeId)
  const composerConversationRef = useRef('')
  const draftSaveChain = useRef(Promise.resolve())
  const newMailDraftSaveChain = useRef(Promise.resolve())
  const lastLocalConversationDraftSave = useRef(0)
  const lastLocalStandaloneDraftSave = useRef(0)
  const messageHistoryRef = useRef<HTMLDivElement>(null)
  const scrolledConversationRef = useRef('')
  const messageHighlightTimer = useRef<number | null>(null)
  const liveRefreshTimer = useRef<number | null>(null)
  const manualUnreadMessageIDs = useRef(new Set<string>())
  const closedConversationIDRef = useRef('')

  const availableConversationListWidth = () => {
    const sidebarWidth = window.innerWidth > 1180 ? (sidebarCollapsed ? 64 : 228) : 0
    const messageWidth = window.innerWidth > 1180 ? 470 : window.innerWidth > 900 ? 450 : 430
    return Math.max(minimumConversationListWidth, Math.min(maximumConversationListWidth, window.innerWidth - sidebarWidth - messageWidth))
  }

  const saveConversationListWidth = (value: number) => {
    const width = Math.round(Math.min(availableConversationListWidth(), Math.max(minimumConversationListWidth, value)))
    setConversationListWidth(width)
    storePreference('kern-conversation-list-width', String(width))
  }

  const startConversationListResize = (event: React.PointerEvent<HTMLButtonElement>) => {
    if (event.button !== 0) return
    event.preventDefault()
    const startX = event.clientX
    const startWidth = event.currentTarget.parentElement?.getBoundingClientRect().width ?? conversationListWidth
    let width = startWidth
    document.documentElement.classList.add('resizing-panes')
    const move = (moveEvent: PointerEvent) => {
      width = Math.min(availableConversationListWidth(), Math.max(minimumConversationListWidth, startWidth + moveEvent.clientX - startX))
      setConversationListWidth(width)
    }
    const stop = () => {
      document.documentElement.classList.remove('resizing-panes')
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', stop)
      window.removeEventListener('pointercancel', stop)
      saveConversationListWidth(width)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', stop)
    window.addEventListener('pointercancel', stop)
  }

  const resizeConversationListWithKeyboard = (event: React.KeyboardEvent<HTMLButtonElement>) => {
    const currentWidth = event.currentTarget.parentElement?.getBoundingClientRect().width ?? conversationListWidth
    const nextWidth = event.key === 'Home'
      ? minimumConversationListWidth
      : event.key === 'End'
        ? availableConversationListWidth()
        : event.key === 'ArrowLeft'
          ? currentWidth - 16
          : event.key === 'ArrowRight'
            ? currentWidth + 16
            : null
    if (nextWidth === null) return
    event.preventDefault()
    saveConversationListWidth(nextWidth)
  }

  const availableSharedContentWidth = (stage?: HTMLElement | null) => {
    const stageWidth = stage?.getBoundingClientRect().width ?? window.innerWidth
    const messageSpace = window.innerWidth <= 900 ? 48 : 420
    return Math.max(minimumSharedContentWidth, Math.min(maximumSharedContentWidth, stageWidth - messageSpace))
  }

  const saveSharedContentWidth = (value: number, stage?: HTMLElement | null) => {
    const width = Math.round(Math.min(availableSharedContentWidth(stage), Math.max(minimumSharedContentWidth, value)))
    setSharedContentWidth(width)
    storePreference('kern-shared-content-width', String(width))
  }

  const startSharedContentResize = (event: React.PointerEvent<HTMLButtonElement>) => {
    if (event.button !== 0) return
    event.preventDefault()
    const panel = event.currentTarget.parentElement
    const stage = panel?.parentElement
    const startX = event.clientX
    const startWidth = panel?.getBoundingClientRect().width ?? sharedContentWidth
    let width = startWidth
    document.documentElement.classList.add('resizing-panes')
    const move = (moveEvent: PointerEvent) => {
      width = Math.min(availableSharedContentWidth(stage), Math.max(minimumSharedContentWidth, startWidth + startX - moveEvent.clientX))
      setSharedContentWidth(width)
    }
    const stop = () => {
      document.documentElement.classList.remove('resizing-panes')
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', stop)
      window.removeEventListener('pointercancel', stop)
      saveSharedContentWidth(width, stage)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', stop)
    window.addEventListener('pointercancel', stop)
  }

  const resizeSharedContentWithKeyboard = (event: React.KeyboardEvent<HTMLButtonElement>) => {
    const panel = event.currentTarget.parentElement
    const stage = panel?.parentElement
    const currentWidth = panel?.getBoundingClientRect().width ?? sharedContentWidth
    const nextWidth = event.key === 'Home'
      ? minimumSharedContentWidth
      : event.key === 'End'
        ? availableSharedContentWidth(stage)
        : event.key === 'ArrowLeft'
          ? currentWidth + 16
          : event.key === 'ArrowRight'
            ? currentWidth - 16
            : null
    if (nextWidth === null) return
    event.preventDefault()
    saveSharedContentWidth(nextWidth, stage)
  }
  const mailboxQuery = useInfiniteQuery({
    queryKey: ['mailbox', activeFolder, accountFilter, conversationOrder],
    initialPageParam: '',
    queryFn: ({ pageParam }) => mailApi.loadMailbox(activeFolder, accountFilter, pageParam, conversationOrder),
    getNextPageParam: page => page.offline ? undefined : page.nextCursor,
    select: selectMailboxPages,
    placeholderData: previousData => previousData,
    retry: false,
    refetchInterval: query => query.state.data?.pages[0]?.offline ? 15_000 : false,
    refetchOnWindowFocus: false,
  })
  const authProvidersQuery = useQuery({
    queryKey: ['auth-providers'],
    queryFn: mailApi.authProviders,
    staleTime: Number.POSITIVE_INFINITY,
    retry: false,
    refetchOnWindowFocus: false,
  })
  const hasMailbox = mailboxQuery.data !== undefined
  const conversationQuery = useInfiniteQuery({
    queryKey: ['conversation', activeId, activeFolder === 'spam' ? 'spam' : 'all'],
    initialPageParam: '',
    queryFn: ({ pageParam }) => mailApi.loadConversation(activeId, pageParam, activeFolder === 'spam' ? 'spam' : 'all'),
    getNextPageParam: page => mailboxQuery.data?.offline ? undefined : page.nextCursor,
    select: selectConversationPages,
    enabled: hasMailbox && Boolean(activeId),
    retry: false,
    refetchOnWindowFocus: false,
  })
  const searchResultsQuery = useInfiniteQuery({
    queryKey: ['conversation-search', debouncedSearch, accountFilter],
    initialPageParam: '',
    queryFn: ({ pageParam }) => mailApi.searchConversations(debouncedSearch, accountFilter, pageParam),
    getNextPageParam: page => page.nextCursor,
    select: selectSearchPages,
    enabled: searchOpen && hasMailbox && !mailboxQuery.data?.offline && Boolean(debouncedSearch),
    retry: false,
    refetchOnWindowFocus: false,
  })
  const pushConfigurationQuery = useQuery({
    queryKey: ['push-configuration'],
    queryFn: mailApi.pushConfiguration,
    enabled: hasMailbox && !mailboxQuery.data?.offline,
    retry: false,
    refetchOnWindowFocus: false,
  })
  const standaloneDraftQuery = useQuery({
    queryKey: ['standalone-draft', Boolean(mailboxQuery.data?.offline)],
    queryFn: () => mailApi.loadStandaloneDraft(Boolean(mailboxQuery.data?.offline)),
    enabled: hasMailbox,
    retry: false,
    refetchOnWindowFocus: false,
  })
  const sessionsQuery = useQuery({
    queryKey: ['device-sessions'],
    queryFn: mailApi.sessions,
    enabled: accountSettingsOpen && settingsSection === 'security' && !mailboxQuery.data?.offline,
    retry: false,
    refetchOnWindowFocus: false,
  })

  useEffect(() => {
    const media = window.matchMedia('(prefers-color-scheme: dark)')
    const applyTheme = () => {
      const theme = themePreference === 'system' ? media.matches ? 'dark' : 'light' : themePreference
      document.documentElement.dataset.theme = theme
      document.querySelector<HTMLMetaElement>('meta[name="theme-color"]')?.setAttribute('content', theme === 'dark' ? '#1e1e1e' : '#f3f1ec')
    }
    applyTheme()
    if (themePreference !== 'system') return
    media.addEventListener('change', applyTheme)
    return () => media.removeEventListener('change', applyTheme)
  }, [themePreference])

  useEffect(() => storePreference('kern-theme', themePreference), [themePreference])
  useEffect(() => {
    document.documentElement.dataset.accent = accentPreference
    storePreference('kern-accent', accentPreference)
  }, [accentPreference])
  useEffect(() => storePreference('kern-density', densityPreference), [densityPreference])
  useEffect(() => storePreference('kern-previews', showConversationPreviews ? 'show' : 'hide'), [showConversationPreviews])
  useEffect(() => storePreference('kern-translation-target', translationTarget), [translationTarget])
  useEffect(() => storePreference('kern-default-reply', defaultReplyAction), [defaultReplyAction])
  useEffect(() => storePreference('kern-send-delay', sendDelay), [sendDelay])
  useEffect(() => storePreference('kern-remote-images', remoteImagePreference), [remoteImagePreference])
  useEffect(() => storePreference('kern-auto-read-delay', autoReadDelay), [autoReadDelay])
  useEffect(() => storePreference('kern-conversation-order', conversationOrder), [conversationOrder])

  useEffect(() => {
    const ready = (event: Event) => {
      event.preventDefault()
      setInstallPrompt(event as InstallPromptEvent)
    }
    const installed = () => {
      setInstallPrompt(null)
      setAppInstalled(true)
    }
    window.addEventListener('beforeinstallprompt', ready)
    window.addEventListener('appinstalled', installed)
    return () => {
      window.removeEventListener('beforeinstallprompt', ready)
      window.removeEventListener('appinstalled', installed)
    }
  }, [])

  useEffect(() => {
    const shortcut = (event: KeyboardEvent) => {
      if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        setSearchOpen(open => !open)
      }
    }
    window.addEventListener('keydown', shortcut)
    return () => window.removeEventListener('keydown', shortcut)
  }, [])

  useEffect(() => {
    const closeConversation = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return
      if (rowMenu || listMenuOpen || conversationMenuOpen || statusMenuId || filesOpen || conversationSearchOpen) {
        setRowMenu(null)
        setListMenuOpen(false)
        setConversationMenuOpen(false)
        setStatusMenuId(null)
        setFilesOpen(false)
        setConversationSearchOpen(false)
        setConversationSearch('')
        return
      }
      if (document.querySelector('dialog[open], [role="dialog"][aria-modal="true"]')) return
      const target = event.target as HTMLElement | null
      if (target?.isContentEditable || target?.closest('input, textarea, select')) return
      if (!activeIdRef.current) return
      event.preventDefault()
      closedConversationIDRef.current = activeIdRef.current
      activeIdRef.current = ''
      setActiveId('')
      setMobilePane('list')
    }
    window.addEventListener('keydown', closeConversation)
    return () => window.removeEventListener('keydown', closeConversation)
  }, [conversationMenuOpen, conversationSearchOpen, filesOpen, listMenuOpen, rowMenu, statusMenuId])

  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedSearch(searchQuery.trim()), 250)
    return () => window.clearTimeout(timer)
  }, [searchQuery])

  useEffect(() => {
    const url = new URL(window.location.href)
    const result = url.searchParams.get('oauth')
    if (!result) return
    url.searchParams.delete('oauth')
    window.history.replaceState(null, '', url.pathname + url.search + url.hash)
    if (result === 'connected') {
      setAccountNotice('The email account is connected. Synchronization has started.')
      setSettingsSection('accounts')
      setAccountSettingsOpen(true)
      return
    }
    setSyncError(result === 'denied' ? 'Email account access was not granted.' : 'The email account could not be connected.')
  }, [])

  useEffect(() => {
    activeIdRef.current = activeId
  }, [activeId])

  useEffect(() => () => {
    if (messageHighlightTimer.current !== null) window.clearTimeout(messageHighlightTimer.current)
  }, [])

  useEffect(() => {
    if (!mailboxQuery.data) return
    const nextAccounts = mailboxQuery.data.accounts.map(mapAccount)
    setAccounts(nextAccounts)
    setAccountFilter(current => current === 'all' || nextAccounts.some(account => account.id === current) ? current : 'all')
    setComposerAccount(current => nextAccounts.some(account => account.id === current) ? current : nextAccounts[0]?.id ?? '')
    let nextConversations = mailboxQuery.data.conversations.map(conversation => mapApiConversation(conversation, activeFolder))
    const selectedSearchResult = searchSelectedID.current === activeId && conversations.find(conversation => conversation.id === activeId)
    if (selectedSearchResult && !nextConversations.some(conversation => conversation.id === activeId)) nextConversations.push(selectedSearchResult)
    if (activeFolder === 'unread') nextConversations = keepActiveItem(nextConversations, conversations, activeId)
    if (nextConversations.length > 0) {
      const selected = closedConversationIDRef.current && !activeId ? undefined : nextConversations.find(conversation => conversation.id === activeId) ?? nextConversations[0]
      setConversations(current => nextConversations.map(summary => {
        if (conversationQuery.data?.id !== summary.id) return summary
        const detail = current.find(conversation => conversation.id === summary.id)
        return detail ? { ...summary, messages: detail.messages } : summary
      }))
      if (selected) {
        if (composerConversationRef.current !== selected.id) {
          setComposerText(selected.draft ?? '')
          setComposerHTML(selected.draftHTML ?? '')
          setComposerAttachments(selected.draftAttachments ?? [])
          setComposerAccount(selected.draftAccount ?? selected.account)
          setComposerCc(selected.draftCc?.join(', ') ?? '')
          setComposerBcc(selected.draftBcc?.join(', ') ?? '')
          setComposeMode((selected.draftRecipients?.length ?? 0) > 1 ? 'reply-all' : 'reply')
          const isNewTopicDraft = Boolean(selected.draftAccount && !selected.draftThread)
          setNewTopic(isNewTopicDraft)
          setNewSubject(isNewTopicDraft ? selected.draftSubject ?? '' : '')
          setShowCopies(Boolean(selected.draftCc?.length || selected.draftBcc?.length))
          setComposerDetailsOpen(isNewTopicDraft || Boolean(selected.draftCc?.length || selected.draftBcc?.length))
          composerConversationRef.current = selected.id
        }
        activeIdRef.current = selected.id
        setActiveId(selected.id)
        setComposerAccount(current => mailboxQuery.data.accounts.some(account => account.id === current) ? current : selected.draftAccount ?? selected.account)
        if (selected.id !== activeId) {
          const unreadView = activeFolder === 'unread'
          setActiveTopic(unreadView ? 'unread' : selected.draftThread ? `thread:${selected.draftThread}` : 'all')
          setRetainedUnreadMessages({ conversationId: unreadView ? selected.id : '', ids: new Set(unreadView ? unreadInboundMessageIDs(selected.messages) : []) })
        }
      }
    } else {
      setConversations([])
      activeIdRef.current = ''
      setActiveId('')
    }
    setCustomFolders(mailboxQuery.data.folders.filter(folder => !folder.system).map(folder => ({
      id: folder.id,
      label: folder.name,
      iconId: Object.prototype.hasOwnProperty.call(folderIconMap, folder.icon) ? folder.icon as FolderIconId : 'folder',
    })))
    setSyncError(null)
  }, [mailboxQuery.data])

  useEffect(() => {
    if (!standaloneDraftQuery.isSuccess) return
    const draft = standaloneDraftQuery.data
    if (draft) {
      setNewMail({
        recipients: draft.recipients.map(recipient => ({ address: recipient.address, name: recipient.name || recipientName(recipient.address, []) })),
        recipientQuery: '',
        cc: draft.cc?.map(recipient => recipient.address).join(', ') ?? '',
        bcc: draft.bcc?.map(recipient => recipient.address).join(', ') ?? '',
        subject: draft.subject,
        body: draft.body,
        html: draft.html ?? '',
        account: draft.accountId,
        attachments: draft.attachments?.map(mapApiAttachment) ?? [],
      })
      setNewMailCopiesOpen(Boolean(draft.cc?.length || draft.bcc?.length))
    } else {
      setNewMail(current => ({ ...current, account: mailboxQuery.data?.accounts[0]?.id ?? current.account }))
    }
    setNewMailDraftReady(true)
  }, [standaloneDraftQuery.data, standaloneDraftQuery.isSuccess])

  useEffect(() => {
    if (!conversationQuery.data) return
    const detail = mapApiConversation(conversationQuery.data, activeFolder)
    setConversations(items => items.some(item => item.id === detail.id)
      ? items.map(item => item.id === detail.id ? detail : item)
      : [detail, ...items])
    setActiveTopic(topic => resolveTopicSelection(detail.messages, topic, detail.draftThread))
    setRetainedUnreadMessages(current => {
      if (current.conversationId !== detail.id) return current
      const ids = new Set([...current.ids, ...unreadInboundMessageIDs(detail.messages)])
      return ids.size === current.ids.size ? current : { ...current, ids }
    })
  }, [conversationQuery.data])

  useEffect(() => {
    if (!mailboxQuery.data || mailboxQuery.data.offline) return
    const unsubscribe = mailApi.subscribe(event => {
      if (event.type === 'draft.updated' && Date.now() - lastLocalConversationDraftSave.current < 1_500) return
      if (event.type === 'draft.standalone_updated' && Date.now() - lastLocalStandaloneDraftSave.current < 1_500) return
      if (event.type === 'draft.standalone_updated') {
        void standaloneDraftQuery.refetch()
        return
      }
      if (liveRefreshTimer.current !== null) return
      liveRefreshTimer.current = window.setTimeout(() => {
        liveRefreshTimer.current = null
        void mailboxQuery.refetch()
        if (activeId) void conversationQuery.refetch()
        if (searchOpen && debouncedSearch) void searchResultsQuery.refetch()
      }, 150)
    })
    return () => {
      unsubscribe()
      if (liveRefreshTimer.current !== null) window.clearTimeout(liveRefreshTimer.current)
      liveRefreshTimer.current = null
    }
  }, [activeId, activeFolder, accountFilter, debouncedSearch, searchOpen, mailboxQuery.data?.offline, hasMailbox])

  useEffect(() => {
    const reconnect = () => void mailboxQuery.refetch()
    window.addEventListener('online', reconnect)
    return () => window.removeEventListener('online', reconnect)
  }, [])

  useEffect(() => {
    if (!mailboxQuery.data || mailboxQuery.data.offline) return
    void mailApi.flushDrafts()
      .then(count => {
        if (count === 0) return
        void mailboxQuery.refetch()
        if (activeId) void conversationQuery.refetch()
      })
      .catch(error => setSyncError(apiErrorMessage(error)))
  }, [mailboxQuery.data?.offline, hasMailbox])

  useEffect(() => {
    if (mailboxQuery.data?.offline) {
      setPushStatus('offline')
      return
    }
    if (mailboxQuery.isError) {
      setPushStatus('unavailable')
      return
    }
    if (pushConfigurationQuery.isError || pushConfigurationQuery.data?.enabled === false) {
      setPushStatus('unavailable')
      return
    }
    if (!pushConfigurationQuery.data?.publicKey) return
    if (!('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) {
      setPushStatus('unsupported')
      return
    }
    let active = true
    const applicationServerKey = decodeApplicationServerKey(pushConfigurationQuery.data.publicKey)
    void navigator.serviceWorker.ready
      .then(registration => registration.pushManager.getSubscription())
      .then(subscription => {
        if (!active) return
        setPushStatus(subscription && subscriptionUsesKey(subscription, applicationServerKey) ? 'enabled' : Notification.permission === 'denied' ? 'denied' : 'disabled')
      })
      .catch(() => { if (active) setPushStatus('unsupported') })
    return () => { active = false }
  }, [mailboxQuery.data?.offline, mailboxQuery.isError, pushConfigurationQuery.data, pushConfigurationQuery.isError])

  useEffect(() => {
    if (mailboxQuery.error instanceof MailApiError && mailboxQuery.error.status === 401) void mailApi.clearOfflineData().catch(() => undefined)
  }, [mailboxQuery.error])

  const activeConversation = conversations.find(item => item.id === (activeId || closedConversationIDRef.current)) ?? conversations[0] ?? emptyConversation
  const retainedUnreadIDs = retainedUnreadMessages.conversationId === activeConversation.id ? retainedUnreadMessages.ids : emptyMessageIDs
  const topics = useMemo(() => conversationTopics(activeConversation.messages), [activeConversation])
  const topicOptions = useMemo<TopicOption[]>(() => [
    { id: 'all', subject: 'All messages', count: activeConversation.messages.length, latest: activeConversation.messages.at(-1)?.date ?? '', kind: 'filter' },
    { id: 'unread', subject: 'Unread only', count: messagesForTopic(activeConversation.messages, 'unread', retainedUnreadIDs).length, latest: '', kind: 'filter' },
    { id: 'keep', subject: 'Kept for later only', count: messagesForTopic(activeConversation.messages, 'keep').length, latest: '', kind: 'filter' },
    ...topics.map(topic => {
      const messages = messagesForTopic(activeConversation.messages, topic.id)
      return { id: topic.id, subject: topic.subject, count: messages.length, latest: messages.at(-1)?.date ?? '', kind: 'topic' as const }
    }),
  ], [activeConversation.messages, retainedUnreadIDs, topics])
  const selectedTopic = topicOptions.some(topic => topic.id === activeTopic) ? activeTopic : 'all'
  const activeTopicLabel = topicOptions.find(topic => topic.id === selectedTopic)?.subject ?? 'All messages'
  const allFolderItems = useMemo(() => [...folderItems, ...customFolders.map(folder => ({ id: folder.id, label: folder.label, icon: folderIconMap[folder.iconId] }))], [customFolders])
  const recipientSuggestions = useMemo(() => {
    const query = newMail.recipientQuery.trim().toLowerCase()
    if (!query) return []
    return conversations.filter(conversation => !conversation.spam
      && !newMail.recipients.some(recipient => recipient.address.toLowerCase() === conversation.address.toLowerCase())
      && `${conversation.name} ${conversation.address}`.toLowerCase().includes(query)).slice(0, 5)
  }, [conversations, newMail.recipientQuery, newMail.recipients])
  const recipientQueryIsValid = /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(newMail.recipientQuery.trim())

  const searchMatches = useMemo(() => {
    const query = searchQuery.trim().toLowerCase()
    if (query && hasMailbox && !mailboxQuery.data?.offline) {
      return debouncedSearch.toLowerCase() === query ? (searchResultsQuery.data ?? []).map(item => mapApiConversation(item)) : []
    }
    return conversations.filter(item => !query || [item.name, item.address, item.preview,
      ...item.messages.flatMap(message => [message.topic, ...message.body])].join(' ').toLowerCase().includes(query))
  }, [searchQuery, debouncedSearch, hasMailbox, mailboxQuery.data?.offline, searchResultsQuery.data, conversations])

  const mailboxConversationIDs = useMemo(() => new Set(mailboxQuery.data?.conversations.map(item => item.id) ?? []), [mailboxQuery.data])
  const filteredConversations = useMemo(() => conversations
    .filter(conversation => hasMailbox
      ? mailboxConversationIDs.has(conversation.id) || (activeFolder === 'unread' && conversation.id === activeId)
      : accountFilter === 'all' || conversation.account === accountFilter)
    .filter(conversation => activeFolder === 'archive' ? conversation.archived : activeFolder === 'spam' ? conversation.spam : !conversation.archived && !conversation.spam)
    .filter(conversation => {
      if (activeFolder === 'all' || activeFolder === 'archive' || activeFolder === 'spam') return true
      if (activeFolder === 'unread') return unreadCount(conversation) > 0 || conversation.id === activeId
      return conversation.folders.includes(activeFolder)
    })
    .sort((left, right) => Number(Boolean(right.pinned)) - Number(Boolean(left.pinned))), [accountFilter, activeFolder, activeId, conversations, hasMailbox, mailboxConversationIDs])
  const folderIsLoading = mailboxQuery.isPlaceholderData && mailboxQuery.isFetching
  const rowMenuConversation = rowMenu ? filteredConversations.find(conversation => conversation.id === rowMenu.conversationId) : undefined

  const topicMessages = messagesForTopic(activeConversation.messages, selectedTopic, retainedUnreadIDs)
  const normalizedConversationSearch = conversationSearch.trim().toLowerCase()
  const visibleMessages = conversationSearchOpen
    ? activeConversation.messages.filter(message => messageMatchesSearch(message, normalizedConversationSearch))
    : topicMessages
  const unreadVisibleMessageIDs = unreadInboundMessageIDs(visibleMessages)
  const unreadVisibleMessageKey = unreadVisibleMessageIDs.join('\u0000')
  const latestMessageID = visibleMessages.at(-1)?.id

  const updateJumpToLatest = () => {
    const history = messageHistoryRef.current
    const latest = latestMessageID ? document.getElementById(`message-${latestMessageID}`) : null
    if (!history || !latest || !history.contains(latest)) {
      setShowJumpToLatest(false)
      return
    }
    setShowJumpToLatest(latest.getBoundingClientRect().top > history.getBoundingClientRect().bottom - 24)
  }

  const scrollToLatest = () => {
    const history = messageHistoryRef.current
    const latest = latestMessageID ? document.getElementById(`message-${latestMessageID}`) : null
    if (!history || !latest || !history.contains(latest)) return
    animateScroll(history, history.scrollTop + latest.getBoundingClientRect().top - history.getBoundingClientRect().top - 20)
  }

  useEffect(() => {
    if (!activeId || conversationQuery.data?.id !== activeId || scrolledConversationRef.current === activeId || visibleMessages.length === 0) return
    const frame = window.requestAnimationFrame(() => {
      const history = messageHistoryRef.current
      const latest = latestMessageID ? document.getElementById(`message-${latestMessageID}`) : null
      if (!history || !latest || !history.contains(latest)) return
      history.scrollTop += latest.getBoundingClientRect().top - history.getBoundingClientRect().top - 20
      setShowJumpToLatest(false)
      scrolledConversationRef.current = activeId
    })
    return () => window.cancelAnimationFrame(frame)
  }, [activeId, conversationQuery.data?.id, latestMessageID, visibleMessages.length])

  useEffect(() => {
    const frame = window.requestAnimationFrame(updateJumpToLatest)
    return () => window.cancelAnimationFrame(frame)
  }, [activeId, latestMessageID])

  useEffect(() => {
    setReplyTargetId(topicMessages.at(-1)?.id ?? null)
  }, [activeId, activeConversation.messages.at(-1)?.id])

  const activeReplyTarget = replyTargetId ? activeConversation.messages.find(message => message.id === replyTargetId) : undefined
  const selectTopic = (topicId: string) => {
    setActiveTopic(topicId)
    const retainUnread = topicId === 'unread'
    const retained = retainUnread ? new Set(unreadInboundMessageIDs(activeConversation.messages)) : emptyMessageIDs
    setRetainedUnreadMessages({ conversationId: retainUnread ? activeConversation.id : '', ids: retained })
    const messages = messagesForTopic(activeConversation.messages, topicId, retained)
    setReplyTargetId(messages.at(-1)?.id ?? null)
  }
  const replySubject = activeReplyTarget?.topic ?? ''
  const conversationAddresses = uniqueExternalAddresses(splitAddresses(activeConversation.address), accounts)
  const replyAddresses = uniqueExternalAddresses(activeReplyTarget?.sender === 'them'
    ? [activeReplyTarget.address]
    : activeReplyTarget?.recipients?.length ? activeReplyTarget.recipients : conversationAddresses, accounts)
  const replyAllAddresses = uniqueExternalAddresses([
    activeReplyTarget?.address ?? '',
    ...(activeReplyTarget?.recipients ?? []),
    ...(activeReplyTarget?.cc ?? []),
    ...conversationAddresses,
  ], accounts)
  const composerRecipients = recipientsFromAddresses(composeMode === 'reply-all' ? replyAllAddresses : replyAddresses, conversations)
  const composerDraftRecipients = newTopic ? recipientsFromAddresses(conversationAddresses, conversations) : composerRecipients
  const composerCC = recipientsFromAddresses(splitAddresses(composerCc), conversations)
  const composerBCC = recipientsFromAddresses(splitAddresses(composerBcc), conversations)
  const composerRecipientKey = composerDraftRecipients.map(recipient => recipient.address).join(',')
  const composerCCKey = composerCC.map(recipient => recipient.address).join(',')
  const composerBCCKey = composerBCC.map(recipient => recipient.address).join(',')
  const composerAttachmentKey = composerAttachments.map(attachment => attachment.id).filter(Boolean).join(',')
  const storedAttachmentKey = (activeConversation.draftAttachments ?? []).map(attachment => attachment.id).filter(Boolean).join(',')
  const composerEnvelopeError = !validAddressField(composerCc) || !validAddressField(composerBcc)
    ? 'Enter complete email addresses separated by commas.'
    : hasDuplicateEnvelopeAddress(composerDraftRecipients, composerCC, composerBCC) ? 'Each recipient can occur only once.' : ''
  const newMailCC = recipientsFromAddresses(splitAddresses(newMail.cc), conversations)
  const newMailBCC = recipientsFromAddresses(splitAddresses(newMail.bcc), conversations)
  const newMailEnvelopeError = !validAddressField(newMail.cc) || !validAddressField(newMail.bcc)
    ? 'Enter complete email addresses separated by commas.'
    : hasDuplicateEnvelopeAddress(newMail.recipients, newMailCC, newMailBCC) ? 'Each recipient can occur only once.' : ''

  const attachments = activeConversation.messages.flatMap(message => (message.attachments ?? []).map(attachment => ({ ...attachment, message })))
  const filteredAttachments = attachments.filter(attachment => fileFilter === 'images' ? attachment.type === 'image' : attachment.type !== 'image')
  const sharedLinks = activeConversation.messages.flatMap(linksFromMessage)

  const selectConversation = (id: string, searchResult?: Conversation) => {
    const conversation = searchResult ?? filteredConversations.find(item => item.id === id) ?? conversations.find(item => item.id === id)
    if (!conversation) return
    setConversations(items => items.some(item => item.id === id) ? items : [conversation, ...items])
    closedConversationIDRef.current = ''
    activeIdRef.current = id
    composerConversationRef.current = id
    setActiveId(id)
    const unreadView = activeFolder === 'unread' && !searchResult
    setActiveTopic(unreadView ? 'unread' : conversation.draftThread ? `thread:${conversation.draftThread}` : 'all')
    setRetainedUnreadMessages({ conversationId: unreadView ? id : '', ids: new Set(unreadView ? unreadInboundMessageIDs(conversation.messages) : []) })
    setReplyTargetId(conversation.messages.at(-1)?.id ?? null)
    setComposerText(conversation.draft ?? '')
    setComposerHTML(conversation.draftHTML ?? '')
    setComposerAttachments(conversation.draftAttachments ?? [])
    setComposerInsertImage(null)
    setComposerAccount(conversation.draftAccount ?? conversation.account)
    const isNewTopicDraft = Boolean(conversation.draftAccount && !conversation.draftThread)
    setNewTopic(isNewTopicDraft)
    setNewSubject(isNewTopicDraft ? conversation.draftSubject ?? '' : '')
    setComposeMode((conversation.draftRecipients?.length ?? 0) > 1 ? 'reply-all' : 'reply')
    setComposerCc(conversation.draftCc?.join(', ') ?? '')
    setComposerBcc(conversation.draftBcc?.join(', ') ?? '')
    setShowCopies(Boolean(conversation.draftCc?.length || conversation.draftBcc?.length))
    setFilesOpen(false)
    setFileFilter('files')
    setComposerDetailsOpen(isNewTopicDraft || Boolean(conversation.draftCc?.length || conversation.draftBcc?.length))
    setFormattingOpen(false)
    setConversationMenuOpen(false)
    setConversationSearchOpen(false)
    setConversationSearch('')
    setRowMenu(null)
    setMobilePane('conversation')
  }

  const openSourceMessage = (messageId: string) => {
    setActiveTopic('all')
    setRetainedUnreadMessages({ conversationId: '', ids: new Set() })
    setFilesOpen(false)
    setConversationSearchOpen(false)
    setHighlightedMessageId(messageId)
    if (messageHighlightTimer.current !== null) window.clearTimeout(messageHighlightTimer.current)
    messageHighlightTimer.current = window.setTimeout(() => setHighlightedMessageId(null), 1500)
    window.requestAnimationFrame(() => window.requestAnimationFrame(() => {
      const message = document.getElementById(`message-${messageId}`)
      const history = messageHistoryRef.current
      if (message && history?.contains(message)) animateScroll(history,
        history.scrollTop + message.getBoundingClientRect().top - history.getBoundingClientRect().top - (history.clientHeight - message.clientHeight) / 2)
      message?.focus({ preventScroll: true })
    }))
  }

  const runServerMutation = (operation: () => Promise<unknown>) => {
    if (!mailboxQuery.data || mailboxQuery.data.offline) return
    void operation()
      .then(() => setSyncError(null))
      .catch(error => {
        setSyncError(apiErrorMessage(error))
        void mailboxQuery.refetch()
      })
  }

  const updateConversation = (id: string, change: Partial<Conversation>) => {
    const patch = {
      ...(change.pinned !== undefined ? { pinned: change.pinned } : {}),
      ...(change.muted !== undefined ? { muted: change.muted } : {}),
      ...(change.archived !== undefined ? { archived: change.archived } : {}),
      ...(change.spam !== undefined ? { spam: change.spam } : {}),
      ...(change.folders !== undefined ? { folderIds: change.folders } : {}),
    }
    if (Object.keys(patch).length > 0 && mailboxQuery.data?.offline) {
      setSyncError('This action needs a connection. Offline drafts remain available.')
      return
    }
    setConversations(items => {
      if (items.some(item => item.id === id)) return items.map(item => item.id === id ? { ...item, ...change } : item)
      const visible = filteredConversations.find(item => item.id === id)
      return visible ? [{ ...visible, ...change }, ...items] : items
    })
    if (Object.keys(patch).length > 0) runServerMutation(() => mailApi.patchConversation(id, patch))
  }

  const togglePinned = (id: string) => {
    if (mailboxQuery.data?.offline) {
      setSyncError('Pin changes need a connection. Offline drafts remain available.')
      return
    }
    const conversation = filteredConversations.find(item => item.id === id) ?? conversations.find(item => item.id === id)
    if (!conversation) return
    const pinFolder = activeFolder === 'everything' ? 'all' : activeFolder
    const pinnedFolders = (conversation.pinnedFolders ?? []).filter(folder => folder !== pinFolder)
    if (!conversation.pinned) pinnedFolders.push(pinFolder)
    setConversations(items => {
      const updated = { ...conversation, pinned: !conversation.pinned, pinnedFolders }
      return items.some(item => item.id === id)
        ? items.map(item => item.id === id ? updated : item)
        : [updated, ...items]
    })
    runServerMutation(() => mailApi.patchConversation(id, { pinned: !conversation.pinned, pinFolderId: pinFolder }))
  }

  const toggleRowMenu = (conversationId: string, button: HTMLButtonElement) => {
    if (rowMenu?.conversationId === conversationId) {
      setRowMenu(null)
      return
    }
    const bounds = button.getBoundingClientRect()
    setRowMenu({
      conversationId,
      left: Math.max(8, Math.min(bounds.right - 170, window.innerWidth - 178)),
      top: Math.max(8, Math.min(bounds.bottom + 4, window.innerHeight - 224)),
    })
  }

  const chooseFolder = (folder: FolderId) => {
    searchSelectedID.current = ''
    setActiveFolder(folder)
    setSidebarOpen(false)
    setRowMenu(null)
    setListMenuOpen(false)
    setSelectionMode(false)
    setSelectedConversationIDs(new Set())
    setMobilePane('list')
    if (folder === 'unread' && activeIdRef.current) {
      const conversation = conversations.find(item => item.id === activeIdRef.current)
      setActiveTopic('unread')
      setRetainedUnreadMessages({ conversationId: activeIdRef.current, ids: new Set(unreadInboundMessageIDs(conversation?.messages ?? [])) })
    } else {
      setRetainedUnreadMessages({ conversationId: '', ids: new Set() })
    }
  }

  const toggleConversationSelection = (id: string) => setSelectedConversationIDs(current => {
    const next = new Set(current)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    return next
  })

  const toggleSelectAll = () => setSelectedConversationIDs(current => current.size === filteredConversations.length
    ? new Set()
    : new Set(filteredConversations.map(conversation => conversation.id)))

  const setSelectedReadState = async (state: 'read' | 'unread') => {
    const ids = [...selectedConversationIDs]
    if (ids.length === 0 || bulkAction) return
    if (mailboxQuery.data?.offline) {
      setSyncError('Read status changes need a connection. The messages remain unchanged.')
      return
    }
    setBulkAction(state)
    try {
      await mailApi.setConversationReadStates(ids, state)
      const selected = new Set(ids)
      setConversations(items => items.map(conversation => selected.has(conversation.id)
        ? {
            ...conversation,
            ...(state === 'read' ? { unreadTotal: 0 } : {}),
            messages: conversation.messages.map(message => message.sender === 'them' ? { ...message, readState: state } : message),
          }
        : conversation))
      setSelectedConversationIDs(new Set())
      setSelectionMode(false)
      setSyncError(null)
      await mailboxQuery.refetch()
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setBulkAction(null)
    }
  }

  const markConversationRead = async (id: string) => {
    setRowMenu(null)
    if (bulkAction) return
    if (mailboxQuery.data?.offline) {
      setSyncError('Read status changes need a connection. The messages remain unchanged.')
      return
    }
    setBulkAction('read')
    try {
      await mailApi.setConversationReadStates([id], 'read')
      setConversations(items => items.map(conversation => conversation.id === id
        ? { ...conversation, unreadTotal: 0, messages: conversation.messages.map(message => message.sender === 'them' ? { ...message, readState: 'read' } : message) }
        : conversation))
      setSyncError(null)
      await mailboxQuery.refetch()
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setBulkAction(null)
    }
  }

  const markFolderRead = async () => {
    if (bulkAction) return
    if (mailboxQuery.data?.offline) {
      setSyncError('Marking a folder as read needs a connection. The messages remain unchanged.')
      return
    }
    setBulkAction('folder-read')
    try {
      await mailApi.setFolderRead(activeFolder, accountFilter)
      const visible = new Set(filteredConversations.map(conversation => conversation.id))
      setConversations(items => items.map(conversation => visible.has(conversation.id)
        ? { ...conversation, unreadTotal: 0, messages: conversation.messages.map(message => message.sender === 'them' ? { ...message, readState: 'read' } : message) }
        : conversation))
      setSyncError(null)
      await mailboxQuery.refetch()
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setBulkAction(null)
    }
  }

  const requestMarkFolderRead = () => setConfirmation({
    title: `Mark all of ${activeFolderName} as read?`,
    message: 'Every unread message in this folder will be marked as read, including messages that are not loaded yet. The previous unread selection cannot be restored.',
    confirmLabel: 'Mark all as read',
    action: markFolderRead,
  })

  const trashConversations = async (ids: string[]) => {
    if (ids.length === 0 || bulkAction) return
    if (mailboxQuery.data?.offline) {
      setSyncError('Moving messages to Trash needs a connection. Nothing was deleted.')
      return
    }
    setBulkAction('trash')
    try {
      await mailApi.trashConversations(ids)
      const selected = new Set(ids)
      setConversations(items => items.filter(conversation => !selected.has(conversation.id)))
      setSelectedConversationIDs(new Set())
      setSelectionMode(false)
      if (selected.has(activeIdRef.current)) {
        closedConversationIDRef.current = activeIdRef.current
        activeIdRef.current = ''
        setActiveId('')
        setMobilePane('list')
      }
      setSyncError(null)
      await mailboxQuery.refetch()
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setBulkAction(null)
    }
  }

  const requestTrashConversations = (ids: string[]) => setConfirmation({
    title: `Move ${ids.length === 1 ? 'this conversation' : `${ids.length} conversations`} to Trash?`,
    message: "Every message in the selected conversations will move to the account provider's Trash folder. You can restore them from Trash there.",
    confirmLabel: 'Move to Trash',
    action: () => trashConversations(ids),
  })

  const loadOlderMessages = async () => {
    const history = messageHistoryRef.current
    const previousHeight = history?.scrollHeight ?? 0
    const previousTop = history?.scrollTop ?? 0
    await conversationQuery.fetchNextPage()
    window.requestAnimationFrame(() => window.requestAnimationFrame(() => {
      if (history) history.scrollTop = previousTop + history.scrollHeight - previousHeight
    }))
  }

  const handleConversationListScroll = (event: React.UIEvent<HTMLDivElement>) => {
    setRowMenu(null)
    const list = event.currentTarget
    if (mailboxQuery.isPlaceholderData || !mailboxQuery.hasNextPage || mailboxQuery.isFetchingNextPage) return
    if (list.scrollHeight - list.scrollTop - list.clientHeight < 180) void mailboxQuery.fetchNextPage()
  }

  const handleMessageHistoryScroll = (event: React.UIEvent<HTMLDivElement>) => {
    updateJumpToLatest()
    if (!conversationQuery.hasNextPage || conversationQuery.isFetchingNextPage || mailboxQuery.data?.offline) return
    if (event.currentTarget.scrollTop < 140) void loadOlderMessages()
  }

  const folderCount = (folder: FolderId) => {
    const serverCount = mailboxQuery.data?.folders.find(item => item.id === folder)?.unreadCount
    if (serverCount !== undefined) return serverCount
    return conversations.filter(conversation => {
      if (conversation.archived || conversation.spam) return false
      if (accountFilter !== 'all' && conversation.account !== accountFilter) return false
      if (folder === 'all') return true
      if (folder === 'unread') return unreadCount(conversation) > 0
      return conversation.folders.includes(folder) && unreadCount(conversation) > 0
    }).reduce((sum, conversation) => sum + unreadCount(conversation), 0)
  }

  const changeDraft = (text: string, html: string) => {
    setComposerText(text)
    setComposerHTML(html)
    updateConversation(activeConversation.id, { draft: text.trim() || undefined, draftHTML: html || undefined })
  }

  const uploadSelectedFiles = async (target: 'composer' | 'new-mail', fileList: FileList | null, inline = false) => {
    const files = Array.from(fileList ?? [])
    if (files.length === 0 || composerUploading || newMailUploading) return
    const input = target === 'composer'
      ? inline ? composerImageInput.current : composerFileInput.current
      : inline ? newMailImageInput.current : newMailFileInput.current
    const resetInput = () => { if (input) input.value = '' }
    if (mailboxQuery.data?.offline) {
      setSyncError('Attachments need a connection. The draft text remains available offline.')
      resetInput()
      return
    }
    const existing = target === 'composer' ? composerAttachments : newMail.attachments
    const totalBytes = existing.reduce((sum, attachment) => sum + (attachment.bytes ?? 0), 0)
      + files.reduce((sum, file) => sum + file.size, 0)
    if (files.some(file => file.size === 0)) {
      setSyncError('Select a non-empty file.')
      resetInput()
      return
    }
    if (inline && files.some(file => !file.type.startsWith('image/'))) {
      setSyncError('Select an image to insert in the message.')
      resetInput()
      return
    }
    if (existing.length + files.length > maxAttachmentCount) {
      setSyncError(`One email can contain up to ${maxAttachmentCount} files.`)
      resetInput()
      return
    }
    if (totalBytes > maxAttachmentBytes) {
      setSyncError('Attachments can use up to 18 MiB in one email.')
      resetInput()
      return
    }
    target === 'composer' ? setComposerUploading(true) : setNewMailUploading(true)
    setSyncError(null)
    const targetConversationID = activeConversation.id
    try {
      let nextComposerAttachments = existing
      for (const file of files) {
        const attachment = mapApiAttachment(await mailApi.uploadAttachment(file, inline))
        if (target === 'composer') {
          nextComposerAttachments = [...nextComposerAttachments, attachment]
          if (activeIdRef.current === targetConversationID) setComposerAttachments(nextComposerAttachments)
          updateConversation(targetConversationID, { draftAttachments: nextComposerAttachments })
          if (inline && activeIdRef.current === targetConversationID) setComposerInsertImage(attachment)
        } else {
          setNewMail(draft => ({ ...draft, attachments: [...draft.attachments, attachment] }))
          if (inline) setNewMailInsertImage(attachment)
        }
      }
      if (target === 'composer' && activeIdRef.current !== targetConversationID && hasMailbox) {
        const subject = newTopic ? newSubject.trim() : replySubject
        lastLocalConversationDraftSave.current = Date.now()
        await mailApi.saveDraft(targetConversationID, {
          accountId: composerAccount, threadId: newTopic ? undefined : activeReplyTarget?.threadId, recipients: composerDraftRecipients, cc: composerCC, bcc: composerBCC,
          subject, body: composerText, html: composerHTML,
          attachmentIds: nextComposerAttachments.flatMap(attachment => attachment.id ? [attachment.id] : []),
        }, Boolean(mailboxQuery.data?.offline))
      }
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      target === 'composer' ? setComposerUploading(false) : setNewMailUploading(false)
      resetInput()
    }
  }

  const removeComposerAttachment = (id: string | undefined) => {
    const removed = composerAttachments.find(attachment => attachment.id === id)
    const attachments = composerAttachments.filter(attachment => attachment.id !== id)
    setComposerAttachments(attachments)
    if (removed?.inline) changeDraft(composerText, removeInlineImage(composerHTML, removed.contentId))
  }

  const removeNewMailAttachment = (id: string | undefined) => setNewMail(draft => {
    const removed = draft.attachments.find(attachment => attachment.id === id)
    return {
      ...draft,
      html: removed?.inline ? removeInlineImage(draft.html, removed.contentId) : draft.html,
      attachments: draft.attachments.filter(attachment => attachment.id !== id),
    }
  })

  useEffect(() => {
    if (!mailboxQuery.data || (!newTopic && !activeReplyTarget) || (!composerText.trim() && composerAttachments.length === 0 && !activeConversation.draft && storedAttachmentKey === '') || composerDraftRecipients.length === 0 || composerEnvelopeError) return
    const subject = newTopic ? newSubject.trim() : replySubject
    const conversationId = activeConversation.id
    const attachments = composerAttachments
    const timer = window.setTimeout(() => {
      draftSaveChain.current = draftSaveChain.current.then(async () => {
        try {
          lastLocalConversationDraftSave.current = Date.now()
          await mailApi.saveDraft(conversationId, {
            accountId: composerAccount,
            threadId: newTopic ? undefined : activeReplyTarget?.threadId,
            recipients: composerDraftRecipients,
            cc: composerCC,
            bcc: composerBCC,
            subject,
            body: composerText,
            html: composerHTML,
            attachmentIds: attachments.flatMap(attachment => attachment.id ? [attachment.id] : []),
          }, Boolean(mailboxQuery.data?.offline))
          updateConversation(conversationId, {
            draftAttachments: attachments,
            draftAccount: composerAccount,
            draftRecipients: composerDraftRecipients.map(recipient => recipient.address),
            draftCc: composerCC.map(recipient => recipient.address),
            draftBcc: composerBCC.map(recipient => recipient.address),
            draftSubject: subject,
            draftThread: newTopic ? undefined : activeReplyTarget?.threadId,
          })
        } catch (error) {
          setSyncError(apiErrorMessage(error))
        }
      })
    }, 700)
    return () => window.clearTimeout(timer)
  }, [activeConversation.draft, activeConversation.id, activeReplyTarget?.threadId, activeTopic, composerAccount, composerAttachmentKey, composerAttachments, composerBCCKey, composerCCKey, composerEnvelopeError, composerHTML, composerRecipientKey, composerText, mailboxQuery.data?.offline, hasMailbox, newSubject, newTopic, storedAttachmentKey, replySubject])

  const newMailRecipientKey = newMail.recipients.map(recipient => recipient.address).join(',')
  const newMailAttachmentKey = newMail.attachments.map(attachment => attachment.id).filter(Boolean).join(',')
  const hasNewMailDraft = Boolean(newMail.recipients.length || newMail.recipientQuery.trim() || newMail.cc.trim() || newMail.bcc.trim() ||
    newMail.subject.trim() || newMail.body.trim() || newMail.attachments.length)

  useEffect(() => {
    if (!newMailDraftReady || !mailboxQuery.data || !newMail.account || newMailEnvelopeError) return
    const draft = {
      accountId: newMail.account,
      recipients: newMail.recipients,
      cc: newMailCC,
      bcc: newMailBCC,
      subject: newMail.subject,
      body: newMail.body,
      html: newMail.html,
      attachmentIds: newMail.attachments.flatMap(attachment => attachment.id ? [attachment.id] : []),
    }
    const attachmentMetadata = newMail.attachments.flatMap(attachment => {
      const value = toApiAttachment(attachment)
      return value ? [value] : []
    })
    const timer = window.setTimeout(() => {
      newMailDraftSaveChain.current = newMailDraftSaveChain.current.then(async () => {
        try {
          lastLocalStandaloneDraftSave.current = Date.now()
          await mailApi.saveStandaloneDraft(draft, attachmentMetadata, Boolean(mailboxQuery.data?.offline))
        } catch (error) {
          setSyncError(apiErrorMessage(error))
        }
      })
    }, 700)
    return () => window.clearTimeout(timer)
  }, [mailboxQuery.data?.offline, hasMailbox, newMail.account, newMail.body, newMail.html, newMail.subject, newMail.cc, newMail.bcc, newMailAttachmentKey, newMailDraftReady, newMailEnvelopeError, newMailRecipientKey])

  const openNewMail = () => {
    setNewMail(draft => ({ ...draft, account: accounts.some(account => account.id === draft.account) ? draft.account : accounts[0]?.id ?? '' }))
    setNewMailInsertImage(null)
    setRecipientMenuOpen(false)
    setNewMailOpen(true)
  }

  const selectNewRecipient = (conversation: Conversation) => {
    const selectedAddresses = splitAddresses(conversation.address).filter(address => emailPattern.test(address))
    const selectedRecipients = selectedAddresses.map(address => ({ address, name: selectedAddresses.length === 1 ? conversation.name : recipientName(address, conversations) }))
    setNewMail(draft => ({
      ...draft,
      recipients: [...draft.recipients, ...selectedRecipients.filter(selected => !draft.recipients.some(recipient => recipient.address.toLowerCase() === selected.address))],
      recipientQuery: '',
      account: draft.recipients.length === 0 ? conversation.account : draft.account,
    }))
    setRecipientMenuOpen(false)
  }

  const addTypedRecipient = () => {
    if (!recipientQueryIsValid) return
    const address = newMail.recipientQuery.trim().toLowerCase()
    const existing = conversations.find(conversation => conversation.address.toLowerCase() === address)
    const fallbackName = address.split('@')[0].split(/[._-]/).filter(Boolean).map(part => part[0].toUpperCase() + part.slice(1)).join(' ')
    setNewMail(draft => ({
      ...draft,
      recipients: draft.recipients.some(recipient => recipient.address.toLowerCase() === address)
        ? draft.recipients
        : [...draft.recipients, { address, name: existing?.name ?? fallbackName }],
      recipientQuery: '',
    }))
    setRecipientMenuOpen(false)
  }

  const removeRecipient = (address: string) => setNewMail(draft => ({ ...draft, recipients: draft.recipients.filter(recipient => recipient.address !== address) }))

  const startReply = (message: MailMessage, mode: ReplyPreference = defaultReplyAction) => {
    setActiveTopic(messageTopicID(message))
    setReplyTargetId(message.id)
    setNewTopic(false)
    setComposeMode(mode)
    setComposerDetailsOpen(mode === 'reply-all')
    setMetadataId(null)
    window.requestAnimationFrame(() => document.querySelector<HTMLTextAreaElement>('.composer textarea')?.focus())
  }

  const translationKey = (messageId: string, target: string) => `${messageId}\u0000${target}`

  const changeTranslationTarget = (target: string) => {
    setTranslationTarget(target)
    setVisibleTranslationTargets({})
  }

  const translateMessage = (message: MailMessage) => {
    if (!message.html && !message.body.some(line => line.trim())) return
    const key = translationKey(message.id, translationTarget)
    if (visibleTranslationTargets[message.id]) {
      setVisibleTranslationTargets(current => { const next = { ...current }; delete next[message.id]; return next })
      return
    }
    if (messageTranslations[key]?.status === 'translated') {
      setVisibleTranslationTargets(current => ({ ...current, [message.id]: translationTarget }))
      return
    }
    if (!browserTranslationAvailable()) {
      setSyncError('Translation is not available in this browser.')
      return
    }
    setMessageTranslations(current => ({ ...current, [key]: { status: 'loading' } }))
    void translateMessageInBrowser(message, translationTarget)
      .then(result => {
        setMessageTranslations(current => ({ ...current, [key]: { status: 'translated', body: result.body, html: result.html } }))
        setVisibleTranslationTargets(current => ({ ...current, [message.id]: translationTarget }))
      })
      .catch(error => {
        setMessageTranslations(current => { const next = { ...current }; delete next[key]; return next })
        setSyncError(translationErrorMessage(error))
      })
  }

  const forwardMessage = (message: MailMessage) => {
    const subject = /^fwd:/i.test(message.topic) ? message.topic : `Fwd: ${message.topic}`
    const body = [
      '',
      '---------- Forwarded message ----------',
      `From: ${message.author} <${message.address}>`,
      `Date: ${message.date} at ${message.time}`,
      `Subject: ${message.topic}`,
      '',
      ...message.body,
    ].join('\n')
    const html = `<br><hr><p><strong>Forwarded message</strong><br>From: ${escapeEditorText(`${message.author} <${message.address}>`)}<br>Date: ${escapeEditorText(`${message.date} at ${message.time}`)}<br>Subject: ${escapeEditorText(message.topic)}</p>${message.html || escapeEditorText(message.body.join('\n'))}`
    setNewMail({ ...emptyNewMail, subject, body, html, account: composerAccount })
    setNewMailInsertImage(null)
    setNewMailCopiesOpen(false)
    setRecipientMenuOpen(false)
    setMetadataId(null)
    setNewMailOpen(true)
  }

  const openNewFolder = () => {
    setEditingFolderId(null)
    setFolderDraft({ name: '', iconId: 'folder', addCurrent: Boolean(activeConversation.id), rules: [] })
    setNewFolderOpen(true)
  }

  const openFolderEditor = (folderId: FolderId) => {
    if (fixedFolderIds.has(folderId)) return
    const stored = mailboxQuery.data?.folders.find(folder => folder.id === folderId)
    const shown = allFolderItems.find(folder => folder.id === folderId)
    if (!stored && !shown) return
    const storedIcon = stored?.system ? folderId : stored?.icon ?? customFolders.find(folder => folder.id === folderId)?.iconId ?? folderId
    setEditingFolderId(folderId)
    setFolderDraft({
      name: stored?.name ?? shown?.label ?? '',
      iconId: Object.prototype.hasOwnProperty.call(folderIconMap, storedIcon) ? storedIcon as FolderIconId : 'folder',
      addCurrent: false,
      rules: (stored?.rules ?? []).map((rule, index) => ({ ...rule, id: `saved-${index}` })),
    })
    setFolderManagerMode(null)
    setNewFolderOpen(true)
  }

  const openFolderManager = (mode: 'conversation' | 'settings' = 'conversation') => {
    if (mode === 'conversation') setFolderSelection([...activeConversation.folders])
    setFolderManagerMode(mode)
    setConversationMenuOpen(false)
  }

  const saveConversationFolders = () => {
    if (mailboxQuery.data?.offline) {
      setSyncError('Folder changes need a connection. Offline drafts remain available.')
      return
    }
    updateConversation(activeConversation.id, { folders: folderSelection })
    setFolderManagerMode(null)
  }

  const saveFolder = async (event: FormEvent) => {
    event.preventDefault()
    if (!folderDraft.name.trim()) return
    if (mailboxQuery.data?.offline) {
      setSyncError(`${editingFolderId ? 'Editing' : 'Creating'} a folder needs a connection.`)
      return
    }
    const rules = folderDraft.rules
      .filter(rule => rule.value.trim())
      .map(({ field, value, exclude }) => ({ field, value: value.trim(), exclude }))
    if (editingFolderId) {
      try {
        const folder = hasMailbox
          ? await mailApi.updateFolder(editingFolderId, folderDraft.name.trim(), folderDraft.iconId, rules)
          : { id: editingFolderId, name: folderDraft.name.trim(), icon: folderDraft.iconId, system: false }
        if (!folder.system) {
          setCustomFolders(items => items.map(item => item.id === editingFolderId
            ? { ...item, label: folder.name, iconId: Object.prototype.hasOwnProperty.call(folderIconMap, folder.icon) ? folder.icon as FolderIconId : 'folder' }
            : item))
        }
        setNewFolderOpen(false)
        setEditingFolderId(null)
        if (hasMailbox) void mailboxQuery.refetch()
      } catch (error) {
        setSyncError(apiErrorMessage(error))
      }
      return
    }
    let id = `custom-${Date.now()}` as FolderId
    if (hasMailbox) {
      try {
        const folder = await mailApi.createFolder(folderDraft.name.trim(), folderDraft.iconId, rules)
        id = folder.id
      } catch (error) {
        setSyncError(apiErrorMessage(error))
        return
      }
    }
    setCustomFolders(items => items.some(item => item.id === id) ? items : [...items, { id, label: folderDraft.name.trim(), iconId: folderDraft.iconId }])
    if (folderDraft.addCurrent && activeConversation.id) {
      const folderIds = Array.from(new Set([...activeConversation.folders, id]))
      setConversations(items => items.map(item => item.id === activeConversation.id ? { ...item, folders: folderIds } : item))
      if (hasMailbox) {
        try {
          await mailApi.patchConversation(activeConversation.id, { folderIds })
        } catch (error) {
          setSyncError(apiErrorMessage(error))
        }
      }
    }
    setActiveFolder(id)
    setMobilePane('list')
    setNewFolderOpen(false)
    if (hasMailbox) void mailboxQuery.refetch()
  }

  const requestNewMail = (event: FormEvent) => {
    event.preventDefault()
    if (newMailUploading || newMail.recipients.length === 0 || newMail.recipientQuery.trim() || newMailEnvelopeError || !newMail.subject.trim() || !newMail.body.trim() || pendingSend) return
    const address = newMail.recipients.map(recipient => recipient.address).join(', ')
    const existing = newMail.recipients.length === 1 ? conversations.find(conversation => conversation.address.toLowerCase() === address.toLowerCase()) : undefined
    const name = existing?.name ?? newMail.recipients.map(recipient => recipient.name).join(', ')
    const conversationId = existing?.id ?? `contact-${Date.now()}`
    const template: Conversation = existing ?? {
      id: conversationId,
      name,
      address,
      initials: name.split(/\s+/).map(part => part[0]).join('').slice(0, 2).toUpperCase(),
      color: '#655f56',
      preview: '',
      time: 'Now',
      account: newMail.account,
      folders: ['people'],
      messages: [],
    }
    const message: MailMessage = {
      id: `local-${Date.now()}`,
      sender: 'you',
      author: 'You',
      address: accounts.find(account => account.id === newMail.account)?.address ?? '',
      topic: newMail.subject.trim(),
      date: 'Today',
      time: new Intl.DateTimeFormat('en', { hour: '2-digit', minute: '2-digit', hour12: false }).format(new Date()),
      body: newMail.body.trim().split('\n').filter(Boolean),
      html: newMail.html,
      attachments: newMail.attachments,
      delivery: 'waiting',
    }
    setSendReview({ submissionId: crypto.randomUUID(), source: 'new-mail', conversationId, accountId: newMail.account, conversationTemplate: existing ? undefined : template, message, draft: newMail.body, wasNewTopic: true, subjectDraft: newMail.subject, previousTopic: 'all', recipients: newMail.recipients, cc: newMailCC, bcc: newMailBCC, attachments: newMail.attachments })
    setNewMailOpen(false)
  }

  const requestSend = (event: FormEvent) => {
    event.preventDefault()
    const recipients = newTopic ? recipientsFromAddresses(conversationAddresses, conversations) : composerRecipients
    if (composerUploading || pendingSend || (!newTopic && !activeReplyTarget) || (hasMailbox && !conversationQuery.data) || recipients.length === 0 || composerEnvelopeError || !composerText.trim() || (newTopic && !newSubject.trim())) return
    const topic = newTopic ? newSubject.trim() : replySubject || 'No subject'
    const newMessage: MailMessage = {
      id: `local-${Date.now()}`,
      sender: 'you',
      author: 'You',
      address: accounts.find(account => account.id === composerAccount)?.address ?? '',
      topic,
      date: 'Today',
      time: new Intl.DateTimeFormat('en', { hour: '2-digit', minute: '2-digit', hour12: false }).format(new Date()),
      body: composerText.trim().split('\n').filter(Boolean),
      html: composerHTML,
      attachments: composerAttachments,
      delivery: 'waiting',
    }
    setSendReview({
      submissionId: crypto.randomUUID(), source: 'composer', conversationId: activeConversation.id, accountId: composerAccount, message: newMessage,
      draft: composerText, wasNewTopic: newTopic, subjectDraft: newSubject, previousTopic: activeTopic,
      recipients, cc: composerCC, bcc: composerBCC,
      threadId: newTopic ? undefined : activeReplyTarget?.threadId,
      replyToMessageId: newTopic ? undefined : activeReplyTarget?.providerId ?? activeReplyTarget?.id,
      replyMode: composeMode,
      attachments: composerAttachments,
    })
  }

  const confirmSend = async () => {
    if (!sendReview || sendSubmitting) return
    if (mailboxQuery.data?.offline) {
      setSyncError('Sending needs a connection. The message remains in the review.')
      return
    }
    const review = sendReview
    const source = conversations.find(conversation => conversation.id === review.conversationId) ?? review.conversationTemplate
    if (!source) return
    const recipients = review.recipients ?? [{ name: source.name, address: source.address }]
    const requestStartedAt = Date.now()
    setSendSubmitting(true)
    try {
      const result = hasMailbox
        ? await mailApi.createOutgoing({
            submissionId: review.submissionId,
            standaloneDraft: review.source === 'new-mail',
            conversationId: review.conversationTemplate ? undefined : review.conversationId,
            threadId: review.threadId,
            replyToMessageId: review.replyToMessageId,
            accountId: review.accountId,
            recipients,
            cc: review.cc,
            bcc: review.bcc,
            subject: review.message.topic,
            body: review.draft,
            html: review.message.html,
            attachmentIds: review.attachments.flatMap(attachment => attachment.id ? [attachment.id] : []),
            sendDelaySeconds: Number(sendDelay),
          })
        : {
            conversationId: review.conversationId,
            outboxId: undefined,
            queuedAt: new Date(requestStartedAt).toISOString(),
            sendAt: new Date(requestStartedAt + Number(sendDelay) * 1_000).toISOString(),
            message: undefined,
          }
      const queuedMessage = result.message ? mapApiMessage(result.message) : review.message
      const targetID = result.conversationId
      const previousConversation = conversations.find(conversation => conversation.id === targetID) ?? source
      setConversations(items => {
        const addMessage = (conversation: Conversation) => ({
          ...conversation,
          id: targetID,
          messages: conversation.messages.some(message => message.id === queuedMessage.id)
            ? conversation.messages
            : [...conversation.messages.filter(message => message.id !== review.message.id), queuedMessage],
          preview: review.draft.trim(),
          time: 'Now',
          draft: undefined,
          draftAttachments: undefined,
        })
        if (targetID !== review.conversationId && items.some(item => item.id === targetID)) {
          return items.filter(item => item.id !== review.conversationId).map(item => item.id === targetID ? addMessage(item) : item)
        }
        if (items.some(item => item.id === review.conversationId)) {
          return items.map(item => item.id === review.conversationId ? addMessage(item) : item)
        }
        return [addMessage(source), ...items]
      })
      const serverWindow = Date.parse(result.sendAt) - Date.parse(result.queuedAt)
      const deadline = requestStartedAt + (Number.isFinite(serverWindow) ? Math.min(10_000, Math.max(0, serverWindow)) : 0)
      setPendingSend({
        ...review,
        conversationId: targetID,
        message: queuedMessage,
        outboxId: result.outboxId,
        removeConversationOnUndo: Boolean(review.conversationTemplate) && !conversations.some(conversation => conversation.id === targetID),
        deadline,
        previousPreview: previousConversation.preview,
        previousTime: previousConversation.time,
      })
      setPendingSeconds(Math.max(0, Math.ceil((deadline - Date.now()) / 1000)))
      setActiveTopic(messageTopicID(queuedMessage))
      activeIdRef.current = targetID
      composerConversationRef.current = targetID
      setActiveId(targetID)
      setMobilePane('conversation')
      setComposerText('')
      setComposerHTML('')
      setComposerAttachments([])
      setNewSubject('')
      setNewTopic(false)
      setComposeMode('reply')
      setComposerCc('')
      setComposerBcc('')
      setShowCopies(false)
      setComposerDetailsOpen(false)
      setFormattingOpen(false)
      setNewMail({ ...emptyNewMail, account: accounts[0]?.id ?? '' })
      setSendReview(null)
      setSyncError(null)
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setSendSubmitting(false)
    }
  }

  const undoSend = async () => {
    if (!pendingSend || sendCanceling) return
    const queued = pendingSend
    setSendCanceling(true)
    try {
      if (queued.outboxId) await mailApi.cancelOutgoing(queued.outboxId)
      setConversations(items => queued.removeConversationOnUndo
        ? items.filter(item => item.id !== queued.conversationId)
        : items.map(item => item.id === queued.conversationId
          ? { ...item, messages: item.messages.filter(message => message.id !== queued.message.id), preview: queued.previousPreview, time: queued.previousTime, draft: queued.draft, draftHTML: queued.message.html, draftAttachments: queued.attachments }
          : item))
      if (queued.source === 'new-mail') {
        setNewMail({
          recipients: queued.recipients ?? [], recipientQuery: '',
          cc: queued.cc?.map(recipient => recipient.address).join(', ') ?? '',
          bcc: queued.bcc?.map(recipient => recipient.address).join(', ') ?? '',
          subject: queued.subjectDraft, body: queued.draft, html: queued.message.html ?? '', account: queued.accountId,
          attachments: queued.attachments,
        })
        setNewMailCopiesOpen(Boolean(queued.cc?.length || queued.bcc?.length))
        setNewMailOpen(true)
        setMobilePane('list')
      } else if (activeId === queued.conversationId) {
        setComposerText(queued.draft)
        setComposerHTML(queued.message.html ?? '')
        setComposerAttachments(queued.attachments)
        setNewTopic(queued.wasNewTopic)
        setComposeMode(queued.replyMode ?? 'reply')
        setNewSubject(queued.subjectDraft)
        setActiveTopic(queued.previousTopic)
        setComposerCc(queued.cc?.map(recipient => recipient.address).join(', ') ?? '')
        setComposerBcc(queued.bcc?.map(recipient => recipient.address).join(', ') ?? '')
        setShowCopies(Boolean(queued.cc?.length || queued.bcc?.length))
        setComposerDetailsOpen(queued.wasNewTopic || Boolean(queued.cc?.length || queued.bcc?.length))
      }
      setPendingSend(null)
      setSyncError(null)
      if (hasMailbox) void mailboxQuery.refetch()
    } catch (error) {
      setPendingSend(null)
      setSyncError(apiErrorMessage(error))
      void mailboxQuery.refetch()
      if (activeId) void conversationQuery.refetch()
    } finally {
      setSendCanceling(false)
    }
  }

  useEffect(() => {
    if (!pendingSend) {
      setPendingSeconds(0)
      return
    }
    const tick = () => {
      const seconds = Math.max(0, Math.ceil((pendingSend.deadline - Date.now()) / 1000))
      setPendingSeconds(seconds)
      if (seconds !== 0) return
      setPendingSend(null)
      if (!pendingSend.outboxId) {
        setConversations(items => items.map(item => item.id === pendingSend.conversationId
          ? { ...item, messages: item.messages.map(message => message.id === pendingSend.message.id ? { ...message, delivery: 'sent' } : message) }
          : item))
      }
    }
    tick()
    const timer = window.setInterval(tick, 250)
    return () => window.clearInterval(timer)
  }, [pendingSend])

  const setMessagesReadState = (conversationId: string, messageIds: string[], readState: NonNullable<MailMessage['readState']>, automatic = false) => {
    if (mailboxQuery.data?.offline) {
      setSyncError(`Read status changes need a connection. The ${messageIds.length === 1 ? 'message remains' : 'messages remain'} unchanged.`)
      return
    }
    const selectedMessageIDs = automatic ? automaticReadMessageIDs(messageIds, manualUnreadMessageIDs.current) : messageIds
    if (selectedMessageIDs.length === 0) return
    if (!automatic) selectedMessageIDs.forEach(id => {
      if (readState === 'unread') manualUnreadMessageIDs.current.add(id)
      else manualUnreadMessageIDs.current.delete(id)
    })
    const ids = new Set(selectedMessageIDs)
    setConversations(items => items.map(item => item.id === conversationId
      ? { ...item, unreadTotal: unreadCount(item) + unreadDelta(item.messages, ids, readState),
        messages: item.messages.map(message => ids.has(message.id) ? { ...message, readState } : message) }
      : item))
    setStatusMenuId(null)
    runServerMutation(() => mailApi.setReadStates(selectedMessageIDs, readState))
  }

  const setMessageReadState = (conversationId: string, messageId: string, readState: NonNullable<MailMessage['readState']>) =>
    setMessagesReadState(conversationId, [messageId], readState)

  useEffect(() => {
    const delay = autoReadDelayMilliseconds(autoReadDelay)
    if (delay === null || mailboxQuery.data?.offline || unreadVisibleMessageIDs.length === 0 || !('IntersectionObserver' in window)) return
    const history = messageHistoryRef.current
    if (!history) return
    const timers = new Map<Element, number>()
    const pendingReadIDs = new Set<string>()
    const targets: Element[] = []
    let readBatchTimer: number | null = null
    const clearTimer = (target: Element) => {
      const timer = timers.get(target)
      if (timer !== undefined) window.clearTimeout(timer)
      timers.delete(target)
    }
    const clearTimers = () => [...timers.keys()].forEach(clearTimer)
    const queueRead = (id: string) => {
      pendingReadIDs.add(id)
      if (readBatchTimer !== null) return
      readBatchTimer = window.setTimeout(() => {
        readBatchTimer = null
        const ids = [...pendingReadIDs]
        pendingReadIDs.clear()
        setMessagesReadState(activeConversation.id, ids, 'read', true)
      }, 50)
    }
    const observer = new IntersectionObserver(entries => {
      entries.forEach(entry => {
        if (!entry.isIntersecting || entry.intersectionRatio < 0.6 || document.visibilityState !== 'visible') {
          clearTimer(entry.target)
          return
        }
        if (timers.has(entry.target)) return
        const target = entry.target
        timers.set(target, window.setTimeout(() => {
          timers.delete(target)
          if (document.visibilityState !== 'visible' || !history.contains(target)) return
          observer.unobserve(target)
          queueRead(target.id.slice('message-'.length))
        }, delay))
      })
    }, { root: history, threshold: 0.6 })
    const frame = window.requestAnimationFrame(() => unreadVisibleMessageIDs.forEach(id => {
      const message = document.getElementById(`message-${id}`)
      if (message && history.contains(message)) {
        targets.push(message)
        observer.observe(message)
      }
    }))
    const handleVisibilityChange = () => {
      clearTimers()
      if (document.visibilityState === 'visible') targets.forEach(target => {
        observer.unobserve(target)
        observer.observe(target)
      })
    }
    document.addEventListener('visibilitychange', handleVisibilityChange)
    return () => {
      window.cancelAnimationFrame(frame)
      document.removeEventListener('visibilitychange', handleVisibilityChange)
      clearTimers()
      if (readBatchTimer !== null) window.clearTimeout(readBatchTimer)
      observer.disconnect()
    }
  }, [activeConversation.id, autoReadDelay, mailboxQuery.data?.offline, mobilePane, unreadVisibleMessageKey])

  const requestUnsubscribe = (message: MailMessage) => {
    const unsubscribeURL = message.unsubscribeUrl
    if (!unsubscribeURL) return
    const oneClick = Boolean(message.oneClickUnsubscribe)
    const host = new URL(unsubscribeURL).hostname
    setConfirmation({
      title: oneClick ? `Unsubscribe from ${message.author}?` : 'Open unsubscribe page?',
      message: oneClick
        ? `Kern will send a one-click unsubscribe request to ${host}. The request will not include cookies or account credentials.`
        : `${message.author} does not provide verified one-click unsubscribe. Kern will open the sender's unsubscribe page.`,
      confirmLabel: oneClick ? 'Unsubscribe' : 'Open page',
      action: async () => {
        if (!oneClick) {
          window.open(unsubscribeURL, '_blank', 'noopener,noreferrer')
          return
        }
        setUnsubscribePending(message.id)
        try {
          await fetch(unsubscribeURL, {
            method: 'POST',
            mode: 'no-cors',
            credentials: 'omit',
            cache: 'no-store',
            redirect: 'follow',
            referrerPolicy: 'no-referrer',
            headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
            body: 'List-Unsubscribe=One-Click',
          })
          setUnsubscribeRequests(current => new Set(current).add(message.id))
          setSyncError(null)
        } catch {
          setSyncError('The unsubscribe request failed. Use the unsubscribe link in the message instead.')
        } finally {
          setUnsubscribePending(null)
        }
      },
    })
  }

  const showOriginalMessage = async (messageId: string) => {
    setOriginalLoadingId(messageId)
    try {
      const result = await mailApi.loadOriginal(messageId)
      setOriginalMessage({ id: messageId, source: result.source })
      setSyncError(null)
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setOriginalLoadingId(null)
    }
  }

  const closeSendReview = () => {
    if (sendSubmitting) return
    if (sendReview?.source === 'new-mail') setNewMailOpen(true)
    setSendReview(null)
  }

  useEffect(() => {
    if (!confirmation && !originalMessage && !accountSettingsOpen && !newFolderOpen && !folderManagerMode && !newMailOpen && !sendReview) return
    const closeTopLayer = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      event.preventDefault()
      if (confirmation) setConfirmation(null)
      else if (sendReview) closeSendReview()
      else if (originalMessage) setOriginalMessage(null)
      else if (accountSettingsOpen && !accountAction) { setAccountSettingsOpen(false); setSignatureAccountId(null) }
      else if (newFolderOpen) setNewFolderOpen(false)
      else if (folderManagerMode) setFolderManagerMode(null)
      else if (newMailOpen && !newMailUploading) setNewMailOpen(false)
    }
    window.addEventListener('keydown', closeTopLayer)
    return () => window.removeEventListener('keydown', closeTopLayer)
  }, [accountAction, accountSettingsOpen, confirmation, folderManagerMode, newFolderOpen, newMailOpen, newMailUploading, originalMessage, sendReview, sendSubmitting])

  const toggleSpam = (conversationId: string) => {
    const conversation = conversations.find(item => item.id === conversationId)
    if (conversation) updateConversation(conversationId, { spam: !conversation.spam })
  }

  const connectGoogleAccount = () => {
    void mailApi.startGoogleAccount()
      .then(result => window.location.assign(result.authorizationUrl))
      .catch(error => setSyncError(apiErrorMessage(error)))
  }

  const connectMicrosoftAccount = () => {
    void mailApi.startMicrosoftAccount()
      .then(result => window.location.assign(result.authorizationUrl))
      .catch(error => setSyncError(apiErrorMessage(error)))
  }

  const installDesktopApp = async () => {
    if (!installPrompt) return
    try {
      await installPrompt.prompt()
      await installPrompt.userChoice
      setInstallPrompt(null)
    } catch {
      setSyncError('The desktop app could not be installed from this browser.')
    }
  }

  const setDefaultAccount = async (accountID: string) => {
    setAccountAction(`default:${accountID}`)
    setAccountNotice(null)
    try {
      await mailApi.setDefaultAccount(accountID)
      await mailboxQuery.refetch()
      setAccountNotice('The default sending account was updated.')
      setSyncError(null)
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setAccountAction(null)
    }
  }

  const synchronizeAccount = async (accountID: string) => {
    setAccountAction(`sync:${accountID}`)
    setAccountNotice(null)
    try {
      await mailApi.syncAccount(accountID)
      setAccountNotice('Synchronization was requested. New mail will appear automatically.')
      setSyncError(null)
      window.setTimeout(() => void mailboxQuery.refetch(), 1_000)
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setAccountAction(null)
    }
  }

  const editAccountSignature = (account: MailAccount) => {
    setSignatureAccountId(account.id)
    setSignatureDraft(account.signature ?? '')
    setAccountNotice(null)
  }

  const saveAccountSignature = async () => {
    if (!signatureAccountId) return
    setAccountAction(`signature:${signatureAccountId}`)
    try {
      await mailApi.setAccountSignature(signatureAccountId, signatureDraft)
      await mailboxQuery.refetch()
      setSignatureAccountId(null)
      setAccountNotice('The sending signature was updated.')
      setSyncError(null)
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setAccountAction(null)
    }
  }

  const enablePushNotifications = async () => {
    const publicKey = pushConfigurationQuery.data?.publicKey
    if (!publicKey || !('serviceWorker' in navigator) || !('Notification' in window)) return
    setPushAction(true)
    setAccountNotice(null)
    try {
      const permission = await Notification.requestPermission()
      if (permission !== 'granted') {
        setPushStatus('denied')
        setAccountNotice('Browser notification permission was not granted.')
        return
      }
      const registration = await navigator.serviceWorker.ready
      const applicationServerKey = decodeApplicationServerKey(publicKey)
      let subscription = await registration.pushManager.getSubscription()
      if (subscription && !subscriptionUsesKey(subscription, applicationServerKey)) {
        await subscription.unsubscribe()
        subscription = null
      }
      subscription ??= await registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey })
      const serialized = subscription.toJSON()
      if (!serialized.keys?.p256dh || !serialized.keys.auth) throw new Error('The browser returned an incomplete push subscription.')
      await mailApi.savePushSubscription({ endpoint: subscription.endpoint, keys: { p256dh: serialized.keys.p256dh, auth: serialized.keys.auth } })
      setPushStatus('enabled')
      setAccountNotice('New mail notifications are enabled on this device.')
      setSyncError(null)
    } catch (error) {
      setSyncError(error instanceof MailApiError ? error.message : error instanceof Error ? error.message : 'Notifications could not be enabled.')
    } finally {
      setPushAction(false)
    }
  }

  const disablePushNotifications = async () => {
    if (!('serviceWorker' in navigator)) return
    setPushAction(true)
    setAccountNotice(null)
    try {
      const registration = await navigator.serviceWorker.ready
      const subscription = await registration.pushManager.getSubscription()
      if (subscription) {
        await mailApi.deletePushSubscription(subscription.endpoint)
        await subscription.unsubscribe()
      }
      setPushStatus('disabled')
      setAccountNotice('New mail notifications are disabled on this device.')
      setSyncError(null)
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setPushAction(false)
    }
  }

  const clearCurrentBrowser = async () => {
    if ('serviceWorker' in navigator) {
      const registration = await navigator.serviceWorker.ready.catch(() => undefined)
      const subscription = await registration?.pushManager.getSubscription().catch(() => undefined)
      await subscription?.unsubscribe().catch(() => undefined)
    }
    try {
      await mailApi.clearOfflineData()
    } finally {
      window.location.replace('/')
    }
  }

  const clearCachedMail = async () => {
    setAccountAction('clear-cache')
    setSettingsNotice(null)
    try {
      await mailApi.clearReadingCache()
      setSettingsNotice('Saved mailbox and conversation copies were removed. Drafts were kept.')
    } catch (error) {
      setSyncError(error instanceof Error ? error.message : 'The reading cache could not be cleared.')
    } finally {
      setAccountAction(null)
    }
  }

  const revokeDeviceSession = async (id: string, current = false) => {
    setSessionAction(id)
    setAccountNotice(null)
    try {
      if (current) {
        await mailApi.logout()
        await clearCurrentBrowser()
        return
      }
      await mailApi.revokeSession(id)
      await sessionsQuery.refetch()
      setAccountNotice('The device session was revoked.')
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setSessionAction(null)
    }
  }

  const disconnectAccount = async (account: MailAccount) => {
    setAccountAction(`delete:${account.id}`)
    setAccountNotice(null)
    try {
      await mailApi.deleteAccount(account.id)
      try {
        await mailApi.clearOfflineAccount(account.id)
      } catch {
        await mailApi.clearOfflineData()
      }
      await mailboxQuery.refetch()
      setAccountNotice(`${account.address} was disconnected.`)
      setSyncError(null)
    } catch (error) {
      setSyncError(apiErrorMessage(error))
    } finally {
      setAccountAction(null)
    }
  }

  const requestSessionRevocation = (id: string, current = false) => setConfirmation({
    title: current ? 'Sign out on this device?' : 'Sign out this device?',
    message: current ? 'Kern will remove local mail data and return to the sign-in screen.' : 'This device will lose access to your Kern account.',
    confirmLabel: 'Sign out',
    action: () => revokeDeviceSession(id, current),
  })

  const requestAccountDisconnect = (account: MailAccount) => setConfirmation({
    title: `Disconnect ${account.address}?`,
    message: 'Kern will remove cached mail and drafts for this account. Messages remain with the email provider.',
    confirmLabel: 'Disconnect',
    action: () => disconnectAccount(account),
  })

  const markVisibleRead = () => {
    if (mailboxQuery.data?.offline) {
      setSyncError('Read status changes need a connection. The messages remain unchanged.')
      return
    }
    setMessagesReadState(activeConversation.id, topicMessages.filter(message => message.sender === 'them').map(message => message.id), 'read')
  }

  const account = accounts.find(item => item.id === activeConversation.account) ?? accounts[0]
  const sendingAccount = accounts.find(item => item.id === composerAccount) ?? account
  const profileAccount = accounts.find(item => item.defaultSender) ?? accounts[0]
  const profileInitials = profileAccount?.name.split(/\s+/).filter(Boolean).slice(0, 2).map(part => part[0]).join('').toUpperCase() || '@'
  const activeFolderName = activeFolder === 'archive' ? 'Archive' : activeFolder === 'spam' ? 'Spam' : allFolderItems.find(item => item.id === activeFolder)?.label ?? 'All mail'
  const visibleUnreadCount = topicMessages.filter(message => message.sender === 'them' && message.readState !== 'read').length
  const reviewConversation = sendReview ? conversations.find(conversation => conversation.id === sendReview.conversationId) ?? sendReview.conversationTemplate : null
  const reviewAccount = sendReview ? accounts.find(account => account.id === sendReview.accountId) : undefined
  const pendingConversation = pendingSend ? conversations.find(conversation => conversation.id === pendingSend.conversationId) : null
  const folderDraftValid = Boolean(folderDraft.name.trim()) && folderDraft.rules.every(rule => rule.value.trim())
  const pushStatusText: Record<PushStatus, string> = {
    checking: 'Checking this browser…',
    enabled: 'Enabled on this device',
    disabled: 'Off on this device',
    denied: 'Blocked in browser settings',
    unsupported: 'Not supported by this browser',
    unavailable: 'Not configured on this server',
    offline: 'Connect to change this setting',
  }

  if (mailboxQuery.isPending && (import.meta.env.PROD || conversations.length === 0)) {
    return (
      <main className="sign-in-view">
        <section className="sign-in-panel" aria-live="polite">
          <span className="brand-mark">K</span>
          <strong>Loading mail…</strong>
          <p>Kern is restoring your conversations.</p>
        </section>
      </main>
    )
  }

  if (mailboxQuery.error instanceof MailApiError && mailboxQuery.error.status === 401) {
    return (
      <main className="sign-in-view">
        <section className="sign-in-panel">
          <header className="sign-in-brand"><span className="brand-mark">K</span><strong>Kern</strong></header>
          <div className="sign-in-copy"><h1>Mail, organized around conversations.</h1><p>Sign in with the account you want to read and send from.</p></div>
          <div className="sign-in-actions">
            {authProvidersQuery.data?.google !== false && <a className="provider-sign-in" href="/api/v1/auth/google/start"><img className="provider-mark" src="/google-logo.svg" alt="" /><span>Continue with Google</span></a>}
            {authProvidersQuery.data?.microsoft !== false && <a className="provider-sign-in" href="/api/v1/auth/microsoft/start"><img className="provider-mark" src="/microsoft-logo.svg" alt="" /><span>Continue with Microsoft</span></a>}
            {authProvidersQuery.data && !authProvidersQuery.data.google && !authProvidersQuery.data.microsoft && <p className="form-error">No sign-in provider is configured.</p>}
          </div>
          <small className="sign-in-note">Kern requests mail access only after you choose a provider.</small>
        </section>
      </main>
    )
  }

  if (mailboxQuery.isError && !mailboxQuery.data && import.meta.env.PROD) {
    return (
      <main className="sign-in-view">
        <section className="sign-in-panel">
          <span className="brand-mark">K</span>
          <strong>Mail is not available offline yet</strong>
          <p>Connect once to store recent conversations on this device.</p>
          <button type="button" onClick={() => void mailboxQuery.refetch()}>Try again</button>
        </section>
      </main>
    )
  }

  if (hasMailbox && accounts.length === 0) {
    return (
      <main className="sign-in-view">
        <section className="sign-in-panel">
          <span className="brand-mark">K</span>
          <strong>Add an email account</strong>
          <p>Connect Google or Outlook to receive and send email.</p>
          <div className="sign-in-actions"><button type="button" onClick={connectGoogleAccount}>Connect Google</button><button type="button" onClick={connectMicrosoftAccount}>Connect Outlook</button></div>
          {syncError && <span className="form-error">{syncError}</span>}
        </section>
      </main>
    )
  }

  return (
    <main className={`app-shell pane-${mobilePane}${sidebarCollapsed ? ' sidebar-collapsed' : ''}${densityPreference === 'compact' ? ' density-compact' : ''}${showConversationPreviews ? '' : ' hide-conversation-previews'}`} style={{ '--conversation-list-width': `${conversationListWidth}px` } as React.CSSProperties}>
      {sidebarOpen && <button className="sidebar-scrim" aria-label="Close navigation" onClick={() => setSidebarOpen(false)} />}
      <aside className={`sidebar${sidebarOpen ? ' open' : ''}${sidebarCollapsed ? ' collapsed' : ''}`}>
        <div className="brand-row">
          <span className="brand-mark">K</span>
          <span className="brand-name">Kern</span>
          <IconButton label={hasNewMailDraft ? 'Continue new message draft' : 'New message'} active={hasNewMailDraft} onClick={openNewMail}><Pencil size={18} /></IconButton>
          <IconButton className="sidebar-collapse" label={sidebarCollapsed ? 'Expand sidebar' : 'Collapse sidebar'} onClick={() => { if (!sidebarCollapsed) setShowAllFolders(false); setSidebarCollapsed(!sidebarCollapsed) }}>{sidebarCollapsed ? <PanelLeftOpen size={18} /> : <PanelLeftClose size={18} />}</IconButton>
        </div>

        <div className="account-control">
          <CustomSelect
            className="account-switcher"
            label="Account"
            value={accountFilter}
            options={[{ value: 'all', label: 'All accounts', detail: `${accounts.length} accounts connected` }, ...accounts.map(item => ({ value: item.id, label: item.name, detail: item.address, icon: <AddressAvatar className="account-dot menu-avatar" address={item.address} initials={item.letter} avatarURL={item.avatarURL} /> }))]}
            onChange={value => setAccountFilter(value as 'all' | AccountId)}
            renderValue={() => <><span className="account-stack">{accounts.slice(0, 2).map(item => <AddressAvatar className="account-dot" address={item.address} initials={item.letter} avatarURL={item.avatarURL} key={item.id} />)}</span><span className="account-switcher-copy"><strong>{accountFilter === 'all' ? 'All accounts' : accounts.find(item => item.id === accountFilter)?.name}</strong><small>{accountFilter === 'all' ? `${accounts.length} accounts connected` : accounts.find(item => item.id === accountFilter)?.address}</small></span></>}
          />
        </div>

        <nav className="folder-nav" aria-label="Mail folders">
          {allFolderItems.filter(item => showAllFolders || ['all', 'unread', 'important'].includes(item.id) || item.id === activeFolder
            || customFolders.slice(0, 2).some(folder => folder.id === item.id)).map(item => {
            const Icon = item.icon
            const count = folderCount(item.id)
            return (
              <button key={item.id} title={item.label} className={activeFolder === item.id ? 'selected' : ''} type="button" onClick={() => chooseFolder(item.id)}>
                <Icon size={18} /><span>{item.label}</span>{count > 0 && <b title="Unread messages">{count}</b>}
              </button>
            )
          })}
          <button className="folder-more" type="button" onClick={() => setShowAllFolders(value => !value)}><Ellipsis size={18} /><span>{showAllFolders ? 'Fewer folders' : 'More folders'}</span><ChevronDown className={showAllFolders ? 'expanded' : ''} size={15} /></button>
          <AIButton label="AI auto-sort" />
        </nav>

        {showAllFolders && <>
          <div className="sidebar-rule" />
          <button title="Archive" className={`archive-link${activeFolder === 'archive' ? ' selected' : ''}`} type="button" onClick={() => chooseFolder('archive')}>
            <Archive size={18} /><span>Archive</span>{folderCount('archive') > 0 && <b title="Unread messages">{folderCount('archive')}</b>}
          </button>
          <button title="Spam" className={`spam-link${activeFolder === 'spam' ? ' selected' : ''}`} type="button" onClick={() => chooseFolder('spam')}>
            <ShieldAlert size={18} /><span>Spam</span>{folderCount('spam') > 0 && <b title="Unread messages">{folderCount('spam')}</b>}
          </button>
          <button className="add-folder" type="button" onClick={openNewFolder}><FolderPlus size={17} /><span>New folder</span></button>
        </>}

        <button className="profile-row" type="button" onClick={() => { setAccountSettingsOpen(true); setAccountNotice(null) }}>
          <AddressAvatar className="profile-avatar" address={profileAccount?.address ?? ''} initials={profileInitials} avatarURL={profileAccount?.avatarURL} />
          <span><strong>{profileAccount?.name ?? 'Email accounts'}</strong><small>Settings and accounts</small></span>
          <Settings size={17} />
        </button>
      </aside>

      <section className="conversation-list">
        <header className="list-header">
          <div className="list-title-row">
            <div className="list-title-copy">
              <IconButton label="Open navigation" onClick={() => setSidebarOpen(true)}><Menu size={20} /></IconButton>
              <div><h1>{activeFolderName}</h1><span>{filteredConversations.length}{mailboxQuery.hasNextPage ? '+' : ''} conversations{mailboxQuery.data?.offline ? ' · Offline cache' : mailboxQuery.isError && !hasMailbox ? ' · Local demo data' : ''}</span></div>
            </div>
            <div className="list-header-actions">
              <IconButton label="Folder actions" active={listMenuOpen} onClick={() => setListMenuOpen(value => !value)}><Ellipsis size={19} /></IconButton>
              {listMenuOpen && <div className="conversation-menu list-actions-menu" role="menu">
                {folderCount(activeFolder) > 0 && <button className="danger-action" role="menuitem" type="button" disabled={Boolean(bulkAction)} onClick={() => { setListMenuOpen(false); requestMarkFolderRead() }}>{bulkAction === 'folder-read' ? <LoaderCircle className="translation-spinner" size={16} /> : <MailCheck size={16} />}<span>Mark all as read</span></button>}
                <button role="menuitem" type="button" onClick={() => { setListMenuOpen(false); setSelectionMode(value => !value); setSelectedConversationIDs(new Set()) }}>{selectionMode ? <X size={16} /> : <Check size={16} />}<span>{selectionMode ? 'Cancel selection' : 'Select conversations'}</span></button>
              </div>}
            </div>
          </div>
          {selectionMode
            ? <div className="bulk-toolbar" role="toolbar" aria-label="Selected conversation actions">
                <button type="button" onClick={toggleSelectAll}><Check size={15} /><span>{selectedConversationIDs.size === filteredConversations.length && filteredConversations.length > 0 ? 'Clear all' : 'Select all'}</span></button>
                <strong>{selectedConversationIDs.size} selected</strong>
                <button type="button" disabled={selectedConversationIDs.size === 0 || Boolean(bulkAction)} title="Mark selected as read" aria-label="Mark selected as read" onClick={() => void setSelectedReadState('read')}>{bulkAction === 'read' ? <LoaderCircle className="translation-spinner" size={16} /> : <MailCheck size={16} />}</button>
                <button type="button" disabled={selectedConversationIDs.size === 0 || Boolean(bulkAction)} title="Mark selected as unread" aria-label="Mark selected as unread" onClick={() => void setSelectedReadState('unread')}><Mail size={16} /></button>
                <button className="bulk-delete danger-action" type="button" disabled={selectedConversationIDs.size === 0 || Boolean(bulkAction)} title="Move selected to Trash" aria-label="Move selected to Trash" onClick={() => requestTrashConversations([...selectedConversationIDs])}>{bulkAction === 'trash' ? <LoaderCircle className="translation-spinner" size={16} /> : <Trash2 size={16} />}</button>
              </div>
            : <div className="list-search-row">
                <button className="search-field search-trigger" type="button" onClick={() => setSearchOpen(true)} aria-label="Search mail">
                  <Search size={17} /><span>Search mail</span><kbd>Ctrl K</kbd>
                </button>
                <CustomSelect
                  className="conversation-order-select"
                  value={conversationOrder}
                  options={conversationOrderOptions}
                  onChange={value => setConversationOrder(value as ConversationOrder)}
                  label="Conversation order"
                  renderValue={() => <ListFilter size={17} />}
                />
              </div>}
        </header>

        <div className="folder-tabs" aria-label="Quick folders">
          {(['all', 'important', 'work', 'school'] as FolderId[]).map(id => (
            <button key={id} type="button" className={activeFolder === id ? 'selected' : ''} onClick={() => chooseFolder(id)}>{allFolderItems.find(item => item.id === id)?.label}</button>
          ))}
        </div>

        <div className={`conversation-rows${folderIsLoading ? ' loading' : ''}`} aria-busy={folderIsLoading} onScroll={handleConversationListScroll}>
          {folderIsLoading ? <div className="page-loader" role="status" aria-label="Loading conversations"><LoaderCircle size={22} /></div> : <>
          {filteredConversations.length === 0 && (
            <div className="empty-state"><Search size={22} /><strong>No conversations found</strong><span>Try another folder or search your mail.</span></div>
          )}
          {filteredConversations.map(conversation => {
            const unread = unreadCount(conversation)
            const keptForLater = conversation.messages.some(message => message.readState === 'keep')
            const quiet = Boolean(conversation.muted) || conversation.folders.includes('newsletters')
            return <article
              key={conversation.id}
              className={`conversation-row${selectionMode ? ' selecting' : ''}${selectedConversationIDs.has(conversation.id) ? ' checked' : ''}${activeId === conversation.id ? ' selected' : ''}${unread ? ' unread' : ''}${quiet ? ' quiet' : ''}`}
              role="button"
              tabIndex={0}
              aria-label={`${selectionMode ? selectedConversationIDs.has(conversation.id) ? 'Deselect' : 'Select' : 'Open'} conversation with ${conversation.name}${unread ? `, ${unread} unread` : ''}`}
              onClick={() => selectionMode ? toggleConversationSelection(conversation.id) : selectConversation(conversation.id)}
              onKeyDown={event => {
                if (event.target !== event.currentTarget || (event.key !== 'Enter' && event.key !== ' ')) return
                event.preventDefault()
                selectionMode ? toggleConversationSelection(conversation.id) : selectConversation(conversation.id)
              }}
            >
              {selectionMode && <input type="checkbox" checked={selectedConversationIDs.has(conversation.id)} aria-label={`Select conversation with ${conversation.name}`} onClick={event => event.stopPropagation()} onChange={() => toggleConversationSelection(conversation.id)} />}
              <Avatar conversation={conversation} />
              <div className="conversation-copy">
                <div className="conversation-name"><strong>{conversation.name}</strong><span>{conversation.time}</span></div>
                <div className="conversation-preview">
                  <p>{conversation.draft ? <><b>Draft:</b> {conversation.draft}</> : conversation.preview}</p>
                  <span className="row-states">
                    {conversation.muted && <BellOff size={14} />}
                    {keptForLater && <Clock3 className="keep-state" size={14} aria-label="Kept for later" />}
                    {conversation.pinned && <Pin size={14} />}
                    {unread > 0 && <b>{unread}</b>}
                  </span>
                </div>
                {accountFilter === 'all' && <span className="account-label">{accounts.find(item => item.id === conversation.account)?.name ?? conversation.account}</span>}
              </div>
              <div className={`row-actions${rowMenu?.conversationId === conversation.id ? ' open' : ''}`} onClick={event => event.stopPropagation()}>
                <IconButton label="Conversation actions" active={rowMenu?.conversationId === conversation.id} onClick={event => toggleRowMenu(conversation.id, event.currentTarget)}><Ellipsis size={17} /></IconButton>
              </div>
            </article>
          })}
          {mailboxQuery.hasNextPage && <div className="page-loader" role="status" aria-label={mailboxQuery.isFetchingNextPage ? 'Loading more conversations' : undefined}>{mailboxQuery.isFetchingNextPage && <LoaderCircle size={19} />}</div>}
          {mailboxQuery.isFetchNextPageError && <p className="form-error" role="alert">{apiErrorMessage(mailboxQuery.error)}</p>}
          </>}
        </div>

        <button className="mobile-compose" type="button" aria-label="New message" onClick={openNewMail}><Pencil size={20} /></button>
        <button
          className="pane-resizer"
          type="button"
          role="separator"
          aria-label="Resize conversation list"
          aria-orientation="vertical"
          aria-valuemin={minimumConversationListWidth}
          aria-valuemax={availableConversationListWidth()}
          aria-valuenow={Math.round(Math.min(conversationListWidth, availableConversationListWidth()))}
          title="Drag to resize. Double-click to reset."
          onPointerDown={startConversationListResize}
          onDoubleClick={() => saveConversationListWidth(defaultConversationListWidth)}
          onKeyDown={resizeConversationListWithKeyboard}
        />
      </section>

      {rowMenu && rowMenuConversation && createPortal(<>
        <button className="row-menu-scrim" type="button" aria-label="Close conversation actions" onClick={() => setRowMenu(null)} />
        <div className="row-menu row-menu-floating" role="menu" aria-label={`Actions for ${rowMenuConversation.name}`} style={{ top: rowMenu.top, left: rowMenu.left }} onKeyDown={event => { if (event.key === 'Escape') setRowMenu(null) }}>
          {unreadCount(rowMenuConversation) > 0 && <button autoFocus role="menuitem" type="button" onClick={() => void markConversationRead(rowMenuConversation.id)}><MailCheck size={16} /><span>Mark as read</span></button>}
          <button autoFocus={unreadCount(rowMenuConversation) === 0} role="menuitem" type="button" onClick={() => { togglePinned(rowMenuConversation.id); setRowMenu(null) }}>{rowMenuConversation.pinned ? <PinOff size={16} /> : <Pin size={16} />}<span>{rowMenuConversation.pinned ? 'Unpin' : 'Pin'}</span></button>
          <button role="menuitem" type="button" onClick={() => { updateConversation(rowMenuConversation.id, { archived: !rowMenuConversation.archived }); setRowMenu(null) }}>{rowMenuConversation.archived ? <ArchiveRestore size={16} /> : <Archive size={16} />}<span>{rowMenuConversation.archived ? 'Unarchive' : 'Archive'}</span></button>
          <button role="menuitem" type="button" onClick={() => { updateConversation(rowMenuConversation.id, { muted: !rowMenuConversation.muted }); setRowMenu(null) }}>{rowMenuConversation.muted ? <Bell size={16} /> : <BellOff size={16} />}<span>{rowMenuConversation.muted ? 'Unmute' : 'Mute notifications'}</span></button>
          <button className={rowMenuConversation.spam ? '' : 'danger-action'} role="menuitem" type="button" onClick={() => { toggleSpam(rowMenuConversation.id); setRowMenu(null) }}><ShieldAlert size={16} /><span>{rowMenuConversation.spam ? 'Not spam' : 'Mark as spam'}</span></button>
          <button className="danger-action" role="menuitem" type="button" onClick={() => { requestTrashConversations([rowMenuConversation.id]); setRowMenu(null) }}><Trash2 size={16} /><span>Move to Trash</span></button>
        </div>
      </>, document.body)}

      <section className={`message-panel${activeId ? '' : ' closed'}`}>
        <header className="message-header">
          <IconButton label="Back to conversations" onClick={() => setMobilePane('list')}><ChevronLeft size={22} /></IconButton>
          <Avatar conversation={activeConversation} size="small" />
          <div className="message-person"><strong>{activeConversation.name}</strong><span>{activeConversation.address}</span></div>
          <div className="message-actions">
            {visibleUnreadCount > 0 && !conversationSearchOpen && <button className="mark-topic-read" type="button" onClick={markVisibleRead}><MailCheck size={17} /><span>Mark {visibleUnreadCount} as read</span></button>}
            <IconButton label="Search this conversation" active={conversationSearchOpen} onClick={() => { setConversationSearchOpen(value => !value); setConversationSearch('') }}><Search size={19} /></IconButton>
            <IconButton label="More actions" active={conversationMenuOpen} onClick={() => setConversationMenuOpen(value => !value)}><Ellipsis size={20} /></IconButton>
            {conversationMenuOpen && <div className="conversation-menu">
              <button type="button" onClick={() => { setFilesOpen(value => !value); setConversationMenuOpen(false) }}><Paperclip size={16} /><span>Shared files</span></button>
              <button type="button" onClick={() => openFolderManager()}><Folder size={16} /><span>Manage folders</span></button>
              <button type="button" onClick={() => { togglePinned(activeConversation.id); setConversationMenuOpen(false) }}>{activeConversation.pinned ? <PinOff size={16} /> : <Pin size={16} />}<span>{activeConversation.pinned ? 'Unpin' : 'Pin conversation'}</span></button>
              <button type="button" onClick={() => { updateConversation(activeConversation.id, { archived: !activeConversation.archived }); setConversationMenuOpen(false) }}>{activeConversation.archived ? <ArchiveRestore size={16} /> : <Archive size={16} />}<span>{activeConversation.archived ? 'Unarchive' : 'Archive'}</span></button>
              <button type="button" onClick={() => { updateConversation(activeConversation.id, { muted: !activeConversation.muted }); setConversationMenuOpen(false) }}>{activeConversation.muted ? <Bell size={16} /> : <BellOff size={16} />}<span>{activeConversation.muted ? 'Unmute notifications' : 'Mute notifications'}</span></button>
              <button className={activeConversation.spam ? '' : 'danger-action'} type="button" onClick={() => { toggleSpam(activeConversation.id); setConversationMenuOpen(false) }}><ShieldAlert size={16} /><span>{activeConversation.spam ? 'Not spam' : 'Mark as spam'}</span></button>
              <button className="danger-action" type="button" onClick={() => { requestTrashConversations([activeConversation.id]); setConversationMenuOpen(false) }}><Trash2 size={16} /><span>Move to Trash</span></button>
            </div>}
          </div>
        </header>

        <div className="topic-bar">
          {conversationSearchOpen
            ? <label className="conversation-search-field"><Search size={16} /><input autoFocus value={conversationSearch} onChange={event => setConversationSearch(event.target.value)} placeholder="Search this conversation" aria-label="Search this conversation" /><span>{visibleMessages.length}</span><button type="button" aria-label="Close conversation search" onClick={() => { setConversationSearchOpen(false); setConversationSearch('') }}><X size={15} /></button></label>
            : <>
              <button className="topic-picker-button" type="button" aria-haspopup="dialog" aria-expanded={topicSpotlightOpen} onClick={() => setTopicSpotlightOpen(true)}>
                <List size={16} /><strong>Topics</strong><span>{activeTopicLabel}</span><b>{topics.length}</b><ChevronDown size={14} />
              </button>
              <button className="new-topic-button" type="button" onClick={() => { setNewTopic(true); setComposerDetailsOpen(true) }}><Plus size={16} /> New topic</button>
            </>}
        </div>

        <div className="conversation-stage">
          <div className="message-history" ref={messageHistoryRef} onScroll={handleMessageHistoryScroll}>
            {conversationQuery.hasNextPage && <div className="page-loader history-page-loader" role="status" aria-label={conversationQuery.isFetchingNextPage ? 'Loading older messages' : undefined}>{conversationQuery.isFetchingNextPage && <LoaderCircle size={19} />}</div>}
            {conversationQuery.isError && <p className="form-error" role="alert">{apiErrorMessage(conversationQuery.error)}</p>}
            {activeConversation.draftThread && !activeReplyTarget && <p className="copy-field-hint">Load older messages to continue this draft.</p>}
            {(conversationQuery.hasNextPage || mailboxQuery.data?.offline) && <p className="copy-field-hint">Search, files, and links in this conversation cover the loaded messages.</p>}
            {visibleMessages.length === 0 && <div className="empty-state conversation-search-empty"><Search size={22} /><strong>No matching messages</strong><span>Try a different word or search all topics.</span></div>}
            {visibleMessages.map((message, index) => {
              const previous = visibleMessages[index - 1]
              const showTopic = (selectedTopic === 'all' || conversationSearchOpen) && messageTopicID(previous) !== messageTopicID(message)
              const visibleTranslationTarget = visibleTranslationTargets[message.id]
              const visibleTranslation = visibleTranslationTarget ? messageTranslations[translationKey(message.id, visibleTranslationTarget)] : undefined
              const currentTranslation = messageTranslations[translationKey(message.id, translationTarget)]
              const displayedMessage = visibleTranslation?.status === 'translated'
                ? { ...message, body: visibleTranslation.body ?? message.body, html: visibleTranslation.html }
                : message
              return (
                <div key={message.id}>
                  {showTopic && <div className="topic-divider"><span>{message.topic}</span></div>}
                  <article id={`message-${message.id}`} tabIndex={-1} className={`message-block ${message.sender}${message.html ? ' rich-message' : ''}${message.readState && message.readState !== 'read' ? ` status-${message.readState}` : ''}${message.delivery === 'waiting' ? ' sending' : ''}${message.delivery === 'failed' || message.delivery === 'unknown' ? ' failed' : ''}${highlightedMessageId === message.id ? ' reply-highlight' : ''}`}>
                    <div className="message-meta">
                      <AddressAvatar className="sender-avatar" address={message.address} initials={message.sender === 'you' ? 'You' : activeConversation.initials} avatarURL={message.sender === 'you' ? account.avatarURL : message.avatarURL ?? activeConversation.avatarURL} />
                      <div>
                        <div className="message-sender-line">
                          <strong>{message.author}</strong>
                          {message.sender === 'them' && message.unsubscribeUrl && (
                            <button
                              className="unsubscribe-button danger-action"
                              type="button"
                              disabled={unsubscribePending === message.id || unsubscribeRequests.has(message.id)}
                              onClick={() => requestUnsubscribe(message)}
                            >
                              <UserMinus size={12} />
                              {unsubscribeRequests.has(message.id) ? 'Request sent' : unsubscribePending === message.id ? 'Sending…' : 'Unsubscribe'}
                            </button>
                          )}
                        </div>
                        <span>{message.date} · {message.time}{message.delivery === 'waiting' ? ' · Waiting for the provider' : message.delivery === 'failed' ? ' · Send failed' : message.delivery === 'unknown' ? ' · Delivery unknown — check Sent' : ''}</span>
                      </div>
                      <div className="message-inline-actions">
                        {message.sender === 'them' && (
                          <button className={`read-status ${message.readState ?? 'read'}`} type="button" onClick={() => setStatusMenuId(statusMenuId === message.id ? null : message.id)}>
                            {message.readState === 'keep' ? <Clock3 size={14} /> : message.readState === 'unread' ? <Circle size={14} /> : <CircleCheck size={14} />}
                            <span>{message.readState === 'keep' ? 'Keep for later' : message.readState === 'unread' ? 'Unread' : 'Read'}</span>
                          </button>
                        )}
                        {message.sender === 'them' && <select className="translation-target" value={translationTarget} title="Translation language" aria-label="Translation language" onChange={event => changeTranslationTarget(event.target.value)}>
                          {supportedTranslationLanguages.map(language => <option value={language} key={language}>{translationTargetName(language)}</option>)}
                        </select>}
                        {message.sender === 'them' && <button className={`translate-button${visibleTranslation?.status === 'translated' ? ' active' : ''}`} type="button" disabled={currentTranslation?.status === 'loading'} aria-pressed={visibleTranslation?.status === 'translated'} title={visibleTranslation?.status === 'translated' ? 'Show original message' : `Translate to ${translationTargetName(translationTarget)}`} aria-label={visibleTranslation?.status === 'translated' ? 'Show original message' : `Translate message to ${translationTargetName(translationTarget)}`} onClick={() => translateMessage(message)}>{currentTranslation?.status === 'loading' ? <LoaderCircle className="translation-spinner" size={17} /> : <Languages size={16} />}</button>}
                        {message.sender === 'them' && <button className="reply-shortcut" type="button" title={defaultReplyAction === 'reply-all' ? 'Reply all' : 'Reply'} aria-label={`${defaultReplyAction === 'reply-all' ? 'Reply all' : 'Reply'} to ${message.author}`} onClick={() => startReply(message)}>{defaultReplyAction === 'reply-all' ? <ReplyAll size={16} /> : <Reply size={16} />}</button>}
                        <IconButton label={metadataId === message.id ? 'Hide message details' : 'Show message details'} active={metadataId === message.id} onClick={() => setMetadataId(metadataId === message.id ? null : message.id)}><Info size={17} /></IconButton>
                      </div>
                    </div>
                    {statusMenuId === message.id && (
                      <div className="read-status-menu">
                        <button type="button" onClick={() => setMessageReadState(activeConversation.id, message.id, 'read')}><CircleCheck size={16} /><span><strong>Read</strong><small>Remove it from unread mail</small></span></button>
                        <button type="button" onClick={() => setMessageReadState(activeConversation.id, message.id, 'unread')}><Circle size={16} /><span><strong>Unread</strong><small>Leave it in the unread folder</small></span></button>
                        <button type="button" onClick={() => setMessageReadState(activeConversation.id, message.id, 'keep')}><Clock3 size={16} /><span><strong>Keep for later</strong><small>Reviewed, but still needs attention</small></span></button>
                      </div>
                    )}
                    {metadataId === message.id && (
                      <div className="metadata-panel">
                        <div><span>From</span><strong>{message.author} &lt;{message.address}&gt;</strong></div>
                        <div><span>To</span><strong>{message.recipients?.join(', ') || (message.sender === 'you' ? activeConversation.address : account.address)}</strong></div>
                        {Boolean(message.cc?.length) && <div><span>Cc</span><strong>{message.cc?.join(', ')}</strong></div>}
                        {Boolean(message.bcc?.length) && <div><span>Bcc</span><strong>{message.bcc?.join(', ')}</strong></div>}
                        <div><span>Subject</span><strong>{message.topic}</strong></div>
                        <div><span>Date</span><strong>{message.date} at {message.time}</strong></div>
                        {message.providerId && <div><span>Message-ID</span><strong>{message.providerId}</strong></div>}
                        <div><span>Account</span><strong>{account.name} · {account.provider === 'google' ? 'Gmail API' : account.provider === 'microsoft' ? 'Microsoft Graph' : account.provider}</strong></div>
                        <div className="message-actions">
                          <button type="button" onClick={() => startReply(message, 'reply')}><Reply size={15} /> Reply</button>
                          <button type="button" onClick={() => startReply(message, 'reply-all')}><ReplyAll size={15} /> Reply all</button>
                          <button type="button" onClick={() => forwardMessage(message)}><Forward size={15} /> Forward</button>
                          {message.providerId && <button type="button" disabled={originalLoadingId === message.id} onClick={() => void showOriginalMessage(message.id)}><FileText size={15} /> {originalLoadingId === message.id ? 'Loading…' : 'Show original'}</button>}
                        </div>
                      </div>
                    )}
                    <div className="message-body">
                      <MessageContent message={displayedMessage} loadRemoteByDefault={remoteImagePreference === 'always'} language={visibleTranslation?.status === 'translated' ? visibleTranslationTarget : undefined} />
                      {message.attachments?.filter(attachment => !attachment.inline).map(attachment => <AttachmentDownloadLink attachment={attachment} key={attachment.id ?? attachment.name} />)}
                    </div>
                  </article>
                </div>
              )
            })}
          </div>

          {showJumpToLatest && !filesOpen && <button className="jump-to-latest" type="button" onClick={scrollToLatest} aria-label="Go to latest message">
            <ChevronDown size={18} /><span>Latest message</span>
          </button>}

          {filesOpen && (
            <aside className="files-panel" style={{ '--shared-content-width': `${sharedContentWidth}px` } as React.CSSProperties}>
              <button
                className="files-resizer"
                type="button"
                role="separator"
                aria-label="Resize shared content"
                aria-orientation="vertical"
                aria-valuemin={minimumSharedContentWidth}
                aria-valuemax={maximumSharedContentWidth}
                aria-valuenow={Math.round(sharedContentWidth)}
                title="Drag to resize. Double-click to reset."
                onPointerDown={startSharedContentResize}
                onDoubleClick={event => saveSharedContentWidth(defaultSharedContentWidth, event.currentTarget.parentElement?.parentElement)}
                onKeyDown={resizeSharedContentWithKeyboard}
              />
              <div className="files-header"><strong>Shared content</strong><IconButton label="Close files" onClick={() => setFilesOpen(false)}><X size={18} /></IconButton></div>
              <div className="file-tabs" role="tablist" aria-label="Shared content type">
                <button className={fileFilter === 'files' ? 'selected' : ''} type="button" role="tab" aria-selected={fileFilter === 'files'} onClick={() => setFileFilter('files')}>Files</button>
                <button className={fileFilter === 'images' ? 'selected' : ''} type="button" role="tab" aria-selected={fileFilter === 'images'} onClick={() => setFileFilter('images')}>Images</button>
                <button className={fileFilter === 'links' ? 'selected' : ''} type="button" role="tab" aria-selected={fileFilter === 'links'} onClick={() => setFileFilter('links')}>Links</button>
              </div>
              <div className="file-list">
                {fileFilter !== 'links' && filteredAttachments.length === 0 && <div className="files-empty"><Paperclip size={22} /><span>No {fileFilter} in this conversation</span></div>}
                {fileFilter !== 'links' && filteredAttachments.map(item => (
                  <div className="file-list-item" key={`${item.message.id}-${item.id ?? item.name}`}>
                    <button className="file-source" type="button" onClick={() => openSourceMessage(item.message.id)}>
                      <span className="file-icon">{item.type === 'image' ? <ImageIcon size={19} /> : <FileText size={19} />}</span>
                      <span><strong>{item.name}</strong><small>{item.size} · {item.message.date}</small><small>From {item.message.author}</small></span>
                    </button>
                    {item.id && <a className="file-download" href={mailApi.attachmentURL(item.id)} download={item.name} aria-label={`Download ${item.name}`} title={`Download ${item.name}`}><Download size={16} /></a>}
                  </div>
                ))}
                {fileFilter === 'links' && sharedLinks.length === 0 && <div className="files-empty"><Link size={22} /><span>No links in this conversation</span></div>}
                {fileFilter === 'links' && sharedLinks.map(item => (
                  <div className="file-list-item link-item" key={`${item.message.id}-${item.href}`}>
                    <a className="shared-link" href={item.href} target="_blank" rel="noreferrer"><span className="file-icon"><Link size={18} /></span><span><strong>{item.label}</strong><small>{new URL(item.href).hostname}</small><small>{item.message.date} · {item.message.author}</small></span></a>
                    <button className="link-source" type="button" onClick={() => openSourceMessage(item.message.id)} aria-label={`Open source message for ${item.label}`} title="Open source message"><Mail size={15} /></button>
                  </div>
                ))}
              </div>
            </aside>
          )}
        </div>

        <form className="composer" onSubmit={requestSend}>
          <div className="composer-context">
            {newTopic
              ? <span className="new-topic-context"><Reply size={14} /><strong>New topic for {activeConversation.name}</strong><i>{newSubject || 'Add a subject'}</i></span>
              : activeReplyTarget
                ? <button className="reply-reference" type="button" onClick={() => openSourceMessage(activeReplyTarget.id)}><Reply size={14} /><span><strong>Replying to {activeReplyTarget.author}</strong><i>{activeReplyTarget.topic} · {activeReplyTarget.date}</i></span></button>
                : <span className="reply-cancelled"><Reply size={14} /> Reply cancelled. Select Reply on a message to continue.</span>}
            <span className="composer-context-actions">
              <button type="button" onClick={() => { setComposerDetailsOpen(value => !value); if (composerDetailsOpen) setShowCopies(false) }}>Details <ChevronDown className={composerDetailsOpen ? 'expanded' : ''} size={14} /></button>
              {!newTopic && activeReplyTarget && <button type="button" title="Cancel reply" aria-label="Cancel reply" onClick={() => { setReplyTargetId(null); setComposerDetailsOpen(false) }}><X size={14} /></button>}
            </span>
          </div>
          {(composerDetailsOpen || newTopic || showCopies) && <div className="composer-envelope">
            <div className="composer-recipient-row">
              <span className="field-label">To</span>
              <AddressAvatar className="recipient-mini" address={activeConversation.address} initials={activeConversation.initials} avatarURL={activeConversation.avatarURL} />
              <span className="recipient-value"><strong>{composerDraftRecipients.map(recipient => recipient.name).join(', ')}</strong><small>{composerDraftRecipients.map(recipient => recipient.address).join(', ')}</small></span>
              <button className="copy-toggle" type="button" onClick={() => setShowCopies(value => !value)}>Cc / Bcc</button>
            </div>
            {showCopies && (
              <div className="copy-fields">
                <label><span>Cc</span><input value={composerCc} onChange={event => setComposerCc(event.target.value)} onBlur={() => setComposerCc(normalizeAddressField(composerCc))} placeholder="first@example.com, second@example.com" aria-describedby="composer-copy-hint" aria-invalid={Boolean(composerEnvelopeError)} spellCheck={false} /></label>
                <label><span>Bcc</span><input value={composerBcc} onChange={event => setComposerBcc(event.target.value)} onBlur={() => setComposerBcc(normalizeAddressField(composerBcc))} placeholder="first@example.com, second@example.com" aria-describedby="composer-copy-hint" aria-invalid={Boolean(composerEnvelopeError)} spellCheck={false} /></label>
                <small className="copy-field-hint" id="composer-copy-hint">Separate multiple addresses with commas.</small>
                {composerEnvelopeError && <small className="recipient-error">{composerEnvelopeError}</small>}
              </div>
            )}
            <div className="composer-subject-row">
              <span className="field-label">Subject</span>
              {newTopic
                ? <input autoFocus maxLength={998} value={newSubject} onChange={event => setNewSubject(event.target.value)} placeholder="Enter a subject" aria-label="New subject" />
                : <strong>{replySubject}</strong>}
              <button type="button" onClick={() => { setNewTopic(value => !value); setNewSubject('') }}>{newTopic ? 'Use current topic' : 'New topic'}</button>
            </div>
            {!newTopic && <div className="composer-options">
              <CustomSelect className="reply-mode" placement="top" label="Reply action" value={composeMode} options={[
                { value: 'reply', label: 'Reply', icon: <Reply size={15} /> },
                { value: 'reply-all', label: 'Reply all', icon: <ReplyAll size={15} /> },
                { value: 'forward', label: 'Forward', icon: <Forward size={15} /> },
              ]} onChange={value => {
                  if (value === 'forward') {
                    if (activeReplyTarget) forwardMessage(activeReplyTarget)
                    return
                  }
                  setComposeMode(value as 'reply' | 'reply-all')
                }} />
            </div>}
          </div>}
          <RichTextEditor text={composerText} html={composerHTML} onChange={changeDraft} placeholder="Write your email…" label="Write your email" initialHeight={96} maxHeight={520} toolbar={formattingOpen}
            attachments={composerAttachments} insertImage={composerInsertImage} onImageInserted={() => setComposerInsertImage(null)}
            toolbarEnd={<button className="rich-attach" type="button" disabled={composerUploading || Boolean(pendingSend)} onClick={() => composerImageInput.current?.click()}><ImageIcon size={16} /> Insert image</button>} />
          <AttachmentChips items={composerAttachments} disabled={composerUploading || Boolean(pendingSend)} onRemove={removeComposerAttachment} />
          <input ref={composerFileInput} className="file-input" type="file" multiple onChange={event => void uploadSelectedFiles('composer', event.target.files)} />
          <input ref={composerImageInput} className="file-input" type="file" accept="image/*" onChange={event => void uploadSelectedFiles('composer', event.target.files, true)} />
          <div className="composer-toolbar">
            <div className="attachment-actions">
              <button type="button" disabled={composerUploading || Boolean(pendingSend)} onClick={() => composerFileInput.current?.click()}><Paperclip size={17} /><span>{composerUploading ? 'Uploading…' : 'Attach file'}</span></button>
              <button type="button" className={formattingOpen ? 'active' : ''} onClick={() => setFormattingOpen(value => !value)}><Bold size={16} /><span>Format</span></button>
              <AIButton label="Help me write" />
            </div>
            <div className="send-controls">
              <CustomSelect className="sending-account" placement="top" label="Sending account" value={composerAccount} onChange={setComposerAccount} options={accounts.map(item => ({ value: item.id, label: item.name, detail: item.address, icon: <AddressAvatar className="sending-account-avatar" address={item.address} initials={item.letter} avatarURL={item.avatarURL} /> }))} />
              <button className="send-button" type="submit" disabled={composerUploading || Boolean(pendingSend) || (!newTopic && !activeReplyTarget) || (hasMailbox && !conversationQuery.data) || composerDraftRecipients.length === 0 || Boolean(composerEnvelopeError) || !composerText.trim() || (newTopic && !newSubject.trim())}><Send size={17} /><span>{pendingSend ? 'Waiting…' : 'Review & send'}</span></button>
            </div>
          </div>
        </form>
      </section>

      {originalMessage && (
        <div className="modal-backdrop" role="presentation">
          <section className="original-dialog" role="dialog" aria-modal="true" aria-labelledby="original-dialog-title">
            <header>
              <div><h2 id="original-dialog-title">Original message</h2><p>Raw email source from the provider.</p></div>
              <IconButton label="Close original message" onClick={() => setOriginalMessage(null)}><X size={19} /></IconButton>
            </header>
            <pre>{originalMessage.source}</pre>
            <footer><button className="secondary-button" type="button" onClick={() => setOriginalMessage(null)}>Close</button></footer>
          </section>
        </div>
      )}

      {accountSettingsOpen && (
        <div className="modal-backdrop" role="presentation">
          <section className="account-dialog settings-dialog" role="dialog" aria-modal="true" aria-labelledby="account-dialog-title">
            <header>
              <div><h2 id="account-dialog-title">Settings</h2><p>Control the interface, accounts, folders, notifications, and privacy.</p></div>
              <IconButton label="Close settings" disabled={Boolean(accountAction)} onClick={() => { setAccountSettingsOpen(false); setSignatureAccountId(null) }}><X size={19} /></IconButton>
            </header>
            <div className="settings-layout">
              <nav className="settings-nav" aria-label="Settings sections">
                <button className={settingsSection === 'appearance' ? 'selected' : ''} type="button" onClick={() => setSettingsSection('appearance')}><Settings size={16} /> Appearance</button>
                <button className={settingsSection === 'reading' ? 'selected' : ''} type="button" onClick={() => setSettingsSection('reading')}><MailCheck size={16} /> Reading</button>
                <button className={settingsSection === 'accounts' ? 'selected' : ''} type="button" onClick={() => setSettingsSection('accounts')}><AtSign size={16} /> Accounts</button>
                <button className={settingsSection === 'composer' ? 'selected' : ''} type="button" onClick={() => setSettingsSection('composer')}><Send size={16} /> Composer</button>
                <button className={settingsSection === 'folders' ? 'selected' : ''} type="button" onClick={() => setSettingsSection('folders')}><Folder size={16} /> Folders</button>
                <button className={settingsSection === 'notifications' ? 'selected' : ''} type="button" onClick={() => setSettingsSection('notifications')}><Bell size={16} /> Notifications</button>
                <button className={settingsSection === 'language' ? 'selected' : ''} type="button" onClick={() => setSettingsSection('language')}><Languages size={16} /> Language</button>
                <button className={settingsSection === 'application' ? 'selected' : ''} type="button" onClick={() => setSettingsSection('application')}><Download size={16} /> Application</button>
                <button className={settingsSection === 'security' ? 'selected' : ''} type="button" onClick={() => setSettingsSection('security')}><ShieldAlert size={16} /> Privacy</button>
              </nav>
              <div className="settings-content">
                <div className="settings-pane" key={settingsSection}>
                {settingsSection === 'appearance' && <>
                  <section className="settings-section">
                    <header><h3>Appearance</h3><p>These preferences apply to this browser.</p></header>
                    <div className="settings-preference"><span>Theme</span><div className="settings-choice" role="group" aria-label="Theme">
                      {(['system', 'light', 'dark'] as ThemePreference[]).map(theme => <button className={themePreference === theme ? 'selected' : ''} type="button" aria-pressed={themePreference === theme} key={theme} onClick={() => setThemePreference(theme)}>{theme === 'system' ? 'System' : theme === 'light' ? 'Light' : 'Dark'}</button>)}
                    </div></div>
                    <div className="settings-preference"><span>Accent color</span><CustomSelect className="accent-select" label="Accent color" value={accentPreference} options={accentOptions.map(accent => ({ value: accent.id, label: accent.label, color: accent.color }))} onChange={value => setAccentPreference(value as AccentPreference)} /></div>
                    <div className="settings-preference"><span>Conversation density</span><div className="settings-choice" role="group" aria-label="Conversation density">
                      {(['compact', 'comfortable'] as DensityPreference[]).map(density => <button className={densityPreference === density ? 'selected' : ''} type="button" aria-pressed={densityPreference === density} key={density} onClick={() => setDensityPreference(density)}>{density === 'compact' ? 'Compact' : 'Comfortable'}</button>)}
                    </div></div>
                    <label className="settings-toggle"><span><strong>Message previews</strong><small>Show the latest message under each conversation.</small></span><input type="checkbox" checked={showConversationPreviews} onChange={event => setShowConversationPreviews(event.target.checked)} /></label>
                  </section>
                </>}

                {settingsSection === 'reading' && <section className="settings-section">
                  <header><h3>Reading</h3><p>Choose when an unread message becomes read on this browser.</p></header>
                  <div className="settings-preference"><span>Mark as read automatically</span><div className="settings-choice" role="group" aria-label="Automatic read delay">
                    {(['off', '1', '3', '5', '10'] as AutoReadPreference[]).map(delay => <button className={autoReadDelay === delay ? 'selected' : ''} type="button" aria-pressed={autoReadDelay === delay} key={delay} onClick={() => setAutoReadDelay(delay)}>{delay === 'off' ? 'Off' : `${delay}s`}</button>)}
                  </div></div>
                  <p className="settings-note">The timer runs only while at least 60% of a message is visible and Kern is in the foreground.</p>
                </section>}

                {settingsSection === 'accounts' && <section className="settings-section account-settings-section">
                  <header className="account-settings-header"><div><h3>Email accounts</h3><p>Manage synchronization, signatures, and the default sender.</p></div><div className="settings-account-connect"><button className="secondary-button" type="button" disabled={Boolean(accountAction)} onClick={connectMicrosoftAccount}><Plus size={16} /> Add Outlook</button><button className="secondary-button" type="button" disabled={Boolean(accountAction)} onClick={connectGoogleAccount}><Plus size={16} /> Add Google</button></div></header>
                  <div className="account-list">
                    {accounts.map(account => (
                      <div className="account-entry" key={account.id}>
                        <article className="account-item">
                          <AddressAvatar className="settings-account-avatar" address={account.address} initials={account.letter} avatarURL={account.avatarURL} />
                          <div className="account-identity"><strong>{account.name}</strong><span>{account.address}</span><small className={account.syncError ? 'account-sync-error' : ''}>{account.syncError ? 'Synchronization needs attention' : account.historyComplete === false ? 'Importing mail history…' : formatSyncTime(account.lastSyncAt)}</small></div>
                          <div className="account-item-actions">
                            {account.defaultSender
                              ? <span className="default-account"><Check size={14} /> Default sender</span>
                              : <button type="button" disabled={Boolean(accountAction)} onClick={() => void setDefaultAccount(account.id)}>Make default</button>}
                            <button type="button" disabled={Boolean(accountAction)} onClick={() => editAccountSignature(account)}><Pencil size={14} /> Signature</button>
                            <IconButton label={`Synchronize ${account.address}`} disabled={Boolean(accountAction)} onClick={() => void synchronizeAccount(account.id)}><RefreshCw className={accountAction === `sync:${account.id}` ? 'rotating' : ''} size={17} /></IconButton>
                            <IconButton className="account-delete danger-action" label={`Disconnect ${account.address}`} disabled={Boolean(accountAction) || accounts.length === 1} onClick={() => requestAccountDisconnect(account)}><Trash2 size={17} /></IconButton>
                          </div>
                        </article>
                        {signatureAccountId === account.id && <div className="account-signature-editor">
                          <label><span>Sending signature</span><textarea autoFocus maxLength={10_000} value={signatureDraft} onChange={event => setSignatureDraft(event.target.value)} placeholder="Name, role, and contact details" /></label>
                          <small>The signature appears in the send review. Kern keeps it outside the draft.</small>
                          <div><button className="secondary-button" type="button" disabled={Boolean(accountAction)} onClick={() => setSignatureAccountId(null)}>Cancel</button><button className="confirm-send" type="button" disabled={Boolean(accountAction)} onClick={() => void saveAccountSignature()}>Save signature</button></div>
                        </div>}
                      </div>
                    ))}
                  </div>
                  {accounts.length === 1 && <p className="account-guard"><Info size={15} /> Keep this account connected so that you can sign in again.</p>}
                  {accountNotice && <p className="account-notice" role="status">{accountNotice}</p>}
                </section>}

                {settingsSection === 'composer' && <section className="settings-section">
                  <header><h3>Writing and sending</h3><p>Choose how reply shortcuts work and how long Kern keeps a message available to undo.</p></header>
                  <div className="settings-preference"><span>Default reply action</span><div className="settings-choice" role="group" aria-label="Default reply action">
                    {(['reply', 'reply-all'] as ReplyPreference[]).map(action => <button className={defaultReplyAction === action ? 'selected' : ''} type="button" aria-pressed={defaultReplyAction === action} key={action} onClick={() => setDefaultReplyAction(action)}>{action === 'reply' ? 'Reply' : 'Reply all'}</button>)}
                  </div></div>
                  <div className="settings-preference"><span>Undo send</span><div className="settings-choice" role="group" aria-label="Undo send delay">
                    {(['5', '10', '30', '60'] as SendDelayPreference[]).map(seconds => <button className={sendDelay === seconds ? 'selected' : ''} type="button" aria-pressed={sendDelay === seconds} key={seconds} onClick={() => setSendDelay(seconds)}>{seconds}s</button>)}
                  </div></div>
                </section>}

                {settingsSection === 'folders' && <section className="settings-section">
                  <header><h3>Folders</h3><p>Create folders and change the automatic rules that organize conversations.</p></header>
                  <div className="settings-preference"><span>{customFolders.length} custom {customFolders.length === 1 ? 'folder' : 'folders'}</span><button className="secondary-button" type="button" onClick={() => { setAccountSettingsOpen(false); openFolderManager('settings') }}><Folder size={15} /> Manage folders</button></div>
                </section>}

                {settingsSection === 'notifications' && <section className="settings-section">
                  <header><h3>Notifications</h3><p>Receive new mail alerts on this device. Muted conversations do not trigger alerts.</p></header>
                  <div className="notification-setting" aria-label="New mail notifications">
                    <span>{pushStatus === 'enabled' ? <Bell size={17} /> : <BellOff size={17} />}</span>
                    <div><strong>Browser notifications</strong><small>{pushStatusText[pushStatus]}</small></div>
                    {pushStatus === 'enabled'
                      ? <button type="button" disabled={pushAction || Boolean(mailboxQuery.data?.offline)} onClick={() => void disablePushNotifications()}>{pushAction ? 'Saving…' : 'Turn off'}</button>
                      : pushStatus === 'disabled'
                        ? <button type="button" disabled={pushAction || Boolean(mailboxQuery.data?.offline)} onClick={() => void enablePushNotifications()}>{pushAction ? 'Enabling…' : 'Enable'}</button>
                        : null}
                  </div>
                  {pushStatus === 'unavailable' && <p className="settings-note">Notifications are not configured on this server. Mail still updates while Kern is open.</p>}
                </section>}

                {settingsSection === 'language' && <section className="settings-section">
                  <header><h3>Language</h3><p>Choose the language used when you translate a message.</p></header>
                  <div className="settings-preference"><span>Default translation</span><CustomSelect className="accent-select" label="Default translation language" value={translationTarget} options={supportedTranslationLanguages.map(language => ({ value: language, label: translationTargetName(language) }))} onChange={changeTranslationTarget} /></div>
                </section>}

                {settingsSection === 'application' && <section className="settings-section">
                  <header><h3>Application</h3><p>Install Kern in its own window with an app icon and desktop notifications.</p></header>
                  <div className="settings-preference"><span>Desktop app</span>{appInstalled
                    ? <strong className="settings-status"><Check size={15} /> Installed</strong>
                    : installPrompt
                      ? <button className="secondary-button" type="button" onClick={() => void installDesktopApp()}><Download size={15} /> Install Kern</button>
                      : <span className="settings-help">Use “Install app” in the browser menu when it is available.</span>}</div>
                </section>}

                {settingsSection === 'security' && <>
                  <section className="settings-section">
                    <header><h3>Privacy and storage</h3><p>Control external message content and mail copies stored on this device.</p></header>
                    <div className="settings-preference"><span>External images</span><div className="settings-choice" role="group" aria-label="External images">
                      {(['ask', 'always'] as RemoteImagePreference[]).map(preference => <button className={remoteImagePreference === preference ? 'selected' : ''} type="button" aria-pressed={remoteImagePreference === preference} key={preference} onClick={() => setRemoteImagePreference(preference)}>{preference === 'ask' ? 'Ask first' : 'Always load'}</button>)}
                    </div></div>
                    <div className="settings-preference"><span>Reading cache</span><button className="secondary-button" type="button" disabled={Boolean(accountAction)} onClick={() => void clearCachedMail()}>{accountAction === 'clear-cache' ? 'Clearing…' : 'Clear saved mail'}</button></div>
                    {settingsNotice && <p className="account-notice" role="status">{settingsNotice}</p>}
                  </section>
                  <section className="settings-section">
                    <header><h3>Active sessions</h3><p>Sign out a device that you no longer use.</p></header>
                    <div className="session-settings">
                      {mailboxQuery.data?.offline
                        ? <p>Connect to manage signed-in devices.</p>
                        : sessionsQuery.isLoading
                          ? <p>Loading sessions…</p>
                          : sessionsQuery.isError
                            ? <p>Sessions are unavailable.</p>
                            : sessionsQuery.data?.map(session => <div className="session-row" key={session.id}>
                              <span><strong>{session.deviceName}</strong><small>{formatSessionTime(session.createdAt)}{session.current ? ' · This device' : ''}</small></span>
                              <button className="danger-action" type="button" disabled={Boolean(sessionAction)} onClick={() => requestSessionRevocation(session.id, session.current)}>{sessionAction === session.id ? 'Signing out…' : 'Sign out'}</button>
                            </div>)}
                    </div>
                  </section>
                </>}
                </div>
              </div>
            </div>
            <footer><button className="secondary-button" type="button" disabled={Boolean(accountAction)} onClick={() => { setAccountSettingsOpen(false); setSignatureAccountId(null) }}>Close</button></footer>
          </section>
        </div>
      )}

      {confirmation && (
        <div className="modal-backdrop confirmation-backdrop" role="presentation">
          <section className="confirmation-dialog" role="alertdialog" aria-modal="true" aria-labelledby="confirmation-title" aria-describedby="confirmation-message">
            <header><span><ShieldAlert size={19} /></span><div><h2 id="confirmation-title">{confirmation.title}</h2><p id="confirmation-message">{confirmation.message}</p></div></header>
            <footer><button className="secondary-button" type="button" onClick={() => setConfirmation(null)}>Cancel</button><button className="danger-button" type="button" onClick={() => { const action = confirmation.action; setConfirmation(null); void action() }}>{confirmation.confirmLabel}</button></footer>
          </section>
        </div>
      )}

      {newFolderOpen && (
        <div className="modal-backdrop" role="presentation">
          <form className="new-folder-dialog" role="dialog" aria-modal="true" aria-labelledby="new-folder-title" onSubmit={saveFolder}>
            <header><div><h2 id="new-folder-title">{editingFolderId ? 'Edit folder' : 'New folder'}</h2><p>{editingFolderId ? 'Change which conversations belong here.' : 'Create a filtered place for conversations.'}</p></div><IconButton label="Close folder editor" onClick={() => { setNewFolderOpen(false); setEditingFolderId(null) }}><X size={19} /></IconButton></header>
            <label className="folder-name-field"><span>Name</span><input autoFocus required disabled={Boolean(editingFolderId && mailboxQuery.data?.folders.find(folder => folder.id === editingFolderId)?.system)} maxLength={60} value={folderDraft.name} onChange={event => setFolderDraft(draft => ({ ...draft, name: event.target.value }))} placeholder="Folder name" /></label>
            <fieldset className="folder-icon-picker">
              <legend>Icon</legend>
              <div className="folder-icon-grid">
                {folderIconOptions.map(option => {
                  const Icon = option.icon
                  return <button key={option.id} className={folderDraft.iconId === option.id ? 'selected' : ''} type="button" disabled={Boolean(editingFolderId && mailboxQuery.data?.folders.find(folder => folder.id === editingFolderId)?.system)} title={option.label} aria-label={option.label} aria-pressed={folderDraft.iconId === option.id} onClick={() => setFolderDraft(draft => ({ ...draft, iconId: option.id }))}><Icon size={19} /></button>
                })}
              </div>
            </fieldset>
            <section className="folder-rules" aria-label="Folder rules">
              <header><span>Automatic rules <small>optional</small></span><div className="folder-rule-actions"><AIButton label="Create with AI" /><button type="button" onClick={() => setFolderDraft(draft => ({ ...draft, rules: [...draft.rules, { id: `${Date.now()}-${draft.rules.length}`, field: 'sender_domain', value: '', exclude: false }] }))}><Plus size={14} /> Add condition</button></div></header>
              <p className="folder-rule-help">Include conditions add matching conversations. Exclude conditions remove matches. Manual folder choices always take priority.</p>
              {folderDraft.rules.length === 0 && <div className="folder-rule-empty">No automatic rules. Add conversations to this folder yourself.</div>}
              {folderDraft.rules.map(rule => {
                const option = folderRuleOptions.find(item => item.field === rule.field) ?? folderRuleOptions[0]
                return (
                  <div className="folder-rule-row" key={rule.id}>
                    <CustomSelect className="folder-rule-select" label="Rule result" value={rule.exclude ? 'exclude' : 'include'} options={[{ value: 'include', label: 'Include when' }, { value: 'exclude', label: 'Exclude when' }]} onChange={value => setFolderDraft(draft => ({ ...draft, rules: draft.rules.map(item => item.id === rule.id ? { ...item, exclude: value === 'exclude' } : item) }))} />
                    <CustomSelect className="folder-rule-select" label="Rule field" value={rule.field} options={folderRuleOptions.map(item => ({ value: item.field, label: item.label }))} onChange={value => {
                      const field = value
                      setFolderDraft(draft => ({ ...draft, rules: draft.rules.map(item => item.id === rule.id ? { ...item, field, value: defaultFolderRuleValue(field, accounts) } : item) }))
                    }} />
                    {booleanFolderRuleFields.has(rule.field)
                      ? <CustomSelect className="folder-rule-select" label="Rule value" value={rule.value || 'true'} options={[{ value: 'true', label: 'Yes' }, { value: 'false', label: 'No' }]} onChange={value => setFolderDraft(draft => ({ ...draft, rules: draft.rules.map(item => item.id === rule.id ? { ...item, value } : item) }))} />
                      : rule.field === 'account'
                        ? <CustomSelect className="folder-rule-select" label="Rule value" value={rule.value} options={accounts.map(account => ({ value: account.id, label: account.name, detail: account.address }))} onChange={value => setFolderDraft(draft => ({ ...draft, rules: draft.rules.map(item => item.id === rule.id ? { ...item, value } : item) }))} />
                        : rule.field === 'message_category'
                          ? <CustomSelect className="folder-rule-select" label="Rule value" value={rule.value || 'promotions'} options={['promotions', 'updates', 'social', 'forums'].map(value => ({ value, label: value[0].toUpperCase() + value.slice(1) }))} onChange={value => setFolderDraft(draft => ({ ...draft, rules: draft.rules.map(item => item.id === rule.id ? { ...item, value } : item) }))} />
                          : <input aria-label="Rule value" aria-invalid={!rule.value.trim()} maxLength={320} value={rule.value} placeholder={option.placeholder} onChange={event => setFolderDraft(draft => ({ ...draft, rules: draft.rules.map(item => item.id === rule.id ? { ...item, value: event.target.value } : item) }))} />}
                    <button className="folder-rule-remove" type="button" aria-label="Remove rule" onClick={() => setFolderDraft(draft => ({ ...draft, rules: draft.rules.filter(item => item.id !== rule.id) }))}><X size={15} /></button>
                  </div>
                )
              })}
              {folderDraft.rules.some(rule => !rule.value.trim()) && <small className="folder-rule-error">Enter a value for each condition.</small>}
            </section>
            {!editingFolderId && activeConversation.id && <label className="folder-current"><input type="checkbox" checked={folderDraft.addCurrent} onChange={event => setFolderDraft(draft => ({ ...draft, addCurrent: event.target.checked }))} /><span>Add {activeConversation.name} to this folder</span></label>}
            <footer><button className="secondary-button" type="button" onClick={() => { setNewFolderOpen(false); setEditingFolderId(null) }}>Cancel</button><button className="confirm-send" type="submit" disabled={!folderDraftValid}>{editingFolderId ? <Pencil size={16} /> : <FolderPlus size={16} />} {editingFolderId ? 'Save filter' : 'Create folder'}</button></footer>
          </form>
        </div>
      )}

      {folderManagerMode && (
        <div className="modal-backdrop" role="presentation">
          <section className="folder-manager" role="dialog" aria-modal="true" aria-labelledby="folder-manager-title">
            <header><div><h2 id="folder-manager-title">{folderManagerMode === 'settings' ? 'Folders' : 'Conversation folders'}</h2><p>{folderManagerMode === 'settings' ? 'Create folders and edit their automatic rules.' : 'One conversation can appear in more than one folder.'}</p></div><IconButton label="Close folder manager" onClick={() => setFolderManagerMode(null)}><X size={19} /></IconButton></header>
            <div className="folder-manager-list">
              {allFolderItems.filter(folder => !['all', 'unread'].includes(folder.id)).map(folder => {
                const Icon = folder.icon
                const selected = folderSelection.includes(folder.id)
                return <div className="folder-manager-row" key={folder.id}>{folderManagerMode === 'conversation'
                  ? <label><input type="checkbox" checked={selected} onChange={() => setFolderSelection(items => selected ? items.filter(id => id !== folder.id) : [...items, folder.id])} /><Icon size={17} /><span>{folder.label}</span>{selected && <Check size={16} />}</label>
                  : <div className="folder-manager-label"><Icon size={17} /><span>{folder.label}</span></div>}{!fixedFolderIds.has(folder.id) && <button className="folder-edit-button" type="button" aria-label={`Edit ${folder.label} filter`} title="Edit filter" onClick={() => openFolderEditor(folder.id)}><Pencil size={15} /></button>}</div>
              })}
            </div>
            <footer><button className="secondary-button" type="button" onClick={() => { setFolderManagerMode(null); openNewFolder() }}><FolderPlus size={15} /> New folder</button>{folderManagerMode === 'conversation' ? <button className="confirm-send" type="button" onClick={saveConversationFolders}>Save folders</button> : <button className="secondary-button" type="button" onClick={() => setFolderManagerMode(null)}>Close</button>}</footer>
          </section>
        </div>
      )}

      {newMailOpen && (
        <div className="modal-backdrop" role="presentation">
          <form className="new-mail-dialog" role="dialog" aria-modal="true" aria-labelledby="new-mail-title" onSubmit={requestNewMail}>
            <header>
              <div><h2 id="new-mail-title">New email</h2><p>Add an address or select a recent contact.</p></div>
              <IconButton label="Close new email" disabled={newMailUploading} onClick={() => setNewMailOpen(false)}><X size={19} /></IconButton>
            </header>
            <div className="new-mail-fields">
              <div className="new-recipient-field">
                <label htmlFor="new-mail-recipient">To</label>
                <div className="recipient-input-shell">
                  <AtSign size={17} />
                  <div className="recipient-entry">
                    {newMail.recipients.map(recipient => <span className="recipient-chip" key={recipient.address}><strong>{recipient.name}</strong><small>{recipient.address}</small><button type="button" aria-label={`Remove ${recipient.name}`} onClick={() => removeRecipient(recipient.address)}><X size={13} /></button></span>)}
                    <input
                      id="new-mail-recipient"
                      autoFocus
                      maxLength={320}
                      value={newMail.recipientQuery}
                      onChange={event => { const value = event.target.value; setNewMail(draft => ({ ...draft, recipientQuery: value })); setRecipientMenuOpen(Boolean(value.trim())) }}
                      onBlur={() => window.setTimeout(() => setRecipientMenuOpen(false), 100)}
                      onKeyDown={event => { if ((event.key === 'Enter' || event.key === ',') && recipientQueryIsValid) { event.preventDefault(); addTypedRecipient() } }}
                      placeholder={newMail.recipients.length ? 'Add another recipient' : 'Name or email address'}
                      aria-label="Recipient"
                    />
                  </div>
                  <button className="new-mail-copy-toggle" type="button" onClick={() => setNewMailCopiesOpen(value => !value)} aria-expanded={newMailCopiesOpen}>Cc / Bcc</button>
                </div>
                {recipientMenuOpen && Boolean(newMail.recipientQuery.trim()) && (
                  <div className="recipient-suggestions">
                    {recipientSuggestions.map(conversation => (
                      <button key={conversation.id} type="button" onMouseDown={event => event.preventDefault()} onClick={() => selectNewRecipient(conversation)}>
                        <Avatar conversation={conversation} size="small" />
                        <span><strong>{conversation.name}</strong><small>{conversation.address}</small></span>
                        <span className="account-label">{accounts.find(item => item.id === conversation.account)?.name ?? conversation.account}</span>
                      </button>
                    ))}
                    {recipientQueryIsValid
                      ? <button className="address-check valid" type="button" onMouseDown={event => event.preventDefault()} onClick={addTypedRecipient}><Check size={16} /><span>Add {newMail.recipientQuery.trim()}</span></button>
                      : recipientSuggestions.length === 0 && <div className="address-check"><Info size={16} /><span>Enter a complete email address.</span></div>}
                  </div>
                )}
              </div>
              {newMailCopiesOpen && <div className="new-copy-fields">
                <label><span>Cc</span><input value={newMail.cc} onChange={event => setNewMail(draft => ({ ...draft, cc: event.target.value }))} onBlur={() => setNewMail(draft => ({ ...draft, cc: normalizeAddressField(draft.cc) }))} placeholder="first@example.com, second@example.com" aria-describedby="new-mail-copy-hint" aria-invalid={Boolean(newMailEnvelopeError)} spellCheck={false} /></label>
                <label><span>Bcc</span><input value={newMail.bcc} onChange={event => setNewMail(draft => ({ ...draft, bcc: event.target.value }))} onBlur={() => setNewMail(draft => ({ ...draft, bcc: normalizeAddressField(draft.bcc) }))} placeholder="first@example.com, second@example.com" aria-describedby="new-mail-copy-hint" aria-invalid={Boolean(newMailEnvelopeError)} spellCheck={false} /></label>
                <small className="copy-field-hint" id="new-mail-copy-hint">Separate multiple addresses with commas.</small>
                {newMailEnvelopeError && <small className="recipient-error">{newMailEnvelopeError}</small>}
              </div>}
              <label className="new-subject-field"><span>Subject</span><input maxLength={998} value={newMail.subject} onChange={event => setNewMail(draft => ({ ...draft, subject: event.target.value }))} placeholder="Email subject" /></label>
            </div>
            <RichTextEditor
              text={newMail.body}
              html={newMail.html}
              onChange={(body, html) => setNewMail(draft => ({ ...draft, body, html }))}
              placeholder="Write your email…"
              label="Email message"
              initialHeight={210}
              maxHeight={560}
              toolbar
              attachments={newMail.attachments}
              insertImage={newMailInsertImage}
              onImageInserted={() => setNewMailInsertImage(null)}
              toolbarEnd={<>
                <AIButton label="Help me write" className="rich-attach" />
                <button className="rich-attach" type="button" disabled={newMailUploading} onClick={() => newMailFileInput.current?.click()}><Paperclip size={16} /> {newMailUploading ? 'Uploading…' : 'Attach file'}</button>
                <button className="rich-attach" type="button" disabled={newMailUploading} onClick={() => newMailImageInput.current?.click()}><ImageIcon size={16} /> Insert image</button>
              </>}
            />
            <AttachmentChips items={newMail.attachments} disabled={newMailUploading} onRemove={removeNewMailAttachment} />
            <input ref={newMailFileInput} className="file-input" type="file" multiple onChange={event => void uploadSelectedFiles('new-mail', event.target.files)} />
            <input ref={newMailImageInput} className="file-input" type="file" accept="image/*" onChange={event => void uploadSelectedFiles('new-mail', event.target.files, true)} />
            <footer>
              <CustomSelect className="sending-account" placement="top" label="Sending account" value={newMail.account} onChange={value => setNewMail(draft => ({ ...draft, account: value as AccountId }))} options={accounts.map(item => ({ value: item.id, label: item.name, detail: item.address, icon: <AddressAvatar className="sending-account-avatar" address={item.address} initials={item.letter} avatarURL={item.avatarURL} /> }))} />
              <div><button className="secondary-button" type="button" disabled={newMailUploading} onClick={() => setNewMailOpen(false)}>Cancel</button><button className="confirm-send" type="submit" disabled={newMailUploading || newMail.recipients.length === 0 || Boolean(newMail.recipientQuery.trim()) || Boolean(newMailEnvelopeError) || !newMail.subject.trim() || !newMail.body.trim() || Boolean(pendingSend)}><Send size={16} /> Review email</button></div>
            </footer>
          </form>
        </div>
      )}

      {sendReview && reviewConversation && (
        <div className="modal-backdrop" role="presentation">
          <section className="send-review" role="dialog" aria-modal="true" aria-labelledby="send-review-title">
            <header>
              <div><h2 id="send-review-title">Review email</h2><p>Check the recipient and content before sending.</p></div>
              <IconButton label="Close review" onClick={closeSendReview}><X size={19} /></IconButton>
            </header>
            <div className="review-addresses">
              <div><span>From</span><strong>{sendReview.message.address}</strong></div>
              <div><span>To</span><strong>{sendReview.recipients?.map(recipient => `${recipient.name} <${recipient.address}>`).join(', ') ?? `${reviewConversation.name} <${reviewConversation.address}>`}</strong></div>
              {Boolean(sendReview.cc?.length) && <div><span>Cc</span><strong>{sendReview.cc?.map(recipient => `${recipient.name} <${recipient.address}>`).join(', ')}</strong></div>}
              {Boolean(sendReview.bcc?.length) && <div><span>Bcc</span><strong>{sendReview.bcc?.map(recipient => `${recipient.name} <${recipient.address}>`).join(', ')}</strong></div>}
              <div><span>Subject</span><strong>{sendReview.message.topic}</strong></div>
            </div>
            <div className="review-message">
              {sendReview.message.html
                ? <div className="message-html" onClick={openRichLink} dangerouslySetInnerHTML={{ __html: hydrateInlineImages(sendReview.message.html, sendReview.attachments) }} />
                : sendReview.message.body.map((paragraph, index) => <p key={index}>{paragraph}</p>)}
              {reviewAccount?.signature && <div className="review-signature"><span>--</span>{reviewAccount.signatureHTML
                ? <div className="message-html" onClick={openRichLink} dangerouslySetInnerHTML={{ __html: reviewAccount.signatureHTML }} />
                : <p>{reviewAccount.signature}</p>}</div>}
            </div>
            {sendReview.attachments.length > 0 && <div className="review-attachments">
              {sendReview.attachments.map(attachment => <span key={attachment.id ?? attachment.name}><Paperclip size={14} /><strong>{attachment.name}</strong><small>{attachment.size}</small></span>)}
            </div>}
            <footer>
              <span><RotateCcw size={15} /> You can undo for 10 seconds after sending.</span>
              <div><button className="secondary-button" type="button" onClick={closeSendReview} disabled={sendSubmitting}>Continue editing</button><button className="confirm-send" type="button" onClick={() => void confirmSend()} disabled={sendSubmitting}><Send size={16} /> {sendSubmitting ? 'Queueing…' : 'Send email'}</button></div>
            </footer>
          </section>
        </div>
      )}

      {pendingSend && pendingConversation && (
        <div className="undo-send" role="status" style={{ '--undo-progress': Math.min(1, pendingSeconds / 10) } as React.CSSProperties}>
          <span className="undo-icon"><strong>{pendingSeconds}</strong><small>s</small></span>
          <span><strong>Undo send · {pendingSeconds}s</strong><small>To {pendingConversation.name} · {pendingSend.message.topic}</small></span>
          <button type="button" onClick={() => void undoSend()} disabled={sendCanceling}><RotateCcw size={16} /> {sendCanceling ? 'Canceling…' : 'Undo send'}</button>
          <i className="undo-progress" aria-hidden="true" />
        </div>
      )}

      {syncError && (
        <div className="service-error" role="alert">
          <span>{syncError}</span>
          <button type="button" onClick={() => setSyncError(null)} aria-label="Dismiss error"><X size={15} /></button>
        </div>
      )}
      {searchOpen && <MailSearch query={searchQuery} onQuery={setSearchQuery} results={searchMatches}
        loading={Boolean(searchQuery.trim()) && (debouncedSearch !== searchQuery.trim() || searchResultsQuery.isFetching)}
        error={searchResultsQuery.isError ? apiErrorMessage(searchResultsQuery.error) : undefined}
        hasMore={Boolean(searchQuery.trim()) && Boolean(searchResultsQuery.hasNextPage)}
        onLoadMore={() => void searchResultsQuery.fetchNextPage()} offline={Boolean(mailboxQuery.data?.offline) || !hasMailbox}
        onClose={() => setSearchOpen(false)} onSelect={id => {
          const result = searchMatches.find(item => item.id === id)
          if (!result) return
          searchSelectedID.current = id
          setActiveFolder(result.spam ? 'spam' : result.archived ? 'archive' : 'all')
          selectConversation(id, result)
          setSearchOpen(false)
        }} />}
      {topicSpotlightOpen && <TopicSpotlight sender={activeConversation.name} topics={topicOptions} active={selectedTopic}
        onClose={() => setTopicSpotlightOpen(false)} onSelect={selectTopic} />}
    </main>
  )
}
