// Every list of photos: the library, favorites, videos, recently added, archive, trash,
// search results, an album, a person and a place.
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { isAbort, photos } from '../lib/api'
import { useApp } from '../lib/app-context'
import type { GalleryView } from '../lib/nav'
import { type Grouping, isVideo, plural, thumb } from '../lib/photos'
import type { Album, Asset, Person, PhotoQuery } from '../lib/types'
import { AlbumActivityDialog, AlbumPeopleDialog, AlbumPicker, ShareDialog } from '../components/dialogs'
import { Icon } from '../components/icons'
import { MergePeopleDialog } from '../components/MergePeople'
import { Crumb, usePageTitle } from '../components/Layout'
import { NeedsLibrary } from '../components/Library'
import { PhotoTimeline } from '../components/PhotoTimeline'
import { PhotoGrid } from '../components/PhotoGrid'
import { Select } from '../components/Select'
import { Viewer } from '../components/Viewer'
import { LinkedFrom } from '../pocket-ui/LinkedFrom'
import { Confirm, Empty, Loading, MenuButton, PageHeader, Prompt, Segmented, errMsg, useToast } from '../components/ui'

const SUB: Partial<Record<GalleryView, string>> = {
  favorites: 'The photos you love most.',
  videos: 'Every clip in your library.',
  recent: 'The newest arrivals, in the order they came in.',
  archive: 'Hidden from the library, kept safe.',
  locked: 'Hidden from your timeline, search, albums, memories and sharing.',
  partner: 'Read-only photos shared with you by your household partner.',
  trash: 'Restore what you want to keep. Immich empties the trash after its retention period.',
}
const GROUPINGS: { value: Grouping; label: string }[] = [{ value: 'all', label: 'All' }, { value: 'day', label: 'Days' }, { value: 'month', label: 'Months' }, { value: 'year', label: 'Years' }]
const SEARCH_IN = [{ value: 'smart', label: 'What is in the photo', feature: 'smart_search' as const }, { value: 'metadata', label: 'Names, places, albums, people', native: true }, { value: 'filename', label: 'File names' }, { value: 'ocr', label: 'Text in photos', feature: 'ocr' as const }]
const MEDIA = [{ value: '', label: 'Photos and videos' }, { value: 'IMAGE', label: 'Photos' }, { value: 'VIDEO', label: 'Videos' }]

async function warmThumbnails(assets: Asset[], signal: AbortSignal) {
  if (signal.aborted) return
  await new Promise<void>(resolve => {
    const images: HTMLImageElement[] = []
    let remaining = assets.length
    const finish = () => {
      clearTimeout(timer)
      signal.removeEventListener('abort', finish)
      for (const image of images) { image.onload = null; image.onerror = null }
      resolve()
    }
    const timer = window.setTimeout(finish, 1500)
    signal.addEventListener('abort', finish, { once: true })
    if (!remaining) { finish(); return }
    for (const asset of assets) {
      const image = new Image()
      images.push(image)
      image.onload = image.onerror = () => { if (--remaining === 0) finish() }
      image.src = thumb(asset)
    }
  })
}

export default function Gallery({ view }: { view: GalleryView }) {
  return <NeedsLibrary><GalleryInner view={view} /></NeedsLibrary>
}

