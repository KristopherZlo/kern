import { useEffect, useRef, useState } from 'react'
import { LoaderCircle, Search, X } from 'lucide-react'

type Result = { id: string; name: string; address: string; preview: string; time: string; spam?: boolean; archived?: boolean }
export type TopicOption = { id: string; subject: string; count: number; latest: string; kind: 'filter' | 'topic' }

export function MailSearch({ query, onQuery, results, loading, error, hasMore, onLoadMore, onSelect, onClose, offline }: {
  query: string; onQuery: (value: string) => void; results: Result[]; loading: boolean; error?: string
  hasMore: boolean; onLoadMore: () => void; onSelect: (id: string) => void; onClose: () => void; offline: boolean
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const [selected, setSelected] = useState(0)
  const index = Math.min(selected, Math.max(0, results.length - 1))
  useEffect(() => {
    const previous = document.activeElement as HTMLElement | null
    dialog.current?.showModal()
    return () => {
      dialog.current?.close()
      previous?.focus()
    }
  }, [])
  useEffect(() => setSelected(0), [query])
  useEffect(() => {
    dialog.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' })
  }, [index])
  return <dialog ref={dialog} className="mail-search" aria-label="Search mail"
    onCancel={event => { event.preventDefault(); onClose() }}
    onClick={event => { if (event.target === event.currentTarget) onClose() }}>
    <div className="mail-search-input">
      <Search size={21} />
      <input autoFocus role="combobox" aria-label="Search all mail" aria-expanded="true" aria-controls="mail-search-results"
        aria-autocomplete="list" aria-activedescendant={results[index] ? `search-result-${results[index].id}` : undefined}
        placeholder="Search mail" value={query} onChange={event => onQuery(event.target.value)}
        onKeyDown={event => {
          if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
            event.preventDefault()
            if (results.length) setSelected((index + (event.key === 'ArrowDown' ? 1 : -1) + results.length) % results.length)
          } else if (event.key === 'Enter') {
            event.preventDefault()
            if (results[index]) onSelect(results[index].id)
          }
        }} />
      <button type="button" onClick={onClose} aria-label="Close search"><X size={18} /></button>
    </div>
    <div className="mail-search-status" aria-live="polite">
      {error || (loading ? 'Searching…' : query.trim() ? `${results.length}${hasMore ? '+' : ''} conversations` : 'Recent conversations')}
      {offline && ' · Loaded mail on this device'}
    </div>
    <div className="mail-search-results" id="mail-search-results" role="listbox" aria-label="Matching conversations" aria-busy={loading}
      onScroll={event => {
        const list = event.currentTarget
        if (hasMore && !loading && list.scrollHeight - list.scrollTop - list.clientHeight < 140) onLoadMore()
      }}>
      {results.map((result, position) => <button key={result.id} id={`search-result-${result.id}`} type="button" role="option"
        aria-selected={position === index} tabIndex={-1} onMouseMove={() => setSelected(position)} onClick={() => onSelect(result.id)}>
        <span className="mail-search-sender"><strong>{result.name}</strong><time>{result.time}</time></span>
        <span className="mail-search-preview">{result.preview || result.address}</span>
        <span className="mail-search-address">{result.address}{result.spam ? ' · Spam' : result.archived ? ' · Archive' : ''}</span>
      </button>)}
      {hasMore && <div className="page-loader" role="status" aria-label={loading ? 'Loading more results' : undefined}>{loading && <LoaderCircle size={19} />}</div>}
    </div>
    {!loading && !error && results.length === 0 && <p className="mail-search-empty">No matching mail. Try another name or word.</p>}
    <footer><span><kbd>↑</kbd> <kbd>↓</kbd> Navigate</span><span><kbd>Enter</kbd> Open</span><span><kbd>Esc</kbd> Close</span></footer>
  </dialog>
}

export function TopicSpotlight({ sender, topics, active, onSelect, onClose }: {
  sender: string; topics: TopicOption[]; active: string; onSelect: (id: string) => void; onClose: () => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const [query, setQuery] = useState('')
  const [selected, setSelected] = useState(0)
  const results = topics.filter(topic => topic.subject.toLowerCase().includes(query.trim().toLowerCase()))
  const index = Math.min(selected, Math.max(0, results.length - 1))
  useEffect(() => {
    const previous = document.activeElement as HTMLElement | null
    dialog.current?.showModal()
    return () => {
      dialog.current?.close()
      previous?.focus()
    }
  }, [])
  useEffect(() => setSelected(0), [query])
  useEffect(() => {
    dialog.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' })
  }, [index])
  const choose = (id: string) => {
    onSelect(id)
    onClose()
  }
  return <dialog ref={dialog} className="mail-search topic-spotlight" aria-label={`Topics with ${sender}`}
    onCancel={event => { event.preventDefault(); onClose() }}
    onClick={event => { if (event.target === event.currentTarget) onClose() }}>
    <div className="mail-search-input">
      <Search size={21} />
      <input autoFocus role="combobox" aria-label={`Find a topic with ${sender}`} aria-expanded="true" aria-controls="topic-spotlight-results"
        aria-autocomplete="list" aria-activedescendant={results[index] ? `topic-result-${results[index].id}` : undefined}
        placeholder="Search topics" value={query} onChange={event => setQuery(event.target.value)}
        onKeyDown={event => {
          if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
            event.preventDefault()
            if (results.length) setSelected((index + (event.key === 'ArrowDown' ? 1 : -1) + results.length) % results.length)
          } else if (event.key === 'Enter') {
            event.preventDefault()
            if (results[index]) choose(results[index].id)
          }
        }} />
      <button type="button" onClick={onClose} aria-label="Close topics"><X size={18} /></button>
    </div>
    <div className="mail-search-status" aria-live="polite">{results.length} {results.length === 1 ? 'view' : 'views'} for {sender}</div>
    <div className="mail-search-results topic-spotlight-results" id="topic-spotlight-results" role="listbox" aria-label={`Message views and topics with ${sender}`}>
      {results.map((topic, position) => <button key={topic.id} id={`topic-result-${topic.id}`} type="button" role="option"
        className={topic.kind === 'filter' ? `topic-filter-option${topic.id === 'keep' ? ' topic-filter-end' : ''}` : undefined}
        aria-selected={position === index} tabIndex={-1} onMouseMove={() => setSelected(position)} onClick={() => choose(topic.id)}>
        <span className="mail-search-sender"><strong>{topic.subject}</strong><time>{topic.latest}</time></span>
        <span className="mail-search-address">{topic.count} {topic.count === 1 ? 'message' : 'messages'}{topic.id === active ? ' · Current' : ''}</span>
      </button>)}
    </div>
    {results.length === 0 && <p className="mail-search-empty">No matching topics.</p>}
    <footer><span><kbd>↑</kbd> <kbd>↓</kbd> Navigate</span><span><kbd>Enter</kbd> Open</span><span><kbd>Esc</kbd> Close</span></footer>
  </dialog>
}
