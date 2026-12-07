// Settings → Your photo library → Where the library lives: moving the whole install
// between the Pocket library and Immich (docs/moving.md). Admins only.
import { useCallback, useEffect, useState } from 'react'
import { api, V1 } from '../../lib/api'
import { bytes, plural } from '../../lib/photos'
import { Icon } from '../../components/icons'
import { Confirm, Field, Spinner, errMsg, useToast } from '../../components/ui'
import { Section, StatusDot } from './tabs'

type DriverId = 'native' | 'immich-bundled' | 'immich-external'
interface Driver { id: DriverId; name: string; about: string }
interface MovePerson { user_id: number; email: string; state: string; done: number; total: number; error?: string; updated_at: string }
interface Move {
  id: number; from: DriverId; to: DriverId; state: string; step: string; error?: string; runs: number
  accepted_at?: string; switched_at?: string; keep_until?: string; created_at: string
  running: boolean; people: MovePerson[]; exceptions: number; matches: boolean; digest: string; accepted: boolean; can_move_back: boolean
}
interface MoveStatus { driver: DriverId; move: Move | null; last_switch?: Move; paused: boolean; paused_why: string; drivers: Driver[]; keep_days: number; immich_url: string; core: boolean }
interface Plan {
  from: DriverId; to: DriverId; ok: boolean; problems: string[]; notes: string[]
  people: { email: string; ready: boolean; problem?: string; bytes: number }[]
  bytes: number; need_bytes: number; free_bytes: number; hard_links: boolean; estimate: string
  carries: { what: string; how: string }[]; immich_version?: string; addon?: Addon
  library_dir?: string; places?: Place[]
}
interface Place { dir: string; mount: string; free_bytes: number; hard_links: boolean; current: boolean }
interface Addon { addon: string; state: string; message: string }
interface Counts { assets: number; images: number; videos: number; live_pairs: number; archived: number; trashed: number; favorites: number; located: number; albums: number; album_photos: number; album_members: number; stacks: number; stack_photos: number; people: number; named_people: number; faces: number; bytes: number }
interface Exception { kind: string; id?: string; name?: string; reason: string }
interface Report {
  person: string; from: string; to: string; took: string; source: Counts; expected: Counts; target: Counts; matches: boolean; mismatched?: string[]; compared?: string[]
  copied: number; linked: number; skipped: number; updated: number; removed: number; rendered: number; checked: number; verified: number; bytes: number; exceptions: Exception[] | null
}
interface Late { from: string; total: number; per_person: Record<string, number> }

const NAMES: Record<DriverId, string> = { native: 'the Pocket library', 'immich-bundled': 'the Immich installed with Pocket Photos', 'immich-external': 'your own Immich' }
const KINDS: Record<string, string> = { asset: 'Photos and videos', live: 'Live Photos', album: 'Albums', stack: 'Stacks', person: 'People', face: 'Faces', shared_link: 'Shared links', edit: 'Edits', extra: 'Not in the source' }
const day = (s?: string) => s ? new Date(s).toLocaleDateString(undefined, { day: 'numeric', month: 'long', year: 'numeric' }) : ''

/** Where the library lives, and moving it. */
export function LibraryMove() {
  const [st, setSt] = useState<MoveStatus | null>(null)
  const [err, setErr] = useState('')
  const load = useCallback(() => api.get<MoveStatus>(`${V1}/library/move`).then(v => { setSt(v); setErr('') }).catch(e => setErr(errMsg(e))), [])
  useEffect(() => { load() }, [load])
  const busy = !!st?.move && (st.move.running || st.move.state === 'copying' || st.move.state === 'switching')
  useEffect(() => {
    if (!busy) return
    const t = window.setInterval(load, 3000)
    return () => window.clearInterval(t)
  }, [busy, load])
  if (err) return <Section title="Where the library lives"><div className="callout danger"><Icon name="alert" size={15} /><span>{err}</span></div></Section>
  if (!st) return <Section title="Where the library lives"><Spinner /></Section>
  const m = st.move
  const open = m && ['copying', 'copied', 'switching', 'failed', 'rolled_back'].includes(m.state)
  const sw = st.last_switch
  return (
    <Section title="Where the library lives" sub="The whole install keeps its photos in one place. You can move everything to the other kind of library; nothing is changed in the old one, and it is kept for a while so you can move back."
      actions={<span className="row small"><StatusDot status={st.paused ? 'warn' : 'ok'} />{st.drivers?.find(d => d.id === st.driver)?.name || st.driver}</span>}>
      {st.paused && <div className="callout warn"><Icon name="info" size={15} /><span>Changes are paused for everyone: {st.paused_why}.</span></div>}
      {open ? <MoveProgress move={m!} reload={load} /> : <>
        {sw && sw.state === 'switched' && <AfterSwitch sw={sw} reload={load} />}
        {!(sw && sw.can_move_back) && <Choose status={st} reload={load} />}
        {m && m.state === 'cancelled' && <p className="muted small">The last move (to {NAMES[m.to]}) was cancelled{m.error ? `: ${m.error}` : ''}.</p>}
      </>}
    </Section>
  )
}

