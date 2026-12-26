import React, {useEffect, useRef, useState} from 'react';
import Link from '@docusaurus/Link';

type Page = (typeof import('@generated/local-search/default/index.json'))['default'][number];

export default function SearchBar() {
  const dialog = useRef<HTMLDialogElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const [pages, setPages] = useState<Page[]>([]);
  const [error, setError] = useState(false);
  const [query, setQuery] = useState('');

  function open() {
    dialog.current?.showModal();
    input.current?.focus();
    input.current?.select();
    if (!pages.length) {
      setError(false);
      import('@generated/local-search/default/index.json')
        .then(({default: index}) => setPages(index))
        .catch(() => setError(true));
    }
  }
  useEffect(() => {
    const shortcut = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        open();
      }
    };
    window.addEventListener('keydown', shortcut);
    return () => window.removeEventListener('keydown', shortcut);
  }, [pages]);

  const words = query.trim().toLowerCase().split(/[\s.]+/);
  const results = pages.map(page => ({page, score: words.reduce((score, word) =>
    score + (page.title.toLowerCase().includes(word) ? 10 :
      page.description.toLowerCase().includes(word) ? 4 : page.terms.includes(word) ? 1 : -Infinity), 0)}))
    .filter(item => item.score > 0).sort((a, b) => b.score - a.score);

  return <>
    <button type="button" className="find" onClick={open} aria-label="Search documentation">
      <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
        <circle cx="10" cy="10" r="7"/><path d="m15 15 6 6"/>
      </svg><span>Search docs</span><kbd>⌘ / Ctrl K</kbd>
    </button>
    <dialog ref={dialog} className="finder" aria-label="Search documentation" onClick={e => {
      if (e.target === dialog.current) dialog.current.close();
    }}>
      <div className="finder-head">
        <input ref={input} type="search" placeholder="Search guides, commands, settings…" aria-label="Search guides" value={query}
          onChange={e => setQuery(e.target.value)} onKeyDown={e => {
            const first = dialog.current?.querySelector('a');
            if (e.key === 'Enter') first?.click();
            if (e.key === 'ArrowDown') { e.preventDefault(); first?.focus(); }
          }}/>
        <button onClick={() => dialog.current?.close()}>Close</button>
      </div>
      <div className="finder-results">
        <small role="status">{error ? 'Search unavailable. Reload the page to try again.' :
          !pages.length ? 'Loading…' : !results.length ? 'No results. Try “plan”, “memory” or “/inspect”.' :
          `${results.length} matching guides · Enter opens the first result`}</small>
        {results.map(({page}) => <Link key={page.url} to={page.url} onClick={() => dialog.current?.close()}>
          <strong>{page.title}</strong><span>{page.description}</span>
        </Link>)}
      </div>
    </dialog>
  </>;
}