function GalleryInner({ view }: { view: GalleryView }) {
  const { id = '', place = '', email = '' } = useParams()
  const [sp, setSp] = useSearchParams()
  const navigate = useNavigate()
  const { version, bump, grouping, setGrouping, density, setDensity, albums, feature, features } = useApp()
  const native = features?.driver === 'native'
  // search modes the library has: hidden when it has none, disabled with the reason when it needs an add-on or is down
  const searchModes = SEARCH_IN.filter(o => (!o.feature || feature(o.feature).status !== 'unsupported') && (!o.native || native)).map(o => {
    const f = o.feature ? feature(o.feature) : { status: 'ok' }
    return { value: o.value, label: f.status === 'ok' ? o.label : `${o.label} (${f.status === 'unavailable' ? 'temporarily unavailable' : 'not switched on'})`, disabled: f.status !== 'ok' }
  })
  const smartOK = feature('smart_search').status === 'ok'
  const { toast } = useToast()
  const [assets, setAssets] = useState<Asset[]>([])
  const [next, setNext] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [replacing, setReplacing] = useState(false)
  const scrollAfterLoad = useRef(false)
  const scrollOnCommit = useRef(false)
  const [error, setError] = useState('')
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [selecting, setSelecting] = useState(false)
  const [viewer, setViewer] = useState<number | null>(null)
  const [order, setOrder] = useState<'desc' | 'asc'>('desc')
  const [dialog, setDialog] = useState<'album' | 'share' | 'share-album' | 'album-people' | 'album-activity' | 'edit-desc' | 'trash' | 'delete' | 'rename' | 'delete-album' | 'name-person' | 'merge-people' | null>(null)
  const [busy, setBusy] = useState(false)
  const [person, setPerson] = useState<Person | null>(null)
  // ?photo=<id>: one photo opened from a link (Pocket AI "@photos #…", other apps)
  const linked = /^[0-9a-f-]{36}$/i.test(sp.get('photo') || '') ? sp.get('photo')! : ''
  const [single, setSingle] = useState<Asset | null>(null)
  useEffect(() => {
    if (!linked) { setSingle(null); return }
    let live = true
    photos.asset(linked).then(a => { if (live) setSingle(a) }).catch(e => { if (live) toast(errMsg(e), 'err') })
    return () => { live = false }
  }, [linked]) // eslint-disable-line react-hooks/exhaustive-deps
  const closeSingle = () => { setSingle(null); setSp(p => { const n = new URLSearchParams(p); n.delete('photo'); return n }, { replace: true }) }
  const generation = useRef(0)
  const abort = useRef<AbortController | null>(null)

  const [timelineOpen, setTimelineOpen] = useState(false)
  const jumpDate = view === 'library' && /^\d{4}(-\d{2})?$/.test(sp.get('date') || '') ? sp.get('date')! : ''
  const [visibleMonth, setVisibleMonth] = useState('')
  const q = sp.get('q') || ''
  const plainIn = smartOK ? 'smart' : native ? 'metadata' : 'filename'
  const searchIn = sp.get('in') || plainIn
  const type = sp.get('type') || ''
  const from = sp.get('from') || ''
  const until = sp.get('until') || ''
  const peopleParam = sp.get('people') || ''
  const personIds = useMemo(() => peopleParam ? peopleParam.split(',').filter(Boolean) : [], [peopleParam])
  const country = sp.get('country') || ''
  const model = sp.get('model') || ''
  const ratingMin = Number(sp.get('rating') || '0') || 0
  const [allPeople, setAllPeople] = useState<Person[]>([])
  useEffect(() => {
    if (view !== 'search' || allPeople.length) return
    photos.people(1, 200).then(r => setAllPeople(r.items || [])).catch(() => {})
  }, [view, allPeople.length])
  const hasSearchFilter = !!(q || type || from || until || personIds.length || country || model || ratingMin)
  const album: Album | undefined = view === 'album' ? albums.find(a => a.id === id) : undefined
  const city = decodeURIComponent(place)
  const partnerEmail = decodeURIComponent(email)
  const smart = view === 'search' && !!q && searchIn === 'smart'
  const scope = JSON.stringify([view, id, city, partnerEmail, type, from, until, q, searchIn, peopleParam, country, model, ratingMin])
  const previousScope = useRef(scope)

  useEffect(() => {
    if (view !== 'person') { setPerson(null); return }
    photos.person(id).then(setPerson).catch(() => setPerson(null))
  }, [view, id, version])

  usePageTitle(
    view === 'album' ? <Crumb to="/albums" parent="Albums">{album?.name || 'Album'}</Crumb>
      : view === 'person' ? <Crumb to="/people" parent="People">{person?.name || 'Someone'}</Crumb>
        : view === 'place' ? <Crumb to="/places" parent="Places">{city}</Crumb>
          : view === 'partner' ? <Crumb to="/sharing" parent="Sharing">{partnerEmail}</Crumb>
            : null,
    [view, album?.name, person?.name, city, partnerEmail],
  )

  // Pocket's library query (the same whichever library is behind Photos)
  const query = useCallback((): PhotoQuery => {
    const f: PhotoQuery = { limit: 120 }
    if (view === 'trash') f.trashed = true
    else if (view === 'locked') f.locked = true
    else if (view === 'partner') f.partner_email = partnerEmail
    else if (view === 'archive') f.archived = true
    else if (!['album', 'person', 'search', 'place'].includes(view)) f.archived = false
    if (view === 'favorites') f.favorite = true
    if (view === 'videos' || type) f.kind = view === 'videos' || type === 'VIDEO' ? 'video' : 'image'
    if (view === 'album') f.album_id = id
    if (view === 'person') f.person_id = id
    if (view === 'place') f.city = city
    if (from) f.from = new Date(from + 'T00:00:00').toISOString()
    if (until) f.until = new Date(until + 'T23:59:59').toISOString()
    if (view === 'search') {
      if (personIds.length === 1) f.person_id = personIds[0]
      else if (personIds.length > 1) f.person_ids = personIds
      if (country) f.country = country
      if (model) f.model = model
      if (ratingMin > 0) f.rating_min = ratingMin
    }
    if (jumpDate) {
      const year = Number(jumpDate.slice(0, 4)), month = jumpDate.length === 7 ? Number(jumpDate.slice(5)) : 12
      delete f.from; delete f.until
      f.before = new Date(year, month, 1).toISOString()
    }
    if (view === 'search' && q) { f.text = q; f.match = searchIn === 'ocr' ? 'ocr' : searchIn === 'filename' ? 'filename' : searchIn === 'metadata' ? 'metadata' : 'smart' }
    return f
  }, [view, id, city, partnerEmail, type, from, until, q, searchIn, jumpDate, personIds, country, model, ratingMin])

  const load = useCallback(async (cursor?: string) => {
    const g = generation.current
    if (!cursor) abort.current?.abort()
    const c = new AbortController()
    abort.current = c
    setLoading(true); setReplacing(!cursor); setError('')
    try {
      const body: PhotoQuery = { ...query(), ...(smart ? {} : { ...(cursor ? { cursor } : {}), sort: view === 'recent' ? 'added' : 'taken', order: jumpDate ? 'desc' : order }) }
      const v = await photos.search(body, c.signal)
      if (g !== generation.current || c.signal.aborted) return
      if (!cursor && scrollAfterLoad.current) {
        // Warm the first screen before swapping grids, so new thumbnails don't flash blank.
        await warmThumbnails(v.items.slice(0, 18), c.signal)
        if (g !== generation.current || c.signal.aborted) return
        scrollOnCommit.current = true
        scrollAfterLoad.current = false
      }
      setAssets(old => {
        if (!cursor) return v.items
        const seen = new Set(old.map(o => o.id)) // one pass, however long the list already is
        return [...old, ...v.items.filter(a => !seen.has(a.id))]
      })
      // A smart search shows its best matches on one page.
      setNext(smart ? null : v.next || null)
    } catch (e) {
      if (!isAbort(e) && g === generation.current) { setError(errMsg(e)); scrollAfterLoad.current = false }
    } finally { if (g === generation.current) { setLoading(false); setReplacing(false) } }
  }, [query, smart, order, view, jumpDate])

  useEffect(() => {
    generation.current++
    // A date jump or refresh keeps the current grid mounted while its replacement loads.
    if (previousScope.current !== scope) { setAssets([]); scrollAfterLoad.current = false }
    previousScope.current = scope
    setNext(null); setVisibleMonth(''); setSelected(new Set()); setSelecting(false); setViewer(null)
    if (view === 'search' && !hasSearchFilter) { setAssets([]); setLoading(false); setReplacing(false); return }
    load()
    return () => abort.current?.abort()
  }, [load, version]) // eslint-disable-line react-hooks/exhaustive-deps

  useLayoutEffect(() => {
    if (!scrollOnCommit.current) return
    scrollOnCommit.current = false
    document.querySelector('.content')?.scrollTo({ top: 0, behavior: 'instant' })
  }, [assets])

  // more as the end of the page comes into view
  const sentinel = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const el = sentinel.current
    if (!el || !next) return
    const io = new IntersectionObserver(es => { if (es[0].isIntersecting && !loading) load(next) }, { rootMargin: '800px' })
    io.observe(el)
    return () => io.disconnect()
  }, [next, loading, load])

  useEffect(() => {
    const h = (e: KeyboardEvent) => {
      if (replacing) return
      if ((e.target as HTMLElement).closest('input,textarea') || document.querySelector('.modal-backdrop, .palette-backdrop, .viewer')) return
      if ((e.metaKey || e.ctrlKey) && e.key === 'a') { e.preventDefault(); setSelected(new Set(assets.map(a => a.id))); setSelecting(true) }
      if (e.key === 'Escape' && (selected.size || selecting)) { setSelected(new Set()); setSelecting(false) }
    }
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [assets, selected, selecting, replacing])

  const jumpToDate = (date: string) => {
    if (date === jumpDate && order === 'desc') {
      document.querySelector('.content')?.scrollTo({ top: 0, behavior: 'instant' })
      setVisibleMonth('')
      return
    }
    scrollAfterLoad.current = true
    setOrder('desc')
    setVisibleMonth('')
    setSp(prev => { const next = new URLSearchParams(prev); if (date) next.set('date', date); else next.delete('date'); return next })
  }
  // The month at the top of the screen (the grid works it out from its layout, as it scrolls).
  const followMonth = view === 'library' && !replacing ? setVisibleMonth : undefined

  const ids = [...selected]
  const done = (msg: string) => { toast(msg); setSelected(new Set()); setSelecting(false); setDialog(null); bump() }
  async function act(action: 'favorite' | 'unfavorite' | 'archive' | 'unarchive' | 'trash' | 'delete' | 'restore' | 'remove' | 'lock' | 'unlock') {
    if (!ids.length) return
    setBusy(true)
    try {
      if (action === 'trash' || action === 'delete') await photos.trash(ids, action === 'delete')
      else if (action === 'restore') await photos.restore(ids)
      else if (action === 'lock') await photos.lockAssets(ids)
      else if (action === 'unlock') await photos.unlockAssets(ids)
      else if (action === 'remove') {
        const r = await photos.removeFromAlbum(id, ids)
        if (r?.failed?.length) throw new Error('Some photos could not be removed. Refresh the album and try again.')
      } else await photos.updateMany(ids, action === 'favorite' || action === 'unfavorite' ? { favorite: action === 'favorite' } : { archived: action === 'archive' })
      done({ trash: 'Moved to Recently deleted', delete: 'Deleted for good', restore: 'Restored', remove: 'Removed from the album', favorite: 'Added to favorites', unfavorite: 'Removed from favorites', archive: 'Archived', unarchive: 'Back in the library', lock: 'Moved to Locked folder', unlock: 'Moved back to library' }[action])
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  async function downloadZip() {
    setBusy(true)
    try {
      const blob = await photos.download(ids)
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url; a.download = 'Pocket Photos.zip'; a.click()
      setTimeout(() => URL.revokeObjectURL(url), 60000)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const selectedImages = useMemo(() => assets.filter(a => selected.has(a.id) && !isVideo(a)), [assets, selected])
  const canCreate = native && selectedImages.length >= 2 && selectedImages.length <= 9 && selectedImages.length === ids.length
  async function createItem(kind: 'collage' | 'animation') {
    if (!canCreate) return
    setBusy(true)
    try {
      const created = kind === 'collage' ? await photos.createCollage(ids) : await photos.createAnimation(ids)
      done(kind === 'collage' ? `Collage saved (${created.name})` : `Animation saved (${created.name})`)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }

  const setParam = (k: string, v: string) => { const n = new URLSearchParams(sp); if (v) n.set(k, v); else n.delete(k); setSp(n, { replace: true }) }
  const title = view === 'library' ? 'All photos' : view === 'search' ? (q ? `“${q}”` : 'Search') : view === 'album' ? album?.name || 'Album' : view === 'person' ? person?.name || 'Someone' : view === 'place' ? city : view === 'partner' ? partnerEmail : { favorites: 'Favorites', videos: 'Videos', recent: 'Recently added', archive: 'Archive', locked: 'Locked folder', trash: 'Recently deleted' }[view as string] || ''
  const count = assets.length ? `${plural(assets.length, 'item')}${next ? '+' : ''}` : ''
  const sub = view === 'album' ? [album?.description, count].filter(Boolean).join(' · ') : [SUB[view], count].filter(Boolean).join(' · ')
  const picking = selecting || selected.size > 0

  const headerActions = (
    <>
      {view === 'album' && <>
        {native && <button type="button" className="btn" onClick={() => setDialog('album-activity')}><Icon name="activity" size={15} />Activity</button>}
        <button type="button" className="btn" onClick={() => setDialog('album-people')}><Icon name="users" size={15} />People</button>
        {feature('shared_links').status !== 'unsupported' && <button type="button" className="btn" onClick={() => setDialog('share-album')}><Icon name="link" size={15} />Share</button>}
        <MenuButton label="Album options" items={[
          { label: 'Rename…', icon: 'edit', onSelect: () => setDialog('rename') },
          ...(native ? [{ label: album?.description ? 'Edit description…' : 'Add description…', icon: 'text' as const, onSelect: () => setDialog('edit-desc') }] : []),
          'sep',
          { label: 'Delete album…', icon: 'trash', danger: true, onSelect: () => setDialog('delete-album') },
        ]}><Icon name="more" size={18} /></MenuButton>
      </>}
      {view === 'person' && <>
        <button type="button" className="btn" onClick={() => setDialog('name-person')}><Icon name="edit" size={15} />{person?.name ? 'Rename' : 'Add a name'}</button>
        {person && <MenuButton label="Person options" items={[
          { label: 'Same person as…', icon: 'users', onSelect: () => setDialog('merge-people') },
          { label: person.hidden ? 'Show in People' : 'Hide from People', icon: person.hidden ? 'eye' : 'eye-off', onSelect: async () => {
            try { const p = await photos.hidePerson(person.id, !person.hidden); setPerson(p); bump(); toast(p.hidden ? 'Hidden from People' : 'Shown in People') } catch (e) { toast(errMsg(e), 'err') }
          } },
        ]}><Icon name="more" size={18} /></MenuButton>}
      </>}
    </>
  )

  return (
    <div className={`page gallery ${view === 'library' ? 'timeline-layout' : ''}`}>
      <div className="gallery-main">
      <PageHeader title={title} sub={sub} actions={view === 'album' || view === 'person' ? headerActions : undefined} />
      {view === 'album' && id && <LinkedFrom kind="album" id={id} className="album-linked" />}
      {view === 'search' && (
        <div className="search-bar">
          <form className="search-field" onSubmit={e => { e.preventDefault(); setParam('q', (new FormData(e.currentTarget).get('q') as string || '').trim()) }}>
            <Icon name="search" size={16} />
            <input name="q" key={q} defaultValue={q} placeholder="A beach at sunset, a red car, a birthday cake…" aria-label="Search photos" />
          </form>
          <div className="search-filters">
            <Select value={searchIn} options={searchModes} onChange={v => setParam('in', v === plainIn ? '' : v)} label="Search in" size="sm" className="inline" />
            <Select value={type} options={MEDIA} onChange={v => setParam('type', v)} label="Media" size="sm" className="inline" />
            {native && <Select value={String(ratingMin)} options={[{ value: '0', label: 'Any rating' }, { value: '5', label: '5★' }, { value: '4', label: '4★+' }, { value: '3', label: '3★+' }, { value: '2', label: '2★+' }, { value: '1', label: '1★+' }]} onChange={v => setParam('rating', v === '0' ? '' : v)} label="Min rating" size="sm" className="inline" />}
            {native && !!allPeople.length && (
              <Select value="" options={[{ value: '', label: personIds.length ? `People (${personIds.length})` : 'Add person…' }, ...allPeople.filter(p => !personIds.includes(p.id)).map(p => ({ value: p.id, label: p.name || 'Unnamed person' }))]} onChange={v => {
                if (!v) return
                setParam('people', [...personIds, v].join(','))
              }} label="People" size="sm" className="inline" />
            )}
            {native && <label className="date-filter"><span>Country</span><input type="text" placeholder="Austria…" value={country} onChange={e => setParam('country', e.target.value)} style={{ width: 110 }} /></label>}
            {native && <label className="date-filter"><span>Camera</span><input type="text" placeholder="iPhone, Sony…" value={model} onChange={e => setParam('model', e.target.value)} style={{ width: 120 }} /></label>}
            <label className="date-filter"><span>From</span><input type="date" value={from} onChange={e => setParam('from', e.target.value)} /></label>
            <label className="date-filter"><span>Until</span><input type="date" value={until} onChange={e => setParam('until', e.target.value)} /></label>
            {(type || from || until || sp.get('in') || personIds.length > 0 || country || model || ratingMin > 0) && <button type="button" className="btn ghost sm" onClick={() => setSp(q ? { q } : {}, { replace: true })}>Clear filters</button>}
          </div>
          {personIds.length > 0 && (
            <div className="chips" style={{ marginTop: 8 }}>
              {personIds.map(pid => {
                const name = allPeople.find(p => p.id === pid)?.name || 'Someone'
                return <button key={pid} type="button" className="chip" onClick={() => setParam('people', personIds.filter(x => x !== pid).join(','))}>{name} ×</button>
              })}
            </div>
          )}
        </div>
      )}

      {picking ? (
        <div className="select-bar" role="toolbar" aria-label="Selection">
          <button type="button" className="btn ghost icon-only sm" aria-label="Clear selection" title="Clear selection (esc)" onClick={() => { setSelected(new Set()); setSelecting(false) }}><Icon name="x" size={16} /></button>
          <b className="tnum">{selected.size ? `${selected.size} selected` : 'Select photos'}</b>
          <button type="button" className="btn ghost sm" onClick={() => setSelected(new Set(assets.map(a => a.id)))}>Select all</button>
          <span className="spacer" />
          {view === 'trash' ? <>
            <button type="button" className="btn sm" disabled={busy || !ids.length} onClick={() => act('restore')}><Icon name="undo" size={14} />Restore</button>
            <button type="button" className="btn sm danger" disabled={busy || !ids.length} onClick={() => setDialog('delete')}><Icon name="trash" size={14} />Delete forever</button>
          </> : view === 'locked' ? <>
            <button type="button" className="btn sm" disabled={busy || !ids.length} onClick={() => act('unlock')}><Icon name="undo" size={14} />Move to library</button>
            <button type="button" className="btn ghost icon-only sm" disabled={!ids.length || busy} aria-label="Download selected photos as ZIP" title="Download as ZIP" onClick={downloadZip}><Icon name="download" size={17} /></button>
            <button type="button" className="btn ghost icon-only sm" disabled={!ids.length} aria-label="Move to recently deleted" title="Delete" onClick={() => setDialog('trash')}><Icon name="trash" size={17} /></button>
          </> : view === 'partner' ? <>
            <button type="button" className="btn ghost icon-only sm" disabled={!ids.length || busy} aria-label="Download selected photos as ZIP" title="Download as ZIP" onClick={downloadZip}><Icon name="download" size={17} /></button>
          </> : <>
            <button type="button" className="btn ghost icon-only sm" disabled={!ids.length || busy} aria-label={view === 'favorites' ? 'Remove from favorites' : 'Add to favorites'} title={view === 'favorites' ? 'Remove from favorites' : 'Add to favorites'} onClick={() => act(view === 'favorites' ? 'unfavorite' : 'favorite')}><Icon name="heart" size={17} /></button>
            <button type="button" className="btn ghost icon-only sm" disabled={!ids.length} aria-label="Add to album" title="Add to album" onClick={() => setDialog('album')}><Icon name="album" size={17} /></button>
            <button type="button" className="btn ghost icon-only sm" disabled={!ids.length} aria-label="Share selected photos" title="Share" hidden={feature('shared_links').status === 'unsupported'} onClick={() => setDialog('share')}><Icon name="link" size={17} /></button>
            <button type="button" className="btn ghost icon-only sm" disabled={!ids.length || busy} aria-label="Download selected photos as ZIP" title="Download as ZIP" onClick={downloadZip}><Icon name="download" size={17} /></button>
            <button type="button" className="btn ghost icon-only sm" disabled={!ids.length || busy} aria-label={view === 'archive' ? 'Move to library' : 'Archive'} title={view === 'archive' ? 'Move to library' : 'Archive'} onClick={() => act(view === 'archive' ? 'unarchive' : 'archive')}><Icon name="archive" size={17} /></button>
            {canCreate && <button type="button" className="btn sm" disabled={busy} title="Create photo collage" onClick={() => createItem('collage')}><Icon name="grid" size={14} />Collage</button>}
            {canCreate && <button type="button" className="btn sm" disabled={busy} title="Create animated slideshow" onClick={() => createItem('animation')}><Icon name="sparkles" size={14} />Animate</button>}
            {native && <button type="button" className="btn ghost icon-only sm" disabled={!ids.length || busy} aria-label="Move to locked folder" title="Move to locked folder" onClick={() => act('lock')}><Icon name="lock" size={17} /></button>}
            {view === 'album' && <button type="button" className="btn ghost icon-only sm" disabled={!ids.length || busy} aria-label="Remove from this album" title="Remove from this album" onClick={() => act('remove')}><Icon name="minus" size={17} /></button>}
            <button type="button" className="btn ghost icon-only sm" disabled={!ids.length} aria-label="Move to recently deleted" title="Delete" onClick={() => setDialog('trash')}><Icon name="trash" size={17} /></button>
          </>}
        </div>
      ) : (assets.length > 0 || view !== 'search') && (
        <div className="gallery-tools">
          {smart ? <span className="muted small">Best matches first</span> : <Segmented value={grouping} onChange={setGrouping} options={GROUPINGS} size="sm" label="Group photos" />}
          <span className="spacer" />
          {view === 'library' && <button type="button" className="btn sm timeline-mobile-toggle" aria-controls="photo-timeline" aria-expanded={timelineOpen} onClick={() => setTimelineOpen(o => !o)}><Icon name="clock" size={14} />Timeline</button>}
          {view !== 'recent' && !smart && <Select value={order} options={[{ value: 'desc', label: 'Newest first' }, { value: 'asc', label: 'Oldest first' }]} onChange={v => { if (jumpDate) jumpToDate(''); setOrder(v) }} label="Sort photos" size="sm" className="ghost inline sort-select" width={170} />}
          <button type="button" className="btn ghost icon-only sm" aria-label={density === 'compact' ? 'Larger thumbnails' : 'Smaller thumbnails'} title={density === 'compact' ? 'Larger thumbnails' : 'Smaller thumbnails'} onClick={() => setDensity(density === 'compact' ? 'comfortable' : 'compact')}><Icon name={density === 'compact' ? 'zoom-in' : 'grid'} size={16} /></button>
          <button type="button" className="btn sm" onClick={() => setSelecting(true)} disabled={!assets.length || replacing}><Icon name="check-circle" size={14} />Select</button>
        </div>
      )}

      {view === 'library' && <div className="timeline-position"><span>{jumpDate ? <>Browsing from {jumpDate.length === 7 ? new Date(Number(jumpDate.slice(0, 4)), Number(jumpDate.slice(5)) - 1, 1).toLocaleDateString(undefined, { month: 'long', year: 'numeric' }) : jumpDate}</> : 'Latest photos'}</span><button type="button" className="btn ghost sm" style={{ visibility: jumpDate ? 'visible' : 'hidden' }} onClick={() => jumpToDate('')}>Back to latest</button></div>}
      {error && <div className="callout danger"><Icon name="alert" size={15} /><span className="grow">{error}</span><button type="button" className="btn sm" onClick={() => load()}>Try again</button></div>}
      {assets.length > 0 && <div className="gallery-results" aria-busy={replacing}>
        {replacing && <span className="gallery-refresh-status" role="status">Loading photos…</span>}
        <div inert={replacing || undefined}><PhotoGrid assets={assets} grouping={smart ? 'all' : grouping} selected={selected} setSelected={setSelected} selecting={selecting} onOpen={setViewer} onTopMonth={followMonth} /></div>
      </div>}
      {loading && (!assets.length || !replacing) && <Loading label={assets.length ? 'Loading more…' : 'Loading your moments…'} />}
      {!loading && !error && !assets.length && (
        view === 'search' && !hasSearchFilter
          ? <Empty icon="search" title="Find the moment you have in mind">Describe what is in the photo — “sunset over the sea”, “a dog in the snow” — or search file names and text in photos.</Empty>
          : <Empty icon={view === 'trash' ? 'trash' : view === 'favorites' ? 'heart' : view === 'videos' ? 'video' : 'image'} title={view === 'search' ? 'No photos found' : view === 'trash' ? 'Nothing was deleted recently' : view === 'favorites' ? 'No favorites yet' : 'A little room for memories'}>
            {view === 'search' ? 'Try another description or other filters.' : view === 'library' ? <>Upload photos, or bring them in from <a href="/sources/files" onClick={e => { e.preventDefault(); navigate('/sources/files') }}>Pocket Files</a>.</> : view === 'favorites' ? 'Tap the heart on a photo to keep it here.' : 'Photos you add here will show up in this view.'}
          </Empty>
      )}
      <div ref={sentinel} />
      {next && !loading && <div className="center"><button type="button" className="btn" onClick={() => load(next)}>Load more</button></div>}

      {viewer !== null && assets[viewer] && <Viewer assets={assets} index={viewer} setIndex={setViewer} onClose={() => setViewer(null)}
        albumId={view === 'album' ? id : undefined} onAlbumChanged={bump}
        onUpdated={a => setAssets(old => old.map(x => (x.id === a.id ? { ...x, ...a } : x)))} onRemoved={() => { setViewer(null); bump() }} />}
      {single && viewer === null && <Viewer assets={[single]} index={0} setIndex={() => {}} onClose={closeSingle}
        onUpdated={a => setSingle(old => (old ? { ...old, ...a } : old))} onRemoved={() => { closeSingle(); bump() }} />}
      {dialog === 'album' && <AlbumPicker ids={ids} onClose={() => setDialog(null)} onDone={() => { setDialog(null); setSelected(new Set()); setSelecting(false) }} />}
      {dialog === 'share' && <ShareDialog ids={ids} onClose={() => setDialog(null)} />}
      {dialog === 'share-album' && <ShareDialog albumId={id} onClose={() => setDialog(null)} />}
      {dialog === 'album-people' && <AlbumPeopleDialog albumId={id} onClose={() => { setDialog(null); bump() }} />}
      {dialog === 'trash' && <Confirm title={`Move ${plural(ids.length, 'item')} to Recently deleted?`} message="You can restore them from Recently deleted." confirmLabel="Move to trash" onCancel={() => setDialog(null)} onConfirm={() => act('trash')} />}
      {dialog === 'delete' && <Confirm title={`Delete ${plural(ids.length, 'item')} for good?`} message="The originals are removed from your library. This can’t be undone." confirmLabel="Delete forever" onCancel={() => setDialog(null)} onConfirm={() => act('delete')} />}
      {dialog === 'rename' && <Prompt title="Rename album" label="Album name" value={album?.name} onClose={() => setDialog(null)} onDone={async name => {
        try { await photos.renameAlbum(id, name); setDialog(null); bump(); toast('Album renamed') } catch (e) { toast(errMsg(e), 'err') }
      }} />}
      {dialog === 'edit-desc' && <Prompt title="Album description" label="Description" value={album?.description || ''} onClose={() => setDialog(null)} onDone={async description => {
        try { await photos.updateAlbum(id, { description }); setDialog(null); bump(); toast('Description saved') } catch (e) { toast(errMsg(e), 'err') }
      }} />}
      {dialog === 'album-activity' && <AlbumActivityDialog albumId={id} albumName={album?.name || 'Album'} onClose={() => setDialog(null)} />}
      {dialog === 'delete-album' && <Confirm title={`Delete “${album?.name || 'this album'}”?`} message="The album goes away. The photos in it stay in your library." confirmLabel="Delete album" onCancel={() => setDialog(null)} onConfirm={async () => {
        try { await photos.deleteAlbum(id); setDialog(null); bump(); navigate('/albums'); toast('Album deleted') } catch (e) { toast(errMsg(e), 'err') }
      }} />}
      {dialog === 'merge-people' && person && <MergePeopleDialog person={person} onClose={() => setDialog(null)} onDone={() => { setDialog(null); photos.person(id).then(setPerson).catch(() => {}); bump() }} />}
      {dialog === 'name-person' && <Prompt title={person?.name ? 'Rename' : 'Who is this?'} label="Name" value={person?.name} onClose={() => setDialog(null)} onDone={async name => {
        try { await photos.renamePerson(id, name); setDialog(null); bump(); toast('Saved') } catch (e) { toast(errMsg(e), 'err') }
      }} />}
      </div>
      {view === 'library' && <PhotoTimeline active={visibleMonth || jumpDate} onJump={jumpToDate} mobileOpen={timelineOpen} onClose={() => setTimelineOpen(false)} />}
    </div>
  )
}
