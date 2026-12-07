// "Same person as…": pick the people who are this person (Immich and the
// Pocket library both merge their faces into the one kept).
import { useEffect, useMemo, useState } from 'react'
import { isAbort, photos } from '../lib/api'
import { faceThumb, plural } from '../lib/photos'
import type { Person } from '../lib/types'
import { Icon } from './icons'
import { Loading, Modal, errMsg, useToast } from './ui'

export function MergePeopleDialog({ person, onClose, onDone }: { person: Person; onClose: () => void; onDone: () => void }) {
  const { toast } = useToast()
  const [people, setPeople] = useState<Person[] | null>(null)
  const [error, setError] = useState('')
  const [find, setFind] = useState('')
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    const c = new AbortController()
    // everyone (hidden too), a few pages at most
    ;(async () => {
      const all: Person[] = []
      for (let page = 1; page <= 10; page++) {
        const v = await photos.people(page, 500, c.signal, true)
        all.push(...v.items)
        if (!v.more) break
      }
      setPeople(all.filter(p => p.id !== person.id))
    })().catch(e => { if (!isAbort(e)) setError(errMsg(e)) })
    return () => c.abort()
  }, [person.id])
  const shown = useMemo(() => {
    const f = find.trim().toLowerCase()
    return (people || []).filter(p => !f || (p.name || '').toLowerCase().includes(f))
  }, [people, find])
  const toggle = (id: string) => setPicked(old => { const n = new Set(old); if (n.has(id)) n.delete(id); else n.add(id); return n })
  const merge = async () => {
    setBusy(true)
    try {
      await photos.mergePeople(person.id, [...picked])
      toast(`Merged into ${person.name || 'this person'}`)
      onDone()
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const who = person.name || 'this person'
  return (
    <Modal title={`Who else is ${who}?`} onClose={onClose} size="lg" footer={<>
      <span className="muted small grow">{picked.size ? `${plural(picked.size, 'person', 'people')} picked: their photos become ${who}'s.` : 'Pick the people who are the same person.'}</span>
      <button type="button" className="btn ghost" onClick={onClose}>Cancel</button>
      <button type="button" className="btn primary" disabled={!picked.size || busy} onClick={merge}><Icon name="users" size={15} />Merge</button>
    </>}>
      <div className="stack">
        <input placeholder="Find by name" value={find} onChange={e => setFind(e.target.value)} aria-label="Find a person" />
        {error && <div className="callout danger"><Icon name="alert" size={15} /><span>{error}</span></div>}
        {!people && !error && <Loading />}
        <div className="people merge-people">
          {shown.map(p => (
            <button key={p.id} type="button" className={`person pick ${picked.has(p.id) ? 'picked' : ''}`} aria-pressed={picked.has(p.id)} onClick={() => toggle(p.id)}>
              <span className="person-face"><img src={faceThumb(p.id)} alt="" loading="lazy" />{picked.has(p.id) && <span className="person-check"><Icon name="check" size={18} /></span>}</span>
              <span className={`person-name ellipsis ${p.name ? '' : 'muted'}`}>{p.name || 'No name'}{p.hidden ? ' · hidden' : ''}</span>
            </button>
          ))}
        </div>
      </div>
    </Modal>
  )
}
