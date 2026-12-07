// The faces on a photo, in the viewer's details: who each one is, and a
// dialog to put them right (another person, a new person, nobody, not a face,
// a face it missed drawn by hand, the face that shows a person).
import { useEffect, useMemo, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { isAbort, photos } from '../lib/api'
import { useApp } from '../lib/app-context'
import { thumb } from '../lib/photos'
import type { Asset, Face, Person } from '../lib/types'
import { Icon } from './icons'
import { Select } from './Select'
import { Loading, Modal, errMsg, useToast } from './ui'

type Box = Face['box']

/** A square around a face, as a CSS background of the photo's preview. */
function faceStyle(src: string, box: Box, w = 1, h = 1): React.CSSProperties {
  const W = w || 1, H = h || 1
  const side = Math.min(Math.max((box[2] - box[0]) * W, (box[3] - box[1]) * H) * 1.3, W, H)
  const cx = ((box[0] + box[2]) / 2) * W, cy = ((box[1] + box[3]) / 2) * H
  const x = Math.max(0, Math.min(cx - side / 2, W - side)) / W, y = Math.max(0, Math.min(cy - side / 2, H - side)) / H
  const sw = side / W, sh = side / H
  return {
    backgroundImage: `url("${src}")`,
    backgroundSize: `${100 / sw}% ${100 / sh}%`,
    backgroundPosition: `${sw < 1 ? (x / (1 - sw)) * 100 : 0}% ${sh < 1 ? (y / (1 - sh)) * 100 : 0}%`,
  }
}

export function FaceCrop({ asset, box, size = 34 }: { asset: Asset; box: Box; size?: number }) {
  return <span className="face-crop" style={{ width: size, height: size, ...faceStyle(thumb(asset.id, 'preview', false), box, asset.width, asset.height) }} aria-hidden />
}

/** The People part of the viewer's details. */
export function FacesPanel({ asset, onChanged }: { asset: Asset; onChanged: () => void }) {
  const [faces, setFaces] = useState<Face[] | null>(null)
  const [edit, setEdit] = useState(false)
  const load = (signal?: AbortSignal) => photos.faces(asset.id, signal).then(r => setFaces(r.items)).catch(e => { if (!isAbort(e)) setFaces([]) })
  useEffect(() => { const c = new AbortController(); setFaces(null); load(c.signal); return () => c.abort() }, [asset.id]) // eslint-disable-line react-hooks/exhaustive-deps
  // one chip per person (two faces of one person: one chip)
  const named = (faces?.filter(f => f.person_id) || []).filter((f, i, all) => all.findIndex(x => x.person_id === f.person_id) === i)
  const unknown = faces?.filter(f => !f.person_id).length || 0
  return (
    <div className="info-people">
      <div className="row"><h3 className="grow">People</h3>
        {faces && <button type="button" className="btn sm ghost" onClick={() => setEdit(true)}><Icon name="edit" size={13} />{faces.length ? 'Edit faces' : 'Tag a face'}</button>}
      </div>
      {faces && faces.length > 0 ? (
        <div className="chips">
          {named.map(f => <Link key={f.id} to={`/people/${f.person_id}`} className="chip face-chip"><FaceCrop asset={asset} box={f.box} size={20} />{f.person_name || 'Unnamed person'}</Link>)}
          {unknown > 0 && <button type="button" className="chip face-chip muted" onClick={() => setEdit(true)}>{unknown === 1 ? '1 face, nobody yet' : `${unknown} faces, nobody yet`}</button>}
        </div>
      ) : !!asset.people?.length && <div className="chips">{asset.people.map(p => <span key={p.id} className="chip">{p.name || 'Unnamed person'}</span>)}</div>}
      {edit && <FaceEditor asset={asset} onClose={() => setEdit(false)} onChanged={() => { load(); onChanged() }} />}
    </div>
  )
}

const NEW = '__new'
const NOBODY = '__nobody'

/** Every face on the photo, boxed on it; each can be put right, and a missed face drawn. */
export function FaceEditor({ asset, onClose, onChanged }: { asset: Asset; onClose: () => void; onChanged: () => void }) {
  const { toast } = useToast()
  // Immich keeps every face on someone: "nobody" is only for the Pocket library
  const immich = (useApp().features?.driver || '').startsWith('immich')
  const [faces, setFaces] = useState<Face[] | null>(null)
  const [people, setPeople] = useState<Person[]>([])
  const [sel, setSel] = useState<string | null>(null)
  const [drawing, setDrawing] = useState(false)
  const [drawn, setDrawn] = useState<Box | null>(null)
  const [naming, setNaming] = useState<{ face: string | null; name: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const stage = useRef<HTMLDivElement>(null)
  const start = useRef<[number, number] | null>(null)
  const [dragging, setDragging] = useState(false)

  const load = () => photos.faces(asset.id).then(r => setFaces(r.items)).catch(e => { toast(errMsg(e), 'err'); setFaces([]) })
  useEffect(() => {
    load()
    const c = new AbortController()
    ;(async () => {
      const all: Person[] = []
      for (let page = 1; page <= 10; page++) {
        const v = await photos.people(page, 500, c.signal, true)
        all.push(...v.items)
        if (!v.more) break
      }
      setPeople(all)
    })().catch(() => {})
    return () => c.abort()
  }, [asset.id]) // eslint-disable-line react-hooks/exhaustive-deps

  const options = useMemo(() => [
    { value: NEW, label: 'New person…' },
    ...(immich ? [] : [{ value: NOBODY, label: 'Nobody (leave unknown)' }]),
    ...people.filter(p => p.name).sort((a, b) => a.name.localeCompare(b.name)).map(p => ({ value: p.id, label: p.name + (p.hidden ? ' (hidden)' : '') })),
    ...people.filter(p => !p.name).map((p, i) => ({ value: p.id, label: `Unnamed person ${i + 1}` })),
  ], [people, immich])

  const done = async (what: Promise<unknown>, ok: string) => {
    setBusy(true)
    try { await what; toast(ok); await load(); onChanged() } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const choose = (face: Face | null, v: string) => {
    if (v === NEW) { setNaming({ face: face?.id || null, name: '' }); return }
    if (!face) { if (drawn) add({ person_id: v === NOBODY ? '' : v }); return }
    done(photos.setFace(face.id, { person_id: v === NOBODY ? '' : v }), v === NOBODY ? 'Left on nobody' : 'Face moved')
  }
  const add = (who: { person_id?: string; person_name?: string }) => {
    if (!drawn) return
    done(photos.addFace(asset.id, drawn, who), 'Face added').then(() => { setDrawn(null); setDrawing(false) })
  }
  const saveName = () => {
    if (!naming?.name.trim()) return
    const name = naming.name.trim()
    if (naming.face) done(photos.setFace(naming.face, { person_name: name }), `Now ${name}`)
    else add({ person_name: name })
    photos.people(1, 500, undefined, true).then(v => setPeople(v.items)).catch(() => {})
    setNaming(null)
  }

  // drawing a missed face: press, drag, let go
  const at = (e: React.PointerEvent): [number, number] => {
    const r = stage.current!.getBoundingClientRect()
    return [Math.max(0, Math.min(1, (e.clientX - r.left) / r.width)), Math.max(0, Math.min(1, (e.clientY - r.top) / r.height))]
  }
  const down = (e: React.PointerEvent) => { if (!drawing) return; e.preventDefault(); (e.target as HTMLElement).setPointerCapture?.(e.pointerId); start.current = at(e); setDragging(true); const p = at(e); setDrawn([p[0], p[1], p[0], p[1]]) }
  const move = (e: React.PointerEvent) => { if (!drawing || !start.current) return; const [x, y] = at(e), [sx, sy] = start.current; setDrawn([Math.min(sx, x), Math.min(sy, y), Math.max(sx, x), Math.max(sy, y)]) }
  const up = () => { if (!start.current) return; start.current = null; setDragging(false); setDrawn(b => (b && b[2] - b[0] > 0.01 && b[3] - b[1] > 0.01 ? b : null)) }

  const pct = (b: Box) => ({ left: `${b[0] * 100}%`, top: `${b[1] * 100}%`, width: `${(b[2] - b[0]) * 100}%`, height: `${(b[3] - b[1]) * 100}%` })
  return (
    <Modal title="Faces in this photo" onClose={onClose} size="xl" className="face-editor" footer={<>
      <span className="muted small grow">{drawing ? 'Drag a box around the face, then say who it is.' : 'Faces you put right stay as you left them.'}</span>
      <button type="button" className={`btn ${drawing ? 'primary' : ''}`} onClick={() => { setDrawing(d => !d); setDrawn(null) }}><Icon name="plus" size={15} />{drawing ? 'Drawing a face…' : 'Add a face it missed'}</button>
      <button type="button" className="btn ghost" onClick={onClose}>Done</button>
    </>}>
      <div className="face-editor-body">
        <div className="face-stage-wrap">
          <div ref={stage} className={`face-stage ${drawing ? 'drawing' : ''}`} onPointerDown={down} onPointerMove={move} onPointerUp={up} onPointerCancel={up}>
            <img src={thumb(asset.id, 'preview', false)} alt={asset.name} draggable={false} />
            {faces?.map(f => (
              <button key={f.id} type="button" className={`face-box ${sel === f.id ? 'on' : ''} ${f.person_id ? '' : 'unknown'}`} style={pct(f.box)} onClick={() => setSel(f.id)} title={f.person_name || 'Nobody yet'} tabIndex={drawing ? -1 : 0}>
                <span className="face-label">{f.person_name || '?'}</span>
              </button>
            ))}
            {drawn && <span className="face-box drawn" style={pct(drawn)} />}
          </div>
        </div>
        <div className="face-list">
          {!faces && <Loading />}
          {faces && !faces.length && !drawn && <p className="muted small">No faces on this photo yet. Draw one with “Add a face it missed”.</p>}
          {drawn && !dragging && (
            <div className="face-item on">
              <FaceCrop asset={asset} box={drawn} size={44} />
              <div className="grow stack tight">
                <b>A new face</b>
                <Select size="sm" label="Who is it" placeholder="Who is it?" value={'' as string} options={options.filter(o => o.value !== NOBODY)} onChange={v => choose(null, v)} searchable disabled={busy} />
              </div>
            </div>
          )}
          {faces?.map(f => (
            <div key={f.id} className={`face-item ${sel === f.id ? 'on' : ''}`} onMouseEnter={() => setSel(f.id)}>
              <FaceCrop asset={asset} box={f.box} size={44} />
              <div className="grow stack tight">
                <Select size="sm" label="Who is it" value={f.person_id || NOBODY} options={options} onChange={v => choose(f, v)} searchable disabled={busy} />
                <div className="row wrap face-actions">
                  {f.person_id && <button type="button" className="btn sm ghost" disabled={busy} title="This face becomes their picture" onClick={() => done(photos.setPersonCover(f.person_id!, asset.id), `${f.person_name || 'Their'} picture is this face`)}>Use as their picture</button>}
                  <button type="button" className="btn sm ghost" disabled={busy} title="It isn't a face: it goes and isn't found here again" onClick={() => done(photos.removeFace(f.id), 'Removed')}>Not a face</button>
                  {f.manual && <span className="muted small" title="Put right by hand: it isn't moved again">✓ by hand</span>}
                </div>
              </div>
            </div>
          ))}
        </div>
      </div>
      {naming && (
        <Modal title="New person" size="sm" onClose={() => setNaming(null)} footer={<>
          <button type="button" className="btn ghost" onClick={() => setNaming(null)}>Cancel</button>
          <button type="button" className="btn primary" disabled={!naming.name.trim() || busy} onClick={saveName}>Save</button>
        </>}>
          <form onSubmit={e => { e.preventDefault(); saveName() }}>
            <input autoFocus aria-label="Name" placeholder="Their name" value={naming.name} onChange={e => setNaming({ ...naming, name: e.target.value })} maxLength={200} />
          </form>
        </Modal>
      )}
    </Modal>
  )
}