function Choose({ status, reload }: { status: MoveStatus; reload: () => void }) {
  const { toast } = useToast()
  const others = status.drivers.filter(d => d.id !== status.driver && !(d.id.startsWith('immich') && status.driver.startsWith('immich')))
  const [to, setTo] = useState<DriverId | ''>('')
  const [plan, setPlan] = useState<Plan | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [url, setUrl] = useState(status.immich_url || '')
  const [keys, setKeys] = useState<Record<string, string>>({})
  const [addon, setAddon] = useState<{ supported: boolean; message?: string; addon?: Addon; error?: string } | null>(null)
  const [confirm, setConfirm] = useState(false)

  const check = async (d: DriverId, dir?: string) => {
    setBusy(true); setErr(''); if (!dir) setPlan(null)
    try { setPlan(await api.post<Plan>(`${V1}/library/move/plan`, { to: d, immich_url: d === 'immich-external' ? url : undefined, library_dir: dir })) } catch (e) { setErr(errMsg(e)) } finally { setBusy(false) }
  }
  const pick = (d: DriverId) => {
    setTo(d); setPlan(null); setErr('')
    if (d === 'immich-bundled') api.get<typeof addon>(`${V1}/library/move/addon`).then(setAddon).catch(() => {})
    if (d !== 'immich-external') check(d)
  }
  const install = async () => {
    setBusy(true)
    try { const a = await api.post<typeof addon>(`${V1}/library/move/addon`, { enable: true }); setAddon(a); toast(a?.addon?.message || 'Installing Immich…') } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const saveImmich = async () => {
    setBusy(true); setErr('')
    try {
      const filled = Object.fromEntries(Object.entries(keys).filter(([, v]) => v.trim()))
      await api.put(`${V1}/library/move/immich`, { immich_url: url, keys: filled })
      setKeys({}); await check('immich-external')
    } catch (e) { setErr(errMsg(e)); setBusy(false) }
  }
  const start = async () => {
    setConfirm(false); setBusy(true)
    try { await api.post(`${V1}/library/move`, { to, immich_url: to === 'immich-external' ? url : undefined, library_dir: to === 'native' ? plan?.library_dir : undefined }); toast('The copy has started'); reload() } catch (e) { setErr(errMsg(e)) } finally { setBusy(false) }
  }
  return (
    <div className="stack">
      <div className="set-list">
        {status.drivers.map(d => {
          const here = d.id === status.driver, can = others.some(o => o.id === d.id)
          return (
            <label key={d.id} className={`set-list-row ${here ? 'current' : ''}`} aria-disabled={!here && !can || undefined}>
              <input type="radio" name="library-driver" checked={here ? !to : to === d.id} disabled={!can && !here} onChange={() => here ? (setTo(''), setPlan(null)) : pick(d.id)} />
              <div className="grow"><div className="acct-name">{d.name}{here && <span className="badge accent">In use</span>}</div><div className="muted small">{d.about}</div></div>
            </label>
          )
        })}
      </div>
      {to === 'immich-bundled' && addon && <div className="callout info"><Icon name="info" size={15} /><span className="grow">
        {!addon.supported ? addon.message : addon.addon?.state === 'on' || addon.addon?.state === 'running' ? 'Immich is installed next to Pocket Photos.' : addon.addon?.message || 'Immich isn’t installed next to Pocket Photos yet.'}
        {addon.error && <> ({addon.error})</>}
      </span>{addon.supported && !(addon.addon?.state === 'on' || addon.addon?.state === 'running') && <button type="button" className="btn sm primary" disabled={busy} onClick={install}>Install Immich</button>}
        <button type="button" className="btn sm" disabled={busy} onClick={() => check('immich-bundled')}>Check again</button></div>}
      {to === 'immich-external' && <div className="stack">
        <Field label="Your Immich's address" help="As this server reaches it, for example http://192.168.1.20:2283."><input value={url} onChange={e => setUrl(e.target.value)} placeholder="http://immich:2283" spellCheck={false} /></Field>
        <p className="muted small">Everyone here needs an account on that Immich. Paste each person's API key (Immich → Account settings → API keys, with all permissions){status.core ? ', or leave it empty when Pocket Core holds their Immich account' : ''}.</p>
        {plan?.people.map(p => <Field key={p.email} label={p.email} help={p.ready ? 'Ready' : p.problem}>
          <input type="password" value={keys[p.email] || ''} onChange={e => setKeys({ ...keys, [p.email]: e.target.value })} placeholder={p.ready ? 'Connected' : 'API key'} autoComplete="off" />
        </Field>)}
        <div className="row"><button type="button" className="btn" disabled={busy || !url.trim()} onClick={plan ? saveImmich : () => check('immich-external')}>{plan ? 'Save and check' : 'Check'}</button></div>
      </div>}
      {busy && !plan && <Spinner />}
      {err && <div className="callout danger"><Icon name="alert" size={15} /><span>{err}</span></div>}
      {plan && <PlanView plan={plan} busy={busy} onPlace={dir => check('native', dir)} />}
      {plan && <div className="row">
        <button type="button" className="btn primary" disabled={!plan.ok || busy} onClick={() => setConfirm(true)}><Icon name="copy" size={15} />Copy the library</button>
        {!plan.ok && <span className="muted small">Fix what is listed above first.</span>}
      </div>}
      {confirm && to && <Confirm title={`Copy everything to ${NAMES[to]}?`} confirmLabel="Start copying" onCancel={() => setConfirm(false)} onConfirm={start}
        message={<>Everyone keeps using the library while it copies ({plan?.estimate}). Nothing switches yet: you look at the result and switch when you are ready.</>} />}
    </div>
  )
}

function PlanView({ plan, busy, onPlace }: { plan: Plan; busy: boolean; onPlace: (dir: string) => void }) {
  return (
    <div className="stack">
      {plan.places && plan.places.length > 0 && <Field label="Which disk" help={plan.places.length > 1 ? 'The disks Pocket Photos can write to, or a new or empty folder of your own on one of them. Pocket Photos runs in a container: it sees only the disks mounted into it, so another disk shows up here once it is mounted there (docs/moving.md).' : 'Only one disk is mounted into Pocket Photos. Mount another into its container to offer it here (docs/moving.md).'}>
        <div className="set-list">{plan.places.map(p => (
          <label key={p.dir} className={`set-list-row ${p.dir === plan.library_dir ? 'current' : ''}`}>
            <input type="radio" name="library-dir" checked={p.dir === plan.library_dir} disabled={busy} onChange={() => onPlace(p.dir)} />
            <div className="grow"><div className="acct-name"><code>{p.dir}</code>{p.hard_links && <span className="badge accent">No extra space</span>}</div>
              <div className="muted small">{bytes(p.free_bytes)} free{p.hard_links ? ' · Immich’s originals are hard-linked here, not copied' : ''}</div></div>
          </label>))}
        </div>
        <OwnFolder plan={plan} busy={busy} onPlace={onPlace} />
      </Field>}
      {plan.problems.map(p => <div key={p} className="callout danger"><Icon name="alert" size={15} /><span>{p}</span></div>)}
      <dl className="set-dl">
        <div><dt>The library</dt><dd>{bytes(plan.bytes)} of originals, {plural(plan.people.length, 'person', 'people')}</dd></div>
        <div><dt>Disk needed</dt><dd>{bytes(plan.need_bytes)}{plan.free_bytes ? `, ${bytes(plan.free_bytes)} free` : ''}{plan.hard_links ? ' (hard links)' : ''}</dd></div>
        <div><dt>Takes</dt><dd>{plan.estimate}</dd></div>
        {plan.immich_version && <div><dt>Immich</dt><dd>{plan.immich_version}</dd></div>}
      </dl>
      <table className="set-table small">
        <thead><tr><th>What</th><th>In {NAMES[plan.to]}</th></tr></thead>
        <tbody>{plan.carries.map(c => <tr key={c.what}><td>{c.what}</td><td>{c.how}</td></tr>)}</tbody>
      </table>
      {plan.notes.map(n => <p key={n} className="muted small">{n}</p>)}
    </div>
  )
}

/** A folder of one's own on one of the disks offered (new or empty). */
function OwnFolder({ plan, busy, onPlace }: { plan: Plan; busy: boolean; onPlace: (dir: string) => void }) {
  const offered = (plan.places || []).some(p => p.dir === plan.library_dir)
  const [dir, setDir] = useState(offered ? '' : plan.library_dir || '')
  const mounts = (plan.places || []).map(p => p.mount)
  return (
    <form className="row wrap" onSubmit={e => { e.preventDefault(); if (dir.trim()) onPlace(dir.trim()) }}>
      <input className="grow" value={dir} onChange={e => setDir(e.target.value)} spellCheck={false} disabled={busy}
        placeholder={`Or a folder of your own, e.g. ${(mounts[mounts.length - 1] || '/data')}/photos`} aria-label="A folder of your own" />
      <button type="submit" className="btn sm" disabled={busy || !dir.trim()}>Use this folder</button>
    </form>
  )
}

function MoveProgress({ move: m, reload }: { move: Move; reload: () => void }) {
  const { toast } = useToast()
  const [reports, setReports] = useState<Report[] | null>(null)
  const [ok, setOk] = useState(false)
  const [busy, setBusy] = useState(false)
  const [ask, setAsk] = useState<'' | 'switch' | 'cancel'>('')
  const copied = m.state === 'copied' && !m.running
  useEffect(() => {
    if (m.running && m.state !== 'switching') return
    api.get<{ reports: Report[] }>(`${V1}/library/move/${m.id}/report`).then(v => setReports(v.reports || [])).catch(() => {})
  }, [m.id, m.state, m.running, m.runs])
  const act = async (path: string, body: unknown, done: string) => {
    setBusy(true); setAsk('')
    try { await api.post(`${V1}/library/move/${m.id}/${path}`, body); toast(done); reload() } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const all = (reports || []).flatMap(r => (r.exceptions || []).map(e => ({ ...e, person: r.person })))
  return (
    <div className="stack">
      <div className="row"><Icon name="images" size={16} /><strong className="grow">Moving to {NAMES[m.to]}</strong><span className="muted small">{m.state === 'copying' ? 'Copying' : m.state === 'switching' ? 'Switching' : m.state === 'copied' ? 'Copied — not switched yet' : m.state === 'rolled_back' ? 'The switch was undone' : 'Stopped'}</span></div>
      {m.step && <p className="muted small">{m.running && <Spinner size={12} />} {m.step}</p>}
      {m.error && <div className="callout danger"><Icon name="alert" size={15} /><span>{m.error}</span></div>}
      <div className="set-list">{m.people.map(p => (
        <div key={p.user_id} className="set-list-row">
          <div className="grow"><div className="acct-name">{p.email}</div>
            <div className={`small ${p.error ? 'danger-text' : 'muted'}`}>{p.error || (p.state === 'copied' ? 'Copied' : p.total ? `${p.done.toLocaleString()} of ${p.total.toLocaleString()}` : 'Waiting')}</div>
            {p.total > 0 && p.state !== 'copied' && <div className="bar"><span className="fill" style={{ width: Math.max(2, Math.round(p.done / p.total * 100)) + '%' }} /></div>}
          </div>
        </div>))}
      </div>
      {reports && !m.running && <ReportView reports={reports} />}
      {copied && all.length > 0 && <div className="stack">
        <h4>Not carried over as it was ({all.length})</h4>
        <ul className="set-bullets small">{all.slice(0, 200).map((e, i) => <li key={i}><strong>{KINDS[e.kind] || e.kind}</strong>{e.name ? ` · ${e.name}` : ''} ({e.person}): {e.reason}</li>)}</ul>
        {all.length > 200 && <p className="muted small">…and {all.length - 200} more (the full list: <code>pocket-photos move report</code>).</p>}
      </div>}
      {copied && <label className="row small"><input type="checkbox" checked={ok || m.accepted} disabled={m.accepted || busy} onChange={e => { setOk(e.target.checked); if (e.target.checked) act('accept', { digest: m.digest }, 'Accepted') }} />
        <span>{all.length ? 'I have read the list above and accept it' : 'Nothing is missing: switch when ready'}{m.accepted ? ' — accepted' : ''}</span></label>}
      <div className="row wrap">
        {copied && <button type="button" className="btn primary" disabled={busy || !m.accepted || !m.matches} onClick={() => setAsk('switch')}><Icon name="check" size={15} />Switch to {NAMES[m.to]}</button>}
        {(copied || m.state === 'failed' || m.state === 'rolled_back') && <button type="button" className="btn" disabled={busy} onClick={() => act('run', null, 'Copying what changed')}>Copy what changed again</button>}
        {!m.running && m.state !== 'switching' && <button type="button" className="btn danger-ghost" disabled={busy} onClick={() => setAsk('cancel')}>Cancel the move</button>}
      </div>
      {copied && !m.matches && <p className="muted small">The counts don't match yet: copy again, or look at the report above.</p>}
      {ask === 'switch' && <Confirm title={`Switch everyone to ${NAMES[m.to]}?`} confirmLabel="Switch" onCancel={() => setAsk('')} onConfirm={() => act('switch', null, 'Switching…')}
        message={<>Changes pause for everyone for a few minutes while the last changes are copied and checked. If a check fails, the install stays where it is. The old library is kept, untouched, so you can move back.</>} />}
      {ask === 'cancel' && <Confirm title="Cancel this move?" confirmLabel="Cancel the move" onCancel={() => setAsk('')} onConfirm={() => act('cancel', null, 'Move cancelled')}
        message={<>The library stays in {NAMES[m.from]}. What was copied so far is left where it is; a new move later copies only what is missing.</>} />}
    </div>
  )
}

function ReportView({ reports }: { reports: Report[] }) {
  const rows: [keyof Counts, string][] = [['images', 'Photos'], ['videos', 'Videos'], ['albums', 'Albums'], ['stacks', 'Stacks'], ['live_pairs', 'Live Photos'], ['album_photos', 'Photos in albums'], ['album_members', 'Album members'], ['named_people', 'Named people'], ['favorites', 'Favourites'], ['archived', 'Archived'], ['trashed', 'In the trash']]
  return (
    <div className="stack">
      {reports.map(r => (
        <details key={r.person} className="set-details">
          <summary className="row"><StatusDot status={r.matches ? 'ok' : 'warn'} /><span className="grow">{r.person}</span><span className="muted small">{r.copied + r.linked} copied, {r.updated} updated, {r.removed} removed{r.took ? ` · ${r.took}` : ''}</span></summary>
          <table className="set-table small">
            <thead><tr><th /><th>Before</th><th>After</th></tr></thead>
            <tbody>{rows.map(([k, l]) => <tr key={k} className={r.mismatched?.includes(k) ? 'danger-text' : ''}><td>{l}</td><td className="tnum">{r.expected[k] ?? r.source[k]}</td><td className="tnum">{r.target[k]}</td></tr>)}</tbody>
          </table>
          <p className="muted small">{r.checked ? `${r.checked.toLocaleString()} checksums confirmed by the target. ` : ''}{r.rendered ? `${plural(r.rendered, 'edited photo')} given an edited copy. ` : ''}{(r.compared || []).join(' ')}</p>
        </details>
      ))}
    </div>
  )
}

function AfterSwitch({ sw, reload }: { sw: Move; reload: () => void }) {
  const { toast } = useToast()
  const [late, setLate] = useState<Late | null>(null)
  const [busy, setBusy] = useState(false)
  const [back, setBack] = useState(false)
  useEffect(() => { api.get<{ late: Late }>(`${V1}/library/move/late`).then(v => setLate(v.late)).catch(() => {}) }, [sw.id])
  const bring = async () => {
    setBusy(true)
    try { await api.post(`${V1}/library/move/late`); toast('Bringing them over'); reload() } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const moveBack = async () => {
    setBack(false); setBusy(true)
    try { await api.post(`${V1}/library/move`, { to: sw.from }); toast('Copying back'); reload() } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  return (
    <div className="stack">
      <div className="callout info"><Icon name="check" size={15} /><span>Switched to {NAMES[sw.to]} on {day(sw.switched_at)}.{sw.can_move_back ? <> The old library ({NAMES[sw.from]}) is kept as it was until {day(sw.keep_until)}: you can move back until then.</> : null}</span></div>
      {late && late.total > 0 && <div className="callout warn"><Icon name="info" size={15} /><span className="grow">{plural(late.total, 'photo')} reached {NAMES[sw.from]} after the switch (its phone app?). {Object.entries(late.per_person).map(([e, n]) => `${e}: ${n}`).join(', ')}</span>
        <button type="button" className="btn sm primary" disabled={busy} onClick={bring}>Bring them over</button></div>}
      {sw.can_move_back && <div className="row"><button type="button" className="btn" disabled={busy} onClick={() => setBack(true)}><Icon name="undo" size={15} />Move back to {NAMES[sw.from]}</button></div>}
      {back && <Confirm title={`Move back to ${NAMES[sw.from]}?`} confirmLabel="Copy back" onCancel={() => setBack(false)} onConfirm={moveBack}
        message={<>Everything added or changed since the switch is copied back first; then you switch the same way as before.</>} />}
    </div>
  )
}
