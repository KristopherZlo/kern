import { useEffect, useRef, useState } from 'react'
import { LoaderCircle, Search, X } from 'lucide-react'

type Result = { id: string; name: string; address: string; preview: string; time: string; spam?: boolean; archived?: boolean }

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
        placeholder="Search sender, subject, or message…" value={query} onChange={event => onQuery(event.target.value)}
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
