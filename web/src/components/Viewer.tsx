// Full-screen viewer: previous/next, zoom, slideshow, details, rating, non-destructive edits.
import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { photos, type Edit } from '../lib/api'
import { bytes, fmtDate, fmtTime, isVideo, original, placeName, playback, takenAt, thumb } from '../lib/photos'
import type { Asset } from '../lib/types'
import { Icon } from './icons'
import { Select } from './Select'
import { Confirm, errMsg, useToast } from './ui'
import { usePanZoom } from './usePanZoom'
import { PhotoAskButton } from './PhotoAskButton'
import { useApp } from '../lib/app-context'
import { LinkedFrom } from '../pocket-ui/LinkedFrom'
import { FacesPanel } from './Faces'

const RATINGS = [{ value: 0, label: 'Unrated' }, ...[1, 2, 3, 4, 5].map(n => ({ value: n, label: '★'.repeat(n) }))]

export function Viewer({ assets, index, setIndex, onClose, onUpdated, onRemoved, albumId, onAlbumChanged }: {
  assets: Asset[]
  index: number
  setIndex: (n: number) => void
  onClose: () => void
  onUpdated: (a: Asset) => void
  onRemoved: () => void
  albumId?: string
  onAlbumChanged?: () => void
}) {
  const { status, feature } = useApp()
  const photolab = (status?.photolab_url || '').replace(/\/$/, '')
  const edits = feature('viewer_edits')
  const { toast } = useToast()
  const asset = assets[index]
  const [detail, setDetail] = useState<Asset>(asset)
  const [info, setInfo] = useState(() => window.innerWidth >= 1100 && localStorage.getItem('pp-info') === '1')
  const [editing, setEditing] = useState(false)
  const [slide, setSlide] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [confirm, setConfirm] = useState(false)
  const [angle, setAngle] = useState(0)
  const [mirror, setMirror] = useState(false)
  const [crop, setCrop] = useState(0)
  const [brightness, setBrightness] = useState(0)
  const [contrast, setContrast] = useState(0)
  const [saturation, setSaturation] = useState(0)
  const [imageVersion, setImageVersion] = useState(0)
  // a video that didn't play: its playable copy may still be on its way (then it starts when it is there)
  const [videoTry, setVideoTry] = useState(0)
  const [videoWait, setVideoWait] = useState('')
  const [live, setLive] = useState(false)
  const [desc, setDesc] = useState('')
  const [editDate, setEditDate] = useState(false)
  const [dateDraft, setDateDraft] = useState('')
  const [editLoc, setEditLoc] = useState(false)
  const [latDraft, setLatDraft] = useState('')
  const [lonDraft, setLonDraft] = useState('')
  const ref = useRef<HTMLDivElement>(null)
  const touch = useRef(0)
  const [hi, setHi] = useState<string | null>(null)
  const hiTried = useRef(false)
  const current = useRef(asset.id); current.current = asset.id
  const videoId = live && detail.live_video_id ? detail.live_video_id : asset.id
  const videoIdRef = useRef(videoId); videoIdRef.current = videoId
  const canEdit = !isVideo(detail) && !detail.trashed && edits.status === 'ok'
  const go = (d: number) => { if (!editing) setIndex(Math.max(0, Math.min(assets.length - 1, index + d))) }
  const zoomable = !editing && !live && !isVideo(detail)
  const pz = usePanZoom({ width: detail.width || undefined, height: detail.height || undefined, enabled: zoomable, onSwipe: go })

  useEffect(() => { const prev = document.activeElement as HTMLElement | null; ref.current?.focus(); return () => prev?.focus?.() }, [])
  // The page behind stays still and the Ask launcher stays out of the viewer's controls.
  useEffect(() => { document.body.classList.add('viewer-open'); return () => document.body.classList.remove('viewer-open') }, [])
  useEffect(() => { localStorage.setItem('pp-info', info ? '1' : '0') }, [info])
  useEffect(() => {
    let live = true
    setDetail(asset); setDesc(asset.description || ''); setEditing(false); setEditDate(false); setEditLoc(false); setConfirm(false); pz.reset(); setHi(null); hiTried.current = false; setError(''); setLive(false)
    photos.asset(asset.id).then(a => { if (live) { setDetail(a); setDesc(a.description || '') } }).catch(e => { if (live) setError(errMsg(e)) })
    return () => { live = false }
  }, [asset.id]) // eslint-disable-line react-hooks/exhaustive-deps
  // A video whose playable copy is being made: ask until it is there, then play it.
  useEffect(() => {
    if (!videoWait) return
    if (videoWait !== videoId) { setVideoWait(''); return }
    const t = setInterval(() => {
      photos.videoState(videoWait).then(st => {
        if (st.state === 'ready') { setVideoWait(''); setVideoTry(n => n + 1) }
        else if (st.state === 'failed') { setVideoWait(''); setError(`This video couldn't be made playable for browsers${st.error ? ': ' + st.error : ''}. Download the original to watch it.`) }
      }).catch(() => {})
    }, 4000)
    return () => clearInterval(t)
  }, [videoWait, videoId])
  // Zoomed past what the preview holds: load the full-size image (the library's web-safe full resolution, then the
  // original if that is something a browser can show), and swap it in once it has loaded.
  useEffect(() => {
    if (!pz.zoomed || hiTried.current || editing || !pz.needsDetail()) return
    hiTried.current = true
    const id = asset.id, tries = [thumb(detail, 'fullsize') + '&v=' + imageVersion]
    if (/^image\/(jpeg|png|webp|gif|avif)$/.test(detail.mime || '')) tries.push(original(id))
    const next = (i: number) => {
      if (i >= tries.length) return
      const im = new Image()
      im.onload = () => { if (current.current === id && im.naturalWidth) setHi(tries[i]) }
      im.onerror = () => next(i + 1)
      im.src = tries[i]
    }
    next(0)
  }, [pz.zoomed, pz.style.transform]) // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    if (!slide) return
    const t = setInterval(() => setIndex((index + 1) % assets.length), 5000)
    return () => clearInterval(t)
  }, [slide, index, assets.length, setIndex])

  async function update(v: { favorite?: boolean; archived?: boolean; description?: string; rating?: number; taken_at?: string; lat?: number; lon?: number; clear_location?: boolean }, ok?: string) {
    setBusy(true)
    try {
      const a = await photos.update(asset.id, v)
      setDetail(a); onUpdated(a)
      if (ok) toast(ok)
      return true
    } catch (e) { setError(errMsg(e)); return false } finally { setBusy(false) }
  }
  const startEdit = () => { if (!canEdit) return; setEditing(e => !e); setAngle(0); setMirror(false); setCrop(0); setBrightness(0); setContrast(0); setSaturation(0) }

  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if ((e.target as HTMLElement).closest('input,textarea,select,.select-pop') || document.querySelector('.modal-backdrop, pocket-ask-launcher[open]')) return
      if (e.metaKey || e.ctrlKey || e.altKey) return
      if (e.key === 'Escape') { e.preventDefault(); if (editing) setEditing(false); else if (pz.zoomed) pz.reset(); else onClose() }
      else if (zoomable && (e.key === '+' || e.key === '=')) pz.zoomBy(1.5)
      else if (zoomable && e.key === '-') pz.zoomBy(1 / 1.5)
      else if (zoomable && e.key === '0') pz.reset()
      else if (zoomable && e.key === '1') pz.zoomActual()
      else if (e.key === 'ArrowRight') go(1)
      else if (e.key === 'ArrowLeft') go(-1)
      else if (e.key === 'i') setInfo(v => !v)
      else if (e.key === 'f' && !busy) update({ favorite: !detail.favorite })
      else if (e.key === 'e') startEdit()
      else if (e.key === ' ') { e.preventDefault(); setSlide(s => !s) }
      else if (e.key === 'Tab') {
        const all = ref.current?.querySelectorAll<HTMLElement>('button:not(:disabled),input,textarea,a[href]')
        if (!all?.length) return
        const first = all[0], last = all[all.length - 1]
        if (e.shiftKey && (document.activeElement === first || document.activeElement === ref.current)) { e.preventDefault(); last.focus() }
        else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus() }
      }
    }
    window.addEventListener('keydown', key)
    return () => window.removeEventListener('keydown', key)
  })

  const place = detail.place || {}, cam = detail.camera || {}
  const w = detail.width, h = detail.height
  const reload = () => photos.asset(asset.id).then(a => { if (current.current === a.id) setDetail(a) }).catch(() => {})
  const saveEdits = async () => {
    setBusy(true)
    try {
      const edits: Edit[] = []
      // crops are measured on the original: an edited photo's own size is the edited one
      let ow = w, oh = h
      if (detail.edited && crop) {
        const o = await photos.edits(asset.id)
        if (o.width && o.height) { ow = o.width; oh = o.height }
      }
      if (crop) {
        if (!ow || !oh) throw new Error('Photo dimensions are not available for cropping')
        edits.push({ op: 'crop', x: Math.floor((ow * crop) / 100), y: Math.floor((oh * crop) / 100), width: Math.floor(ow * (1 - crop / 50)), height: Math.floor(oh * (1 - crop / 50)) })
      }
      if (angle) edits.push({ op: 'rotate', angle })
      if (mirror) edits.push({ op: 'mirror', axis: 'horizontal' })
      if (brightness || contrast || saturation) edits.push({ op: 'adjust', brightness, contrast, saturation })
      await photos.setEdits(asset.id, edits)
      setEditing(false); setImageVersion(v => v + 1); reload()
      toast('Edits saved. The new preview is on its way.')
    } catch (e) { setError(errMsg(e)) } finally { setBusy(false) }
  }
  const revert = async () => {
    setBusy(true)
    try { await photos.clearEdits(asset.id); setImageVersion(v => v + 1); setEditing(false); reload(); toast('Original restored') } catch (e) { setError(errMsg(e)) } finally { setBusy(false) }
  }
  const remove = async () => {
    setConfirm(false); setBusy(true)
    try { await photos.trash([asset.id], !!detail.trashed); toast(detail.trashed ? 'Deleted for good' : 'Moved to Recently deleted'); onRemoved() } catch (e) { setError(errMsg(e)) } finally { setBusy(false) }
  }
  const restore = async () => {
    try { await photos.restore([asset.id]); toast('Restored'); onRemoved() } catch (e) { setError(errMsg(e)) }
  }

  return createPortal(
    <div className={`viewer ${info && !editing ? 'with-info' : ''}`} role="dialog" aria-modal="true" aria-label="Photo viewer" ref={ref} tabIndex={-1}>
      <header className="viewer-bar">
        <button type="button" className="vbtn" aria-label="Close viewer" title="Close (esc)" onClick={onClose}><Icon name="x" size={20} /></button>
        <div className="viewer-title">
          <b className="ellipsis">{detail.description || detail.name || 'Photo'}</b>
          <small>{fmtDate(takenAt(detail))}{placeName(detail.place) ? ' · ' + placeName(detail.place) : ''} · {index + 1} of {assets.length}</small>
        </div>
        <span className="spacer" />
        {!isVideo(detail) && !editing && <PhotoAskButton key={asset.id} previewURL={thumb(asset.id, 'preview') + '&v=' + imageVersion}
          name={detail.name || 'Photo'} context={`Photo: ${detail.name || 'Photo'}\nDescription: ${detail.description || ''}\nTaken: ${takenAt(detail) || 'Unknown'}\nSource: Pocket Photos library`}
          onOpen={() => { setSlide(false); if (document.fullscreenElement) document.exitFullscreen().catch(() => {}) }} onError={setError} />}
        <button type="button" className={`vbtn ${detail.favorite ? 'fav' : ''}`} aria-label={detail.favorite ? 'Remove from favorites' : 'Add to favorites'} title="Favorite (f)" disabled={busy} onClick={() => update({ favorite: !detail.favorite })}><Icon name="heart" size={19} fill={detail.favorite} /></button>
        <button type="button" className={`vbtn ${info ? 'on' : ''}`} aria-label="Show photo information" aria-pressed={info} title="Details (i)" onClick={() => setInfo(!info)}><Icon name="info" size={19} /></button>
        {edits.status !== 'unsupported' && <button type="button" className={`vbtn ${editing ? 'on' : ''}`} aria-label="Edit photo" title={edits.status === 'ok' ? 'Edit (e)' : edits.status === 'unavailable' ? 'Editing is temporarily unavailable' : edits.reason || 'Editing is not available'} disabled={!canEdit} onClick={startEdit}><Icon name="edit" size={19} /></button>}
        {!isVideo(detail) && <a className={`vbtn ${photolab ? '' : 'off'}`} href={photolab ? `${photolab}/open?photos=${asset.id}` : undefined} target="_blank" rel="noreferrer" aria-disabled={!photolab}
          aria-label="Edit in Photo Lab" title={photolab ? 'Edit in Photo Lab: crop, light, looks, text and more; the edit comes back as a new photo' : 'Edit in Photo Lab needs Pocket Core and Pocket Photo Lab'} onClick={e => { if (!photolab) e.preventDefault() }}><Icon name="sliders" size={19} /></a>}
        <button type="button" className={`vbtn ${slide ? 'on' : ''}`} aria-label={slide ? 'Stop slideshow' : 'Start slideshow'} title="Slideshow (space)" onClick={() => setSlide(!slide)}><Icon name={slide ? 'pause' : 'play'} size={17} /></button>
        <a className="vbtn" href={original(asset.id)} download={detail.name} aria-label="Download original" title="Download original"><Icon name="download" size={19} /></a>
        <button type="button" className="vbtn" aria-label={detail.trashed ? 'Delete permanently' : 'Move to recently deleted'} title={detail.trashed ? 'Delete permanently' : 'Delete'} onClick={() => setConfirm(true)}><Icon name="trash" size={19} /></button>
      </header>
      {videoWait === videoId && !error && <div className="viewer-error" role="status"><Icon name="info" size={15} /><span className="grow">This video is being made playable for browsers. It starts here as soon as it is ready; the original can be downloaded meanwhile.</span></div>}
      {error && <div className="viewer-error" role="alert"><Icon name="alert" size={15} /><span className="grow">{error}</span><button type="button" className="vbtn sm" aria-label="Dismiss" onClick={() => setError('')}><Icon name="x" size={15} /></button></div>}
      <div className="viewer-body">
        <div ref={pz.stage} className={`viewer-stage${pz.zoomed ? ' zoomed' : ''}${pz.dragging ? ' dragging' : ''}`} {...pz.handlers}
          onTouchStart={zoomable ? undefined : e => (touch.current = e.touches[0].clientX)}
          onTouchEnd={zoomable ? undefined : e => { const d = e.changedTouches[0].clientX - touch.current; if (Math.abs(d) > 70) go(d < 0 ? 1 : -1) }}>
          {!editing && index > 0 && <button type="button" className="viewer-nav prev" aria-label="Previous photo" onClick={() => go(-1)}><Icon name="chevron-left" size={26} /></button>}
          {isVideo(detail) || live ? (
            <video key={asset.id + String(live) + videoTry} src={playback(videoId) + (videoTry ? '?try=' + videoTry : '')} poster={thumb(detail, 'preview')} controls autoPlay playsInline
              onError={() => {
                const id = videoId
                photos.videoState(id).then(st => {
                  if (id !== videoIdRef.current) return
                  if (st.state === 'preparing') setVideoWait(id)
                  else setError(st.state === 'failed'
                    ? `This video couldn't be made playable for browsers${st.error ? ': ' + st.error : ''}. Download the original to watch it.`
                    : 'This video could not be played here. Try downloading the original.')
                }).catch(() => { if (id === videoIdRef.current) setError('This video could not be played. Try downloading the original.') })
              }} />
          ) : (
            <img key={asset.id + imageVersion} ref={pz.img} className={editing ? 'editing' : 'pz'} src={(!editing && hi) || thumb(detail, 'preview', !editing) + '&v=' + imageVersion}
              alt={detail.description || detail.name || 'Photo'} draggable={false}
              style={editing ? {
                transform: `scaleX(${mirror ? -1 : 1}) rotate(${angle}deg)`,
                clipPath: crop ? `inset(${crop}%)` : undefined,
                filter: (brightness || contrast || saturation) ? `brightness(${Math.max(0.1, 1 + brightness / 100)}) contrast(${Math.max(0.1, 1 + contrast / 100)}) saturate(${Math.max(0, 1 + saturation / 100)})` : undefined,
              } : pz.style}
              onError={() => setError('The preview is unavailable. The original may still be downloadable.')} />
          )}
          {!editing && index < assets.length - 1 && <button type="button" className="viewer-nav next" aria-label="Next photo" onClick={() => go(1)}><Icon name="chevron-right" size={26} /></button>}
          {!editing && (
            <div className="viewer-float">
              {detail.live_video_id && <button type="button" className="vpill" onClick={() => setLive(!live)}><Icon name="live" size={15} />{live ? 'Still photo' : 'Play Live Photo'}</button>}
              {zoomable && pz.zoomed && <button type="button" className="vpill zoom-pct" title="Show actual pixels (1)" onClick={pz.zoomActual}>{pz.percent}%</button>}
              {!isVideo(detail) && <button type="button" className="vbtn" disabled={!zoomable} aria-label={pz.zoomed ? 'Fit photo' : 'Zoom photo'} title={pz.zoomed ? 'Fit (0)' : 'Zoom (click photo, + / −)'} onClick={pz.toggle}><Icon name={pz.zoomed ? 'zoom-out' : 'zoom-in'} size={18} /></button>}
              <button type="button" className="vbtn" aria-label="Full screen" title="Full screen" onClick={() => { if (document.fullscreenElement) document.exitFullscreen(); else ref.current?.requestFullscreen().catch(() => {}) }}><Icon name="fullscreen" size={18} /></button>
            </div>
          )}
        </div>
        {info && !editing && (
          <aside className="viewer-info" aria-label="Photo details">
            <h2>Details</h2>
            <form className="stack tight" onSubmit={e => { e.preventDefault(); update({ description: desc }, 'Description saved') }} key={asset.id + '-d'}>
              <textarea name="description" aria-label="Description" value={desc} onChange={e => setDesc(e.target.value)} placeholder="Add a description…" rows={2} />
              {desc !== (detail.description || '') && <div className="row"><button type="submit" className="btn sm primary" disabled={busy}>Save description</button><button type="button" className="btn sm ghost" onClick={() => setDesc(detail.description || '')}>Cancel</button></div>}
            </form>
            <dl className="info-list">
              <div><Icon name="calendar" size={16} /><dd>
                <div className="row" style={{ alignItems: 'center', gap: 6 }}>
                  <b className="grow">{fmtDate(takenAt(detail), { weekday: 'short', day: 'numeric', month: 'long', year: 'numeric' })}</b>
                  {!detail.trashed && <button type="button" className="btn ghost sm" onClick={() => {
                    const t = takenAt(detail)
                    setDateDraft(t ? t.slice(0, 16) : new Date().toISOString().slice(0, 16))
                    setEditDate(v => !v)
                  }}>{editDate ? 'Cancel' : 'Edit'}</button>}
                </div>
                <span>{fmtTime(takenAt(detail))}</span>
                {editDate && (
                  <form className="stack tight" style={{ marginTop: 6 }} onSubmit={async e => {
                    e.preventDefault()
                    if (!dateDraft) return
                    const iso = new Date(dateDraft).toISOString()
                    if (await update({ taken_at: iso }, 'Date updated')) setEditDate(false)
                  }}>
                    <input type="datetime-local" value={dateDraft} onChange={e => setDateDraft(e.target.value)} aria-label="Date and time" />
                    <div className="row"><button type="submit" className="btn sm primary" disabled={busy || !dateDraft}>Save date</button></div>
                  </form>
                )}
              </dd></div>
              <div><Icon name="image" size={16} /><dd><b className="ellipsis">{detail.name}</b><span>{bytes(detail.size || 0)}{w && h ? ` · ${w} × ${h}` : ''}{w && h ? ` · ${((w * h) / 1e6).toFixed(1)} MP` : ''}</span></dd></div>
              {(cam.make || cam.model) && <div><Icon name="monitor" size={16} /><dd><b>{[cam.make, cam.model].filter(Boolean).join(' ')}</b><span>{[cam.lens, cam.f_number ? 'ƒ/' + cam.f_number : '', cam.exposure ? cam.exposure + ' s' : '', cam.focal_length ? cam.focal_length + ' mm' : '', cam.iso ? 'ISO ' + cam.iso : ''].filter(Boolean).join(' · ')}</span></dd></div>}
              <div><Icon name="pin" size={16} /><dd>
                <div className="row" style={{ alignItems: 'center', gap: 6 }}>
                  <b className="grow">{[place.city, place.state].filter(Boolean).join(', ') || place.country || (place.lat != null && place.lon != null ? 'Custom location' : 'No location')}</b>
                  {!detail.trashed && <button type="button" className="btn ghost sm" onClick={() => {
                    setLatDraft(place.lat != null ? String(place.lat) : '')
                    setLonDraft(place.lon != null ? String(place.lon) : '')
                    setEditLoc(v => !v)
                  }}>{editLoc ? 'Cancel' : (place.lat != null ? 'Edit' : 'Add')}</button>}
                </div>
                {(place.city || place.lat != null) && <span>{place.city ? place.country : ''}{place.lat != null && place.lon != null && <> {place.city ? '· ' : ''}<a target="_blank" rel="noreferrer" href={`https://www.openstreetmap.org/?mlat=${place.lat}&mlon=${place.lon}#map=14/${place.lat}/${place.lon}`}>{place.lat.toFixed(4)}, {place.lon.toFixed(4)}</a></>}</span>}
                {editLoc && (
                  <form className="stack tight" style={{ marginTop: 6 }} onSubmit={async e => {
                    e.preventDefault()
                    const lat = parseFloat(latDraft), lon = parseFloat(lonDraft)
                    if (Number.isNaN(lat) || Number.isNaN(lon)) { setError('Enter valid latitude and longitude'); return }
                    if (await update({ lat, lon }, 'Location updated')) setEditLoc(false)
                  }}>
                    <div className="row" style={{ gap: 6 }}>
                      <input type="number" step="any" placeholder="Latitude" value={latDraft} onChange={e => setLatDraft(e.target.value)} aria-label="Latitude" />
                      <input type="number" step="any" placeholder="Longitude" value={lonDraft} onChange={e => setLonDraft(e.target.value)} aria-label="Longitude" />
                    </div>
                    <div className="row">
                      <button type="submit" className="btn sm primary" disabled={busy || !latDraft || !lonDraft}>Save location</button>
                      {place.lat != null && <button type="button" className="btn sm ghost" disabled={busy} onClick={async () => {
                        if (await update({ clear_location: true }, 'Location cleared')) setEditLoc(false)
                      }}>Clear</button>}
                    </div>
                  </form>
                )}
              </dd></div>
            </dl>
            {feature('faces').status !== 'unsupported' && !isVideo(detail)
              ? <FacesPanel key={asset.id} asset={detail} onChanged={() => photos.asset(asset.id).then(a => { setDetail(a); onUpdated(a) }).catch(() => {})} />
              : !!detail.people?.length && (
                <div className="info-people">
                  <h3>People</h3>
                  <div className="chips">{detail.people.map(p => <span key={p.id} className="chip">{p.name || 'Unnamed person'}</span>)}</div>
                </div>
              )}
            <div className="info-row"><span className="grow">Rating</span><Select value={detail.rating || 0} options={RATINGS} onChange={v => update({ rating: v || 0 })} label="Rating" size="sm" className="inline" /></div>
            <div className="row wrap">
              <button type="button" className="btn sm" disabled={busy} onClick={() => update({ archived: !detail.archived }, detail.archived ? 'Back in the library' : 'Archived')}><Icon name="archive" size={14} />{detail.archived ? 'Move to library' : 'Archive'}</button>
              {albumId && !detail.trashed && <button type="button" className="btn sm" disabled={busy} onClick={async () => {
                setBusy(true)
                try { await photos.updateAlbum(albumId, { cover_id: detail.id }); toast('Album cover updated'); onAlbumChanged?.() } catch (e) { setError(errMsg(e)) } finally { setBusy(false) }
              }}><Icon name="album" size={14} />Set as cover</button>}
              {albumId && !detail.trashed && <button type="button" className="btn sm" disabled={busy} onClick={async () => {
                setBusy(true)
                try { await photos.addAlbumActivity(albumId, { asset_id: detail.id, kind: 'like' }); toast('Liked in album') } catch (e) { setError(errMsg(e)) } finally { setBusy(false) }
              }}><Icon name="heart" size={14} />Like in album</button>}
              {detail.trashed && <button type="button" className="btn sm" onClick={restore}><Icon name="undo" size={14} />Restore</button>}
            </div>
            <LinkedFrom kind="photo" id={asset.id} />
          </aside>
        )}
      </div>
      {editing && (
        <div className="edit-bar">
          <div className="edit-note"><b>Edit photo</b><small>The original stays untouched. Saving replaces earlier edits.</small></div>
          <button type="button" className="vpill" onClick={() => setAngle((angle + 90) % 360)}><Icon name="rotate" size={15} />Rotate</button>
          <button type="button" className={`vpill ${mirror ? 'on' : ''}`} onClick={() => setMirror(!mirror)}><Icon name="flip" size={15} />Mirror</button>
          <label className="edit-crop">Crop <input type="range" min="0" max="40" value={crop} onChange={e => setCrop(+e.target.value)} /><span className="tnum">{crop}%</span></label>
          <label className="edit-crop">Light <input type="range" min="-80" max="80" value={brightness} onChange={e => setBrightness(+e.target.value)} /><span className="tnum">{brightness > 0 ? `+${brightness}` : brightness}</span></label>
          <label className="edit-crop">Contrast <input type="range" min="-80" max="80" value={contrast} onChange={e => setContrast(+e.target.value)} /><span className="tnum">{contrast > 0 ? `+${contrast}` : contrast}</span></label>
          <label className="edit-crop">Color <input type="range" min="-100" max="100" value={saturation} onChange={e => setSaturation(+e.target.value)} /><span className="tnum">{saturation > 0 ? `+${saturation}` : saturation}</span></label>
          <span className="spacer" />
          <button type="button" className="vpill" disabled={busy} onClick={revert}>Revert to original</button>
          <button type="button" className="vpill" onClick={() => setEditing(false)}>Cancel</button>
          <button type="button" className="btn primary" disabled={busy || (!angle && !mirror && !crop && !brightness && !contrast && !saturation)} onClick={saveEdits}>{busy ? 'Saving…' : 'Save edits'}</button>
        </div>
      )}
      {confirm && <Confirm title={detail.trashed ? 'Delete this photo for good?' : 'Move this photo to Recently deleted?'}
        message={detail.trashed ? 'The original is removed from your library. This can’t be undone.' : 'You can restore it from Recently deleted until the trash is emptied.'}
        confirmLabel={detail.trashed ? 'Delete forever' : 'Move to trash'} onCancel={() => setConfirm(false)} onConfirm={remove} />}
    </div>, document.body)
}
