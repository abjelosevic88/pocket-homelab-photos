// Album picker, the people an album is shared with, and the sharing-link dialog.
import { useEffect, useState } from 'react'
import { photos } from '../lib/api'
import { useApp } from '../lib/app-context'
import { plural, thumb } from '../lib/photos'
import type { Album, AlbumActivityItem } from '../lib/types'
import { Icon } from './icons'
import { Select } from './Select'
import { CopyField, Field, Modal, Switch, errMsg, useToast } from './ui'


export function AlbumPicker({ ids, onClose, onDone }: { ids: string[]; onClose: () => void; onDone: () => void }) {
  const { albums, bump } = useApp()
  const { toast } = useToast()
  const [busy, setBusy] = useState(false)
  const [name, setName] = useState('')
  const add = async (a: Album) => {
    setBusy(true)
    try {
      const r = await photos.addToAlbum(a.id, ids)
      if (r?.failed?.length) throw new Error('Some photos could not be added. Check the album’s permissions.')
      toast(`Added ${plural(ids.length, 'item')} to “${a.name}”`)
      bump(); onDone()
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const create = async () => {
    if (!name.trim()) return
    setBusy(true)
    try {
      const a = await photos.createAlbum(name.trim(), ids)
      toast(`Created “${a.name}”`)
      bump(); onDone()
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  return (
    <Modal title="Add to album" onClose={onClose} size="sm">
      <div className="stack">
        <ul className="album-pick">
          {albums.map(a => (
            <li key={a.id}><button type="button" className="album-pick-row" disabled={busy} onClick={() => add(a)} aria-label={a.name}>
              {a.cover_id ? <img src={thumb(a.cover_id)} alt="" /> : <span className="album-pick-ph"><Icon name="album" size={16} /></span>}
              <span className="grow"><span className="ellipsis album-pick-name">{a.name}</span><span className="muted xsmall">{plural(a.count, 'item')}</span></span>
            </button></li>
          ))}
          {!albums.length && <li className="muted small">No albums yet.</li>}
        </ul>
        <form className="row" onSubmit={e => { e.preventDefault(); create() }}>
          <input value={name} onChange={e => setName(e.target.value)} placeholder="New album name" aria-label="New album name" maxLength={200} />
          <button className="btn" disabled={busy || !name.trim()}><Icon name="plus" size={15} />Create</button>
        </form>
      </div>
    </Modal>
  )
}

const EXPIRY = [
  { value: 1, label: 'In 24 hours' }, { value: 7, label: 'In 7 days' }, { value: 30, label: 'In 30 days' }, { value: 90, label: 'In 3 months' }, { value: 365, label: 'In a year' },
]

export function ShareDialog({ albumId, ids, onClose }: { albumId?: string; ids?: string[]; onClose: () => void }) {
  const { connection, bump, feature, features } = useApp()
  const sharing = feature('shared_links')
  const native = features?.driver === 'native'
  const [label, setLabel] = useState('')
  const [days, setDays] = useState(7)
  const [password, setPassword] = useState('')
  const [allowDownload, setAllowDownload] = useState(true)
  const [allowUpload, setAllowUpload] = useState(false)
  const [showMetadata, setShowMetadata] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [url, setUrl] = useState('')
  const create = async () => {
    if (sharing.status !== 'ok') { setErr(sharing.status === 'unavailable' ? 'Sharing is temporarily unavailable. Try again in a moment.' : sharing.reason || 'Shared links aren’t available for this library.'); return }
    setBusy(true); setErr('')
    try {
      const v = await photos.createLink({
        ...(albumId ? { album_id: albumId } : { ids }),
        label, password: password || undefined, expires_at: new Date(Date.now() + days * 86400000 - 60000).toISOString(), // every link expires
        allow_download: allowDownload, allow_upload: albumId && native ? allowUpload : undefined, show_metadata: showMetadata,
      })
      setUrl(v.url || ''); bump()
    } catch (e) { setErr(errMsg(e)) } finally { setBusy(false) }
  }
  return (
    <Modal title={albumId ? 'Share this album' : `Share ${plural(ids?.length || 0, 'item')}`} onClose={onClose} footer={url ? <button className="btn primary" onClick={onClose}>Done</button> : <>
      <button className="btn" onClick={onClose}>Cancel</button>
      <button className="btn primary" disabled={busy} onClick={create}>{busy ? 'Creating…' : 'Create link'}</button>
    </>}>
      {url ? (
        <div className="stack">
          <div className="callout success"><Icon name="check-circle" size={15} /><span>The link is ready. Anyone with it can open these photos.</span></div>
          <CopyField value={url} label="Share link" />
          <a href={url} target="_blank" rel="noreferrer" className="small">Open the shared page <Icon name="external" size={12} className="inline-ico" /></a>
        </div>
      ) : (
        <div className="stack">
          {connection?.public_url ? <p className="muted small">Recipients open the link at <code>{connection.public_url.replace(/^https?:\/\//, '')}</code>.</p> : null}
          <Field label="Label"><input value={label} onChange={e => setLabel(e.target.value)} placeholder="A weekend to remember" /></Field>
          <div className="two-col">
            <Field label="Expires" group><Select value={days} options={EXPIRY} onChange={setDays} label="Expires" /></Field>
            <Field label="Password (optional)"><input type="password" value={password} onChange={e => setPassword(e.target.value)} autoComplete="new-password" placeholder="8 characters or more" minLength={8} maxLength={72} /></Field>
          </div>
          <div className="switch-line"><span className="grow">Allow downloads</span><Switch checked={allowDownload} onChange={setAllowDownload} label="Allow downloads" /></div>
          {allowDownload && <p className="muted small">Downloads are the original files, with everything the camera recorded, including where they were taken.</p>}
          {albumId && native && <>
            <div className="switch-line"><span className="grow">Allow guests to add photos</span><Switch checked={allowUpload} onChange={setAllowUpload} label="Allow guests to add photos" /></div>
            {allowUpload && <p className="muted small">Anyone with the link can upload photos or videos into this album (saved to your library).</p>}
          </>}
          <div className="switch-line"><span className="grow">Include photo details and locations</span><Switch checked={showMetadata} onChange={setShowMetadata} label="Include photo details and locations" /></div>
          <p className="muted small">You can switch the link off at any time under Sharing.</p>
          {err && <div className="callout danger"><Icon name="alert" size={15} /><span>{err}</span></div>}
        </div>
      )}
    </Modal>
  )
}

const ROLES = [{ value: 'viewer' as const, label: 'Can look' }, { value: 'editor' as const, label: 'Can add photos' }]

/** Who an album is shared with, among the people of this Pocket Photos. */
export function AlbumPeopleDialog({ albumId, onClose }: { albumId: string; onClose: () => void }) {
  const { user, bump } = useApp()
  const { toast } = useToast()
  const [album, setAlbum] = useState<Album | null>(null)
  const [people, setPeople] = useState<{ email: string; name?: string }[]>([])
  const [pick, setPick] = useState('')
  const [role, setRole] = useState<'viewer' | 'editor'>('viewer')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  useEffect(() => {
    const c = new AbortController()
    photos.album(albumId, c.signal).then(setAlbum).catch(e => { if (!c.signal.aborted) setErr(errMsg(e)) })
    photos.sharePeople(c.signal).then(setPeople).catch(() => {})
    return () => c.abort()
  }, [albumId])
  const members = album?.members || []
  const owner = members.find(m => m.role === 'owner')
  const mine = !owner || (owner.email || '').toLowerCase() === (user?.email || '').toLowerCase()
  const others = people.filter(p => !members.some(m => (m.email || '').toLowerCase() === p.email.toLowerCase()))
  const run = async (f: () => Promise<unknown>, msg: string) => {
    setBusy(true); setErr('')
    try { await f(); setAlbum(await photos.album(albumId)); bump(); toast(msg) } catch (e) { setErr(errMsg(e)) } finally { setBusy(false) }
  }
  return (
    <Modal title="People in this album" onClose={onClose} size="sm" footer={<button className="btn primary" onClick={onClose}>Done</button>}>
      <div className="stack">
        {!album && !err && <p className="muted small">Loading…</p>}
        {album && <ul className="member-list">
          {members.map(m => (
            <li key={m.email || m.name} className="member-row">
              <Icon name={m.role === 'owner' ? 'user' : 'users'} size={16} />
              <span className="grow"><span className="ellipsis">{m.name || m.email}</span>{m.name && m.email ? <span className="muted xsmall"> {m.email}</span> : null}</span>
              {m.role === 'owner' ? <span className="muted small">Owner</span> : mine ? <>
                <Select value={m.role as 'viewer' | 'editor'} options={ROLES} label={`What ${m.name || m.email} can do`} onChange={r => run(() => photos.shareAlbum(albumId, m.email || '', r), 'Saved')} />
                <button type="button" className="btn ghost icon-only sm" disabled={busy} aria-label={`Take ${m.name || m.email} off the album`} title="Take off" onClick={() => run(() => photos.unshareAlbum(albumId, m.email || ''), 'Taken off the album')}><Icon name="x" size={15} /></button>
              </> : <span className="muted small">{m.role === 'editor' ? 'Can add photos' : 'Can look'}</span>}
            </li>
          ))}
        </ul>}
        {album && mine && (others.length ? (
          <form className="row" onSubmit={e => { e.preventDefault(); if (pick) run(() => photos.shareAlbum(albumId, pick, role), 'Album shared').then(() => setPick('')) }}>
            <Select value={pick} options={[{ value: '', label: 'Share with…' }, ...others.map(p => ({ value: p.email, label: p.name ? `${p.name} (${p.email})` : p.email }))]} label="Share with" onChange={setPick} />
            <Select value={role} options={ROLES} label="What they can do" onChange={setRole} />
            <button className="btn" disabled={busy || !pick}><Icon name="plus" size={15} />Share</button>
          </form>
        ) : <p className="muted small">Nobody else uses Pocket Photos here yet. People show up once they have signed in.</p>)}
        {album && !mine && user?.email && <button type="button" className="btn" disabled={busy} onClick={() => run(() => photos.unshareAlbum(albumId, user.email), 'You left the album').then(onClose)}>Leave this album</button>}
        {err && <div className="callout danger"><Icon name="alert" size={15} /><span>{err}</span></div>}
      </div>
    </Modal>
  )
}

export function AlbumActivityDialog({ albumId, albumName, onClose }: { albumId: string; albumName: string; onClose: () => void }) {
  const { toast } = useToast()
  const [items, setItems] = useState<AlbumActivityItem[]>([])
  const [loading, setLoading] = useState(true)
  const [body, setBody] = useState('')
  const [busy, setBusy] = useState(false)

  const load = async () => {
    try {
      const r = await photos.albumActivity(albumId)
      setItems(r.items || [])
    } catch (e) { toast(errMsg(e), 'err') } finally { setLoading(false) }
  }

  useEffect(() => { load() }, [albumId]) // eslint-disable-line react-hooks/exhaustive-deps

  const myLike = items.find(i => i.kind === 'like' && !i.asset_id && i.mine)

  const toggleLike = async () => {
    setBusy(true)
    try {
      if (myLike) {
        await photos.deleteAlbumActivity(albumId, myLike.id)
        setItems(old => old.filter(x => x.id !== myLike.id))
      } else {
        const added = await photos.addAlbumActivity(albumId, { kind: 'like' })
        setItems(old => (old.some(x => x.id === added.id) ? old : [...old, added]))
      }
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }

  const send = async () => {
    const text = body.trim()
    if (!text) return
    setBusy(true)
    try {
      const added = await photos.addAlbumActivity(albumId, { kind: 'comment', body: text })
      setItems(old => [...old, added])
      setBody('')
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }

  const remove = async (item: AlbumActivityItem) => {
    setBusy(true)
    try {
      await photos.deleteAlbumActivity(albumId, item.id)
      setItems(old => old.filter(x => x.id !== item.id))
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }

  return (
    <Modal title={`Activity · ${albumName}`} onClose={onClose} size="">
      <div className="stack">
        {loading ? <p className="muted small">Loading activity…</p>
          : !items.length ? <p className="muted small">No comments or likes yet. Be the first to say something or like this album.</p>
          : (
            <ul className="stack tight" style={{ listStyle: 'none', padding: 0, margin: 0, maxHeight: 340, overflowY: 'auto' }}>
              {items.map(it => (
                <li key={it.id} className="row" style={{ alignItems: 'flex-start', gap: 10, padding: '8px 10px', borderRadius: 10, background: 'var(--surface-2)' }}>
                  <Icon name={it.kind === 'like' ? 'heart' : 'activity'} size={15} />
                  <div className="grow">
                    <div className="row" style={{ gap: 6, alignItems: 'baseline' }}>
                      <b className="small">{it.user_name || it.user_email || 'Member'}</b>
                      <span className="muted xsmall">{new Date(it.created_at).toLocaleString()}</span>
                    </div>
                    <div className="small">{it.kind === 'like' ? (it.asset_id ? 'Liked a photo' : 'Liked this album') : it.body}</div>
                  </div>
                  {it.asset_id && <img src={thumb(it.asset_id)} alt="" style={{ width: 38, height: 38, borderRadius: 6, objectFit: 'cover' }} />}
                  {it.mine && <button type="button" className="btn ghost icon-only sm" aria-label="Delete" disabled={busy} onClick={() => remove(it)}><Icon name="trash" size={14} /></button>}
                </li>
              ))}
            </ul>
          )}
        <form className="row" style={{ gap: 8 }} onSubmit={e => { e.preventDefault(); send() }}>
          <button type="button" className={`btn sm ${myLike ? 'primary' : ''}`} disabled={busy} onClick={toggleLike}>
            <Icon name="heart" size={14} />{myLike ? 'Liked' : 'Like'}
          </button>
          <input className="grow" value={body} onChange={e => setBody(e.target.value)} placeholder="Add a comment…" aria-label="Add a comment" maxLength={2000} />
          <button type="submit" className="btn primary sm" disabled={busy || !body.trim()}>Send</button>
        </form>
      </div>
    </Modal>
  )
}
