// Photos that look the same: each group side by side, keep the best, the rest go to Recently deleted.
import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { isAbort, photos } from '../lib/api'
import { useApp } from '../lib/app-context'
import { bytes, fmtDate, plural, takenAt, thumb } from '../lib/photos'
import type { Asset, DuplicateGroup } from '../lib/types'
import { Icon } from '../components/icons'
import { NeedsLibrary } from '../components/Library'
import { Viewer } from '../components/Viewer'
import { Confirm, Empty, Loading, PageHeader, errMsg, useToast } from '../components/ui'

export function Duplicates() {
  return <NeedsLibrary><DuplicatesInner /></NeedsLibrary>
}

function DuplicatesInner() {
  const { bump } = useApp()
  const { toast } = useToast()
  const [groups, setGroups] = useState<DuplicateGroup[] | null>(null)
  const [error, setError] = useState('')
  const [keep, setKeep] = useState<Record<string, Set<string>>>({})
  const [busy, setBusy] = useState('')
  const [all, setAll] = useState(false)
  const [open, setOpen] = useState<{ assets: Asset[]; index: number } | null>(null)
  const load = (signal?: AbortSignal) => photos.duplicates(signal).then(r => {
    setGroups(r.items)
    // the first of each group is kept (the biggest picture: the server puts it first)
    setKeep(k => Object.fromEntries(r.items.map(g => [g.id, k[g.id] || new Set([g.assets[0].id])])))
  }).catch(e => { if (!isAbort(e)) setError(errMsg(e)) })
  useEffect(() => { const c = new AbortController(); load(c.signal); return () => c.abort() }, []) // eslint-disable-line react-hooks/exhaustive-deps
  const toggle = (g: string, id: string) => setKeep(k => {
    const s = new Set(k[g]); if (s.has(id)) s.delete(id); else s.add(id)
    return { ...k, [g]: s }
  })
  const resolve = async (g: DuplicateGroup, keepAll: boolean) => {
    const kept = keepAll ? g.assets.map(a => a.id) : g.assets.filter(a => keep[g.id]?.has(a.id)).map(a => a.id)
    const trash = g.assets.filter(a => !kept.includes(a.id)).map(a => a.id)
    setBusy(g.id)
    try {
      await photos.resolveDuplicates(g.id, kept, trash)
      setGroups(gs => gs?.filter(x => x.id !== g.id) || null)
      if (trash.length) bump()
      toast(keepAll ? 'Kept all: they won’t be shown again' : `${plural(trash.length, 'photo')} moved to Recently deleted`)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy('') }
  }
  const resolveAll = async () => {
    setAll(false)
    if (!groups) return
    let moved = 0
    setBusy('all')
    try {
      for (const g of groups) {
        const kept = [g.assets[0].id]
        const trash = g.assets.slice(1).map(a => a.id)
        await photos.resolveDuplicates(g.id, kept, trash)
        moved += trash.length
      }
      toast(`${plural(moved, 'photo')} moved to Recently deleted`)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(''); bump(); load() }
  }
  const extra = groups?.reduce((n, g) => n + g.assets.length - 1, 0) || 0
  return (
    <div className="page">
      <PageHeader title="Duplicates" sub={groups?.length ? `${plural(groups.length, 'group')} of photos that look the same · ${plural(extra, 'extra copy', 'extra copies')}` : 'Photos that look the same, to keep one.'}
        actions={groups && groups.length > 1 ? <button type="button" className="btn" disabled={!!busy} onClick={() => setAll(true)}><Icon name="check" size={15} />Keep the best of each</button> : undefined} />
      {error && <div className="callout warn"><Icon name="alert" size={15} /><span>{error}</span></div>}
      {!groups && !error && <Loading />}
      {groups && !groups.length && <Empty icon="copy" title="No duplicates">Photos that look the same show up here. They are found as your photos are read (Settings → Your photo library → <Link to="/settings/library">Duplicates</Link>).</Empty>}
      <div className="dupes">
        {groups?.map(g => {
          const k = keep[g.id] || new Set<string>()
          const gone = g.assets.length - k.size
          return (
            <section key={g.id} className="dupe-group" aria-label={`${g.assets.length} photos that look the same`}>
              <div className="dupe-row">
                {g.assets.map((a, i) => {
                  const kept = k.has(a.id)
                  return (
                    <div key={a.id} className={`dupe ${kept ? 'kept' : 'gone'}`}>
                      <button type="button" className="dupe-pic" title="Open" onClick={() => setOpen({ assets: g.assets, index: i })}><img src={thumb(a, 'thumbnail')} alt={a.name} loading="lazy" /></button>
                      <label className="dupe-pick"><input type="checkbox" checked={kept} onChange={() => toggle(g.id, a.id)} />{kept ? 'Keep' : 'Delete'}</label>
                      <div className="dupe-meta small">
                        <b className="ellipsis" title={a.name}>{a.name}</b>
                        <span>{a.width && a.height ? `${a.width} × ${a.height}` : ''}{a.size ? ` · ${bytes(a.size)}` : ''}</span>
                        <span className="muted">{fmtDate(takenAt(a))}{a.favorite ? ' · ♥' : ''}{a.description ? ' · described' : ''}</span>
                      </div>
                    </div>
                  )
                })}
              </div>
              <div className="row wrap">
                <button type="button" className="btn sm primary" disabled={!!busy || !k.size} onClick={() => resolve(g, false)}>{gone ? `Keep ${k.size}, delete ${gone}` : 'Keep all'}</button>
                {gone > 0 && <button type="button" className="btn sm ghost" disabled={!!busy} onClick={() => resolve(g, true)}>Not duplicates: keep all</button>}
                {!k.size && <span className="muted small">Keep at least one.</span>}
              </div>
            </section>
          )
        })}
      </div>
      {all && <Confirm title={`Keep the best photo of ${plural(groups?.length || 0, 'group')}?`} confirmLabel="Keep the best"
        message={`The biggest picture of each group is kept; ${plural(extra, 'other photo')} go to Recently deleted, where they can be restored until the trash is emptied.`}
        onCancel={() => setAll(false)} onConfirm={resolveAll} />}
      {open && <Viewer assets={open.assets} index={open.index} setIndex={i => setOpen(o => (o ? { ...o, index: i } : o))} onClose={() => setOpen(null)}
        onUpdated={a => setOpen(o => (o ? { ...o, assets: o.assets.map(x => (x.id === a.id ? { ...x, ...a } : x)) } : o))} onRemoved={() => { setOpen(null); load() }} />}
    </div>
  )
}
