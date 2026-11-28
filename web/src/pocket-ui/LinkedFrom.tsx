// Pocket UI kit — synced from pocket-homelab-core/sdk/ui by scripts/sync-sdk.py. Change it there, not here.
import { useEffect, useState } from 'react'
import { api, V1 } from '../lib/api'

/** One item elsewhere that points here (Core docs/refs.md). */
export interface Backlink { uri: string; app: string; app_name: string; icon?: string; kind: string; kind_name?: string; title: string; url?: string; updated_at: string }

/** The items in your other Pocket apps that link to this one ("Linked from").
 *  Shows nothing until something links here, and nothing without Pocket Core.
 *  The app mounts core.BacklinksHandler at /api/v1/pocket/backlinks. */
export function LinkedFrom({ kind, id, title = 'Linked from', className = '' }: { kind: string; id: string | number; title?: string; className?: string }) {
  const [items, setItems] = useState<Backlink[]>([])
  useEffect(() => {
    let live = true
    setItems([])
    api.get<{ items: Backlink[] }>(`${V1}/pocket/backlinks?kind=${encodeURIComponent(kind)}&id=${encodeURIComponent(String(id))}`)
      .then(r => { if (live) setItems(r?.items || []) })
      .catch(() => {})
    return () => { live = false }
  }, [kind, id])
  if (!items.length) return null
  return (
    <section className={`pocket-linked ${className}`} aria-label={title} style={{ marginTop: 18 }}>
      <div style={{ fontSize: 11, fontWeight: 650, letterSpacing: '.08em', textTransform: 'uppercase', color: 'var(--muted, var(--text-muted, #6d7a70))', marginBottom: 6 }}>{title}</div>
      <ul style={{ listStyle: 'none', margin: 0, padding: 0, display: 'grid', gap: 2 }}>
        {items.map(b => (
          <li key={b.uri}>
            <a href={b.url || undefined} target="_blank" rel="noopener"
              style={{ display: 'flex', alignItems: 'center', gap: 8, padding: '6px 8px', margin: '0 -8px', borderRadius: 8, color: 'inherit', textDecoration: 'none', minWidth: 0 }}
              title={`${b.title} — ${b.app_name}`}>
              {b.icon ? <img src={b.icon} alt="" width={16} height={16} style={{ borderRadius: 4, flexShrink: 0 }} />
                : <span aria-hidden="true" style={{ width: 16, height: 16, borderRadius: 4, background: 'var(--line, #e0e7df)', flexShrink: 0 }} />}
              <span style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{b.title}</span>
              <span style={{ fontSize: 12, color: 'var(--muted, var(--text-muted, #6d7a70))', flexShrink: 0 }}>{b.app_name.replace(/^Pocket /, '')}</span>
            </a>
          </li>
        ))}
      </ul>
    </section>
  )
}
