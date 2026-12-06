// Album picker and the sharing-link dialog.
import { useState } from 'react'
import { photos } from '../lib/api'
import { useApp } from '../lib/app-context'
import { plural, thumb } from '../lib/photos'
import type { Album } from '../lib/types'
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
  { value: 1, label: 'In 24 hours' }, { value: 7, label: 'In 7 days' }, { value: 30, label: 'In 30 days' }, { value: 0, label: 'Never' },
]

export function ShareDialog({ albumId, ids, onClose }: { albumId?: string; ids?: string[]; onClose: () => void }) {
  const { connection, bump, feature } = useApp()
  const sharing = feature('shared_links')
  const [label, setLabel] = useState('')
  const [days, setDays] = useState(7)
  const [password, setPassword] = useState('')
  const [allowDownload, setAllowDownload] = useState(true)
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
        label, password: password || undefined, expires_at: days ? new Date(Date.now() + days * 86400000).toISOString() : undefined,
        allow_download: allowDownload, show_metadata: showMetadata,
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
          <div className="callout success"><Icon name="check-circle" size={15} /><span>The link is ready. Anyone with it can open these photos on your Immich.</span></div>
          <CopyField value={url} label="Share link" />
          <a href={url} target="_blank" rel="noreferrer" className="small">Open the shared page <Icon name="external" size={12} className="inline-ico" /></a>
        </div>
      ) : (
        <div className="stack">
          <p className="muted small">Recipients open the link on your Immich server{connection?.public_url ? <> at <code>{connection.public_url.replace(/^https?:\/\//, '')}</code></> : null}.</p>
          <Field label="Label"><input value={label} onChange={e => setLabel(e.target.value)} placeholder="A weekend to remember" /></Field>
          <div className="two-col">
            <Field label="Expires" group><Select value={days} options={EXPIRY} onChange={setDays} label="Expires" /></Field>
            <Field label="Password (optional)"><input type="password" value={password} onChange={e => setPassword(e.target.value)} autoComplete="new-password" /></Field>
          </div>
          <div className="switch-line"><span className="grow">Allow downloads</span><Switch checked={allowDownload} onChange={setAllowDownload} label="Allow downloads" /></div>
          <div className="switch-line"><span className="grow">Include photo details and locations</span><Switch checked={showMetadata} onChange={setShowMetadata} label="Include photo details and locations" /></div>
          {err && <div className="callout danger"><Icon name="alert" size={15} /><span>{err}</span></div>}
        </div>
      )}
    </Modal>
  )
}
