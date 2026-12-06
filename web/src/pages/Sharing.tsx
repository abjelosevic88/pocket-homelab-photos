// Links to photos and albums that are open to people outside the box.
import { useEffect, useState } from 'react'
import { isAbort, photos } from '../lib/api'
import { useApp } from '../lib/app-context'
import { fmtDate, plural, thumb } from '../lib/photos'
import type { SharedLink } from '../lib/types'
import { Icon } from '../components/icons'
import { NeedsLibrary } from '../components/Library'
import { Confirm, Empty, FeatureNote, Loading, PageHeader, copyText, errMsg, useToast } from '../components/ui'

export default function Sharing() {
  return <NeedsLibrary><SharingInner /></NeedsLibrary>
}

function SharingInner() {
  const { version, bump, feature } = useApp()
  const { toast } = useToast()
  const [links, setLinks] = useState<SharedLink[] | null>(null)
  const [error, setError] = useState('')
  const [revoke, setRevoke] = useState<SharedLink | null>(null)
  useEffect(() => {
    const c = new AbortController()
    photos.links(c.signal).then(setLinks).catch(e => { if (!isAbort(e)) setError(errMsg(e)) })
    return () => c.abort()
  }, [version])
  return (
    <div className="page">
      <PageHeader title="Sharing" sub="Links you made for people outside this box." />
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
