// Links to photos and albums open to people outside the box, plus household partner sharing.
import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { isAbort, photos } from '../lib/api'
import { useApp } from '../lib/app-context'
import { fmtDate, plural, thumb } from '../lib/photos'
import type { Partners, SharedLink } from '../lib/types'
import { Icon } from '../components/icons'
import { NeedsLibrary } from '../components/Library'
import { Select } from '../components/Select'
import { Confirm, Empty, FeatureNote, Loading, PageHeader, Switch, copyText, errMsg, useToast } from '../components/ui'

export default function Sharing() {
  return <NeedsLibrary><SharingInner /></NeedsLibrary>
}

function SharingInner() {
  const { version, bump, feature, features } = useApp()
  const native = features?.driver === 'native'
  const { toast } = useToast()
  const [links, setLinks] = useState<SharedLink[] | null>(null)
  const [partners, setPartners] = useState<Partners | null>(null)
  const [people, setPeople] = useState<{ email: string; name?: string }[]>([])
  const [pick, setPick] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [revoke, setRevoke] = useState<SharedLink | null>(null)
  useEffect(() => {
    const c = new AbortController()
    photos.links(c.signal).then(setLinks).catch(e => { if (!isAbort(e)) setError(errMsg(e)) })
    if (native) {
      photos.partners(c.signal).then(setPartners).catch(() => {})
      photos.sharePeople(c.signal).then(setPeople).catch(() => {})
    }
    return () => c.abort()
  }, [version, native])

  const available = people.filter(p => !partners?.sharing_with.some(w => w.email.toLowerCase() === p.email.toLowerCase()))
  const addPartner = async () => {
    if (!pick) return
    setBusy(true)
    try { await photos.addPartner(pick); setPick(''); bump(); toast('Library shared') } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const toggleTimeline = async (email: string, show: boolean) => {
    setBusy(true)
    try { await photos.setPartnerTimeline(email, show); bump(); toast(show ? 'Shown in your timeline' : 'Removed from your timeline') } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const removePartner = async (email: string, dir: 'out' | 'in') => {
    setBusy(true)
    try { await photos.removePartner(email, dir); bump(); toast(dir === 'out' ? 'Stopped sharing' : 'Removed partner library') } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }

  return (
    <div className="page">
      <PageHeader title="Sharing" sub="Household partner libraries and links for people outside this box." />
      {native && (
        <section className="card stack" style={{ marginBottom: 20 }}>
          <div>
            <h2 style={{ margin: 0, fontSize: 16 }}>Partner sharing</h2>
            <p className="muted small" style={{ margin: '4px 0 0' }}>Share your whole photo library (except archived, locked and deleted items) with another person on this server.</p>
          </div>
          {!!partners?.shared_by.length && (
            <div className="stack tight">
              <div className="xsmall muted">Shared with you</div>
              {partners.shared_by.map(p => (
                <div className="row wrap" key={'in-' + p.email} style={{ justifyContent: 'space-between', padding: '6px 0' }}>
                  <div className="row">
                    <Icon name="users" size={16} />
                    <div>
                      <div><b>{p.name || p.email}</b>{p.name ? <span className="muted xsmall"> {p.email}</span> : null}</div>
                    </div>
                  </div>
                  <div className="row wrap">
                    <label className="row" style={{ gap: 6, fontSize: 13 }}>
                      <span>Show in my timeline</span>
                      <Switch checked={p.show_in_timeline} onChange={v => toggleTimeline(p.email, v)} label={`Show ${p.name || p.email}'s photos in timeline`} />
                    </label>
                    <Link className="btn sm" to={`/partner/${encodeURIComponent(p.email)}`}>Browse</Link>
                    <button type="button" className="btn ghost sm" disabled={busy} onClick={() => removePartner(p.email, 'in')}>Remove</button>
                  </div>
                </div>
              ))}
            </div>
          )}
          <div className="stack tight">
            <div className="xsmall muted">You share your library with</div>
            {partners?.sharing_with.map(p => (
              <div className="row" key={'out-' + p.email} style={{ justifyContent: 'space-between', padding: '4px 0' }}>
                <span className="row"><Icon name="user" size={15} /><span>{p.name || p.email}{p.name ? <span className="muted xsmall"> {p.email}</span> : null}</span></span>
                <button type="button" className="btn ghost sm" disabled={busy} onClick={() => removePartner(p.email, 'out')}>Stop sharing</button>
              </div>
            ))}
            {available.length > 0 ? (
              <div className="row" style={{ maxWidth: 420 }}>
                <Select value={pick} options={[{ value: '', label: 'Choose a person…' }, ...available.map(p => ({ value: p.email, label: p.name ? `${p.name} (${p.email})` : p.email }))]} onChange={setPick} label="Share library with" />
                <button type="button" className="btn primary sm" disabled={busy || !pick} onClick={addPartner}>Share library</button>
              </div>
            ) : !partners?.sharing_with.length && <p className="muted small" style={{ margin: 0 }}>No other people on this server yet.</p>}
          </div>
        </section>
      )}
      <FeatureNote feature={feature('shared_links')} what="Sharing" />
      {error && <div className="callout danger"><Icon name="alert" size={15} /><span>{error}</span></div>}
      {!links && !error && <Loading />}
      {links && !links.length && <Empty icon="link" title="Keep a moment, share a story">Select photos or open an album and choose Share to make a link.</Empty>}
      {!!links?.length && (
        <div className="share-list">
          {links.map(s => {
            const url = s.url || ''
            const cover = s.cover_id
            const expired = s.expires_at && new Date(s.expires_at) < new Date()
            return (
              <div className="share-row" key={s.id}>
                <span className="share-cover">{cover ? <img src={thumb(cover)} alt="" loading="lazy" /> : <Icon name="link" size={18} />}</span>
                <div className="grow">
                  <div className="share-name ellipsis">{s.label || s.album_name || (s.ids?.length ? plural(s.ids.length, 'photo') : 'Shared photos')}</div>
                  <div className="share-meta">
                    <span className={expired ? 'danger-text' : ''}>{s.expires_at ? (expired ? 'Expired ' : 'Until ') + fmtDate(s.expires_at, { day: 'numeric', month: 'short', year: 'numeric' }) : 'No expiry'}</span>
                    {s.protected && <span><Icon name="lock" size={12} className="inline-ico" />Password</span>}
                    <span>{s.allow_download ? 'Downloads on' : 'View only'}</span>
                    {s.allow_upload && <span>Guest uploads</span>}
                    {s.show_metadata && <span>With details</span>}
                  </div>
                </div>
                {url && <a className="btn ghost icon-only sm" href={url} target="_blank" rel="noreferrer" aria-label="Open shared page" title="Open"><Icon name="external" size={16} /></a>}
                <button type="button" className="btn ghost icon-only sm" disabled={!url} aria-label="Copy link" title="Copy link" onClick={async () => toast(await copyText(url) ? 'Link copied' : 'Could not copy')}><Icon name="copy" size={16} /></button>
                <button type="button" className="btn ghost icon-only sm" aria-label="Revoke shared link" title="Revoke" onClick={() => setRevoke(s)}><Icon name="trash" size={16} /></button>
              </div>
            )
          })}
        </div>
      )}
      {revoke && <Confirm title="Revoke this link?" message="Anyone who has it loses access right away." confirmLabel="Revoke link" onCancel={() => setRevoke(null)} onConfirm={async () => {
        try { await photos.deleteLink(revoke.id); setRevoke(null); bump(); toast('Link revoked') } catch (e) { toast(errMsg(e), 'err') }
      }} />}
    </div>
  )
}
