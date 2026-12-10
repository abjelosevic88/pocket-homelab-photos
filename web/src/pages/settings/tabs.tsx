import React, { useEffect, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { api, clouds as cloudApi, V1 } from '../../lib/api'
import { useApp } from '../../lib/app-context'
import type { CloudAccount, ExternalLib, Inbox, LibraryStatus, MLSettings, MLStatus, User } from '../../lib/types'
import { cloudCounts, cloudKind, cloudStatus } from '../../lib/clouds'
import { AddCloud } from '../../components/AddCloud'
import { SOURCES } from '../../lib/nav'
import { bytes, plural } from '../../lib/photos'
import { Icon } from '../../components/icons'
import { Select } from '../../components/Select'
import { LibraryMove } from './move'
import { Avatar, Confirm, CopyField, Field, Modal, NeedsCore, Segmented, SettingRow, Spinner, Switch, errMsg, useToast } from '../../components/ui'

export function Section({ title, sub, actions, children }: { title: React.ReactNode; sub?: React.ReactNode; actions?: React.ReactNode; children: React.ReactNode }) {
  return (
    <section className="set-section">
      <div className="set-section-head">
        <div className="grow"><h3>{title}</h3>{sub && <p>{sub}</p>}</div>
        {actions && <div className="row">{actions}</div>}
      </div>
      <div className="set-section-body">{children}</div>
    </section>
  )
}

export function StatusDot({ status, title }: { status: 'ok' | 'error' | 'off' | 'warn'; title?: string }) {
  return <span className={`set-status ${status}`} title={title} aria-label={title || status} role="img" />
}

export function AppearanceTab() {
  const { themeMode, setThemeMode, density, setDensity, grouping, setGrouping } = useApp()
  return (
    <div className="stack loose">
      <Section title="Appearance">
        <SettingRow title="Theme" help="System follows your device’s light or dark setting.">
          <Segmented label="Theme" value={themeMode} onChange={setThemeMode} options={[
            { value: 'system', label: <span className="row"><Icon name="monitor" size={14} />System</span> },
            { value: 'light', label: <span className="row"><Icon name="sun" size={14} />Light</span> },
            { value: 'dark', label: <span className="row"><Icon name="moon" size={14} />Dark</span> },
          ]} />
        </SettingRow>
        <SettingRow title="Thumbnails" help="Compact fits more photos on the screen.">
          <Segmented label="Thumbnails" value={density} onChange={setDensity} options={[{ value: 'comfortable', label: 'Large' }, { value: 'compact', label: 'Compact' }]} />
        </SettingRow>
        <SettingRow title="Group photos by" help="How the library is divided into sections.">
          <Segmented label="Group photos by" value={grouping} onChange={setGrouping} options={[{ value: 'day', label: 'Day' }, { value: 'month', label: 'Month' }, { value: 'year', label: 'Year' }, { value: 'all', label: 'None' }]} />
        </SettingRow>
      </Section>
      <p className="muted small">These choices are kept in this browser.</p>
    </div>
  )
}

export function LibraryTab() {
  const { connection, checkConnection, stats, albums, bump, user } = useApp()
  const { toast } = useToast()
  const [mode, setMode] = useState<'key' | 'password'>('key')
  const [form, setForm] = useState({ api_key: '', email: '', password: '' })
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [shown, setShown] = useState<'' | 'mine' | 'admin'>('')
  const connect = async (e: React.FormEvent) => {
    e.preventDefault()
    setBusy(true); setErr('')
    try {
      await api.put(`${V1}/connection`, mode === 'key' ? { api_key: form.api_key } : { email: form.email, password: form.password })
      setForm({ api_key: '', email: '', password: '' })
      await checkConnection(); bump(); toast('Your library is connected')
    } catch (e) { setErr(errMsg(e)) } finally { setBusy(false) }
  }
  const disconnect = async () => {
    setBusy(true)
    try { await api.del(`${V1}/connection`); await checkConnection(); toast('Direct connection removed. Pocket Core is used when it has one for you.') } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const c = connection
  const quota = c?.user?.quota_bytes || 0
  const admin = user?.role === 'admin'
  if (c?.driver === 'native') return <div className="stack loose"><PocketLibrary /><ExternalLibraries admin={admin} /><MLAddon admin={admin} /><PhoneBackup />{admin && <LibraryMove />}</div>
  return (
    <div className="stack loose">
      <Section title="Immich" sub="Originals, albums, faces, search and sharing all live in your Immich account. Photos never keeps copies."
        actions={<span className="row small"><StatusDot status={c?.connected ? 'ok' : c ? 'error' : 'off'} />{c?.connected ? 'Connected' : c ? 'Not connected' : 'Checking…'}</span>}>
        {c?.connected ? (
          <div className="stack">
            <div className="lib-account">
              <Avatar name={c.user?.name} email={c.user?.email} size={40} />
              <div className="grow">
                <div className="lib-name">{c.user?.name || c.user?.email}</div>
                <div className="muted small">{c.user?.email} · {c.via === 'core' ? 'connected through Pocket Core' : c.via === 'bundled' ? 'your account on the Immich that comes with Pocket Photos' : 'connected directly'}</div>
              </div>
              {c.public_url && <a className="btn sm" href={c.public_url} target="_blank" rel="noreferrer"><Icon name="external" size={14} />Open Immich</a>}
            </div>
            {stats && <div className="set-stats three">
              <div className="set-stat"><Icon name="image" size={16} /><span className="set-stat-n tnum">{stats.images.toLocaleString()}</span><span className="set-stat-l">Photos</span></div>
              <div className="set-stat"><Icon name="video" size={16} /><span className="set-stat-n tnum">{stats.videos.toLocaleString()}</span><span className="set-stat-l">Videos</span></div>
              <div className="set-stat"><Icon name="album" size={16} /><span className="set-stat-n tnum">{albums.length}</span><span className="set-stat-l">Albums</span></div>
            </div>}
            {quota > 0 && <div className="stack tight"><div className="row small"><span className="grow">Storage</span><span className="muted">{bytes(c.user?.used_bytes || 0)} of {bytes(quota)}</span></div><div className="bar"><span className="fill" style={{ width: Math.max(2, Math.round(((c.user?.used_bytes || 0) / quota) * 100)) + '%' }} /></div></div>}
            {c.via === 'bundled' && <div className="stack tight">
              <p className="muted small">Photos you upload are kept in the <code>photos</code> folder next to Pocket Photos' <code>docker-compose.yml</code> (or <code>PHOTOS_FOLDER</code>).</p>
              {c.immich_login && <p className="muted small">Immich's own phone app (publish Immich's port in the compose file first): sign in as <code>{c.immich_login.email}</code>, password {shown === 'mine' ? <code>{c.immich_login.password}</code> : <button type="button" className="link-btn" onClick={() => setShown('mine')}>show</button>}</p>}
              {c.bundled_admin && <p className="muted small">Immich's administrator: <code>{c.bundled_admin.email}</code>, password {shown === 'admin' ? <code>{c.bundled_admin.password}</code> : <button type="button" className="link-btn" onClick={() => setShown('admin')}>show</button>}</p>}
            </div>}
            {c.via === 'direct' && <div><button type="button" className="btn danger-ghost sm" disabled={busy} onClick={disconnect}><Icon name="x" size={14} />Remove the direct connection</button></div>}
          </div>
        ) : c?.message ? <div className="callout warn"><Icon name="info" size={15} /><span>{c.message}</span></div> : null}
      </Section>

      {c?.server_configured ? (
        <Section title={c.connected ? 'Use a different Immich account' : 'Connect directly'} sub={c.core ? 'When Pocket Core already holds your Immich account, nothing is needed here.' : undefined}>
          <form className="stack" onSubmit={connect}>
            <Segmented label="Sign in with" value={mode} onChange={setMode} options={[{ value: 'key', label: 'API key' }, { value: 'password', label: 'Email & password' }]} />
            {mode === 'key' ? (
              <Field label="Immich API key" help="Create one in Immich → Account settings → API keys. Its permissions decide what Photos can do: include user.read and the asset, album, search, people, memory and shared-link permissions you want.">
                <input type="password" value={form.api_key} onChange={e => setForm({ ...form, api_key: e.target.value })} required autoComplete="off" placeholder="Paste your personal API key" />
              </Field>
            ) : (
              <div className="two-col">
                <Field label="Immich email"><input type="email" value={form.email} onChange={e => setForm({ ...form, email: e.target.value })} required autoComplete="username" /></Field>
                <Field label="Immich password" help="Used once to get a session; only the encrypted session is kept."><input type="password" value={form.password} onChange={e => setForm({ ...form, password: e.target.value })} required autoComplete="current-password" /></Field>
              </div>
            )}
            {err && <div className="callout danger"><Icon name="alert" size={15} /><span>{err}</span></div>}
            <div className="row"><button className="btn primary" disabled={busy}>{busy ? 'Connecting…' : 'Connect Immich'}</button></div>
            {!c.core && <NeedsCore />}
          </form>
        </Section>
      ) : !c?.connected && c && (
        <div className="stack tight"><div className="callout info"><Icon name="info" size={15} /><span>{c.core ? 'Use the Immich connection in Pocket Core, or set ' : 'Set '}<code>IMMICH_URL</code> on the Photos server to sign in directly.</span></div>{!c.core && <NeedsCore />}</div>
      )}
      <PhoneBackup immich />
      {admin && <LibraryMove />}
    </div>
  )
}

/** The Pocket library: what is in it and the work still to do (LIBRARY_DRIVER=native). */
function PocketLibrary() {
  const [st, setSt] = useState<LibraryStatus | null>(null)
  useEffect(() => {
    let live = true
    const load = () => api.get<LibraryStatus>(`${V1}/library/status`).then(v => { if (live) setSt(v) }).catch(() => {})
    load()
    const t = window.setInterval(load, 10000)
    return () => { live = false; window.clearInterval(t) }
  }, [])
  const n = st?.counts
  const missing = st?.tools ? Object.entries(st.tools).filter(([, ok]) => !ok).map(([k]) => k) : []
  return (
    <Section title="Pocket library" sub="Your originals are kept on this server, in Pocket Photos' own library. Pictures and playable videos are made from them in the background."
      actions={<span className="row small"><StatusDot status={n ? (n.failed_jobs ? 'warn' : 'ok') : 'off'} />{n ? (n.waiting || n.jobs ? 'Working' : 'Up to date') : 'Checking…'}</span>}>
      {!n ? <Spinner /> : <div className="stack">
        <div className="set-stats three">
          <div className="set-stat"><Icon name="image" size={16} /><span className="set-stat-n tnum">{n.images.toLocaleString()}</span><span className="set-stat-l">Photos</span></div>
          <div className="set-stat"><Icon name="video" size={16} /><span className="set-stat-n tnum">{n.videos.toLocaleString()}</span><span className="set-stat-l">Videos</span></div>
          <div className="set-stat"><Icon name="server" size={16} /><span className="set-stat-n tnum">{bytes(n.bytes)}</span><span className="set-stat-l">Originals</span></div>
        </div>
        {n.jobs > 0 && <p className="muted small">{plural(n.jobs - n.failed_jobs, 'job')} waiting: reading dates and places, making pictures and playable videos.</p>}
        {n.failed_jobs > 0 && <div className="callout warn"><Icon name="info" size={15} /><span>{plural(n.failed_jobs, 'photo')} couldn't be read in full. They are in your library; their pictures may be missing.</span></div>}
        {missing.length > 0 && <div className="callout warn"><Icon name="info" size={15} /><span>Not installed on the server: {missing.join(', ')}. HEIC, RAW and video pictures need them (they come with the Pocket Photos image).</span></div>}
        {st?.free_bytes ? <p className="muted small">{bytes(st.free_bytes)} free on the library's disk{st.dir ? <> (<code>{st.dir}</code>)</> : null}. Workers at once: {st.workers?.metadata} reading, {st.workers?.thumbnail} pictures, {st.workers?.video} video.</p> : null}
        {st?.holds && st.holds.length > 0 && <p className="muted small">A backup is running: photos deleted for good stay on disk until it is done.</p>}
      </div>}
    </Section>
  )
}

const ML_FEATURES = [
  { key: 'smart_search' as const, job: 'embed', title: 'Smart search', help: 'Find photos by what is in them: “a red car”, “birthday cake”.' },
  { key: 'faces' as const, job: 'faces', title: 'Faces', help: 'Finds faces in new photos and puts them on the right person; people moved in from Immich are recognised again.' },
  { key: 'ocr' as const, job: 'ocr', title: 'Text in photos', help: 'Reads signs, receipts and documents, so you can search the words in them.' },
  { key: 'duplicates' as const, job: 'duplicates', title: 'Duplicates', help: 'Finds photos that look the same (a copy saved twice, a photo sent back over a chat), to keep one. Uses the same reading of each photo as smart search.' },
]

const CUTOFFS = [{ value: 0.008, label: 'More results' }, { value: 0.015, label: 'Balanced' }, { value: 0.025, label: 'Only clear matches' }]
const FACE_MATCH = [{ value: 0.4, label: 'Looser' }, { value: 0.45, label: 'Balanced' }, { value: 0.55, label: 'Stricter' }]
const DUP_MATCH = [{ value: 0.96, label: 'Very alike' }, { value: 0.98, label: 'Nearly identical' }, { value: 0.995, label: 'Identical' }]
const nearest = <T extends { value: number }>(opts: T[], v: number) => opts.reduce((a, b) => (Math.abs(b.value - v) < Math.abs(a.value - v) ? b : a)).value

/** The ML add-on: smart search, faces, text in photos and duplicates, each switched on by itself, and how they are tuned. */
function MLAddon({ admin }: { admin: boolean }) {
  const { toast } = useToast()
  const [st, setSt] = useState<MLStatus | null>(null)
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    let live = true
    const load = () => api.get<MLStatus>(`${V1}/library/ml`).then(v => { if (live) setSt(v) }).catch(() => {})
    load()
    const t = window.setInterval(load, 10000)
    return () => { live = false; window.clearInterval(t) }
  }, [])
  if (!st) return null
  const save = async (v: Partial<MLSettings>, ok: string) => {
    setBusy(true)
    try { setSt(await api.put<MLStatus>(`${V1}/library/ml`, v)); toast(ok) } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const switchTo = (key: 'smart_search' | 'faces' | 'ocr' | 'duplicates', on: boolean) =>
    save({ [key]: on }, on ? 'Switched on: your library is read in the background' : 'Switched off')
  const scan = async () => {
    setBusy(true)
    try { const r = await api.post<{ queued: number; status: MLStatus }>(`${V1}/library/ml/scan`, { retry_failed: true }); setSt(r.status); toast(r.queued ? `${plural(r.queued, 'photo')} to read` : 'Nothing is missing') } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const regroup = async () => {
    setBusy(true)
    try { const r = await api.post<{ faces: number; status: MLStatus }>(`${V1}/library/ml/regroup`, {}); setSt(r.status); toast(r.faces ? `${plural(r.faces, 'face')} on nobody looked at again` : 'No faces are on nobody') } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const p = st.progress
  const sw = st.switches
  const failed = p ? Object.values(p.failed).reduce((a, b) => a + b, 0) : 0
  const dot: 'ok' | 'warn' | 'off' | 'error' = !st.configured ? 'off' : !st.answering ? 'error' : failed ? 'warn' : 'ok'
  const multi = st.addon?.multilingual
  const buffalo = st.addon?.faces_buffalo_l
  const device = st.addon?.embed?.device
  const faceDev = (sw.face_model === 'buffalo_l' ? buffalo?.device : st.addon?.faces?.device) || device
  const can = admin && st.configured && !busy
  return (
    <Section title="Smart search, faces and text" sub="The ML add-on reads your photos on this server, nothing leaves it. Each part can be switched on by itself; without it, search finds photos by name, place, album and people."
      actions={<span className="row small"><StatusDot status={dot} />{!st.configured ? 'Not installed' : st.answering ? 'Answering' : 'Not answering'}</span>}>
      <div className="stack">
        {!st.configured && <div className="callout info"><Icon name="info" size={15} /><span>The ML add-on isn't installed. Start it with the <code>ml</code> compose profile (<code>COMPOSE_PROFILES=ml</code>), or set <code>ML_URL</code> to where it runs. It needs about 1.5 GB of memory while it works, and gives it back when idle.</span></div>}
        {st.configured && !st.answering && <div className="callout warn"><Icon name="alert" size={15} /><span>The ML add-on isn't answering{st.url ? <> at <code>{st.url}</code></> : null}. Browsing works; search uses names, places and people until it is back, and new photos are read then.</span></div>}
        {ML_FEATURES.map(f => {
          const a = f.job === 'duplicates' ? st.addon?.embed : st.addon?.[f.job as 'embed' | 'faces' | 'ocr']
          const done = p?.done[f.job] || 0
          const total = f.key === 'ocr' ? undefined : p?.photos
          const queued = p?.queued[f.job] || 0
          const fail = p?.failed[f.job] || 0
          const on = sw[f.key]
          const note = !st.configured ? '' : !on ? 'Off' : a && a.state !== 'ready' ? (a.state === 'loading' ? 'Starting…' : a.state === 'off' ? 'Not loaded in the add-on (ML_FEATURES)' : `Couldn't load: ${a.error || a.state}`) : queued ? `Reading: ${done.toLocaleString()} done, ${queued.toLocaleString()} to go` : `${done.toLocaleString()}${total ? ` of ${total.toLocaleString()}` : ''} photos ${f.key === 'duplicates' ? 'checked' : 'read'}`
          const extra = f.key === 'faces' && on && p ? ` · ${plural(p.people, 'person', 'people')}` : f.key === 'duplicates' && on && p?.duplicates ? ` · ${plural(p.duplicates, 'photo')} with a look-alike` : ''
          return (
            <SettingRow key={f.key} title={f.title} help={<>{f.help}{note && <><br /><span className="muted">{note}{fail ? ` · ${plural(fail, 'photo')} failed` : ''}{extra}</span></>}{f.key === 'duplicates' && on && <> <Link to="/duplicates">Review duplicates</Link></>}</>}>
              <Switch checked={on} disabled={!can} onChange={v => switchTo(f.key, v)} label={f.title} />
            </SettingRow>
          )
        })}
        {admin && st.configured && <div className="row"><button type="button" className="btn sm" disabled={busy || !st.answering} onClick={scan}><Icon name="refresh" size={14} />Scan for missing{failed ? ' and failed' : ''}</button><span className="muted small">Reads every photo a switched-on part hasn't read yet. It also runs by itself when the add-on comes back.</span></div>}

        {admin && st.configured && <>
          <h3 className="settings-sub">Tuning</h3>
          <SettingRow title="Search language" help={<>English is a little sharper. “Many languages” understands searches in 50+ languages, Serbian and Croatian among them (“vodopad”, “more”, “bicikl”); the photos don't need reading again.{sw.search_language === 'multilingual' && multi && multi.state !== 'ready' && <><br /><span className="muted">{multi.state === 'loading' ? 'Fetching the language model (about 540 MB)… English searches work meanwhile.' : multi.state === 'failed' ? `The language model couldn't load: ${multi.error || ''}` : 'The language model is fetched at the first search.'}</span></>}</>} stack>
            <Segmented size="sm" label="Search language" value={sw.search_language} onChange={v => save({ search_language: v }, v === 'multilingual' ? 'Searching in many languages' : 'Searching in English')}
              options={[{ value: 'english' as const, label: 'English', disabled: !can }, { value: 'multilingual' as const, label: 'Many languages', disabled: !can }]} />
          </SettingRow>
          <SettingRow title="Smart search results" help={`How sure a photo has to be to show up. “More results” finds more, with more photos that don't fit; “Only clear matches” shows fewer. Now ${sw.search_cutoff.toFixed(3)} (default ${st.defaults.search_cutoff.toFixed(3)}).`} stack>
            <Segmented size="sm" label="Smart search results" value={nearest(CUTOFFS, sw.search_cutoff)} options={CUTOFFS.map(o => ({ ...o, disabled: !can }))} onChange={v => save({ search_cutoff: v }, 'Saved: the next search uses it')} />
          </SettingRow>
          <SettingRow title="Face model" help={<>“Fast &amp; light” (YuNet + SFace, 37 MB) is ultra-fast and light. “High accuracy” (buffalo_l, 182 MB — Immich's default) is stronger on hard angles and aging. Switching re-reads faces in the background while keeping your named people.{sw.face_model === 'buffalo_l' && buffalo && buffalo.state !== 'ready' && <><br /><span className="muted">{buffalo.state === 'loading' ? 'Fetching buffalo_l (about 182 MB)…' : buffalo.state === 'failed' ? `buffalo_l couldn't load: ${buffalo.error || ''}` : 'buffalo_l will download automatically when ready.'}</span></>}</>} stack>
            <Segmented size="sm" label="Face model" value={sw.face_model || 'sface'} onChange={v => save({ face_model: v }, v === 'buffalo_l' ? 'Switched to buffalo_l: re-reading faces in the background' : 'Switched to YuNet + SFace')}
              options={[{ value: 'sface' as const, label: 'Fast & light (SFace)', disabled: !can || !sw.faces }, { value: 'buffalo_l' as const, label: 'High accuracy (buffalo_l)', disabled: !can || !sw.faces }]} />
          </SettingRow>
          <SettingRow title="Recognising faces" help={`How alike a new face has to be to someone's faces, taken together, to go on them (and unknown faces to each other to make a new person). Stricter puts fewer faces on the wrong person and leaves more on nobody. Now ${sw.face_match.toFixed(2)} (default ${st.defaults.face_match.toFixed(2)}). Faces from now on use it; “Group again” applies it to the faces on nobody.`} stack>
            <div className="row wrap">
              <Segmented size="sm" label="Recognising faces" value={nearest(FACE_MATCH, sw.face_match)} options={FACE_MATCH.map(o => ({ ...o, disabled: !can }))} onChange={v => save({ face_match: v }, 'Saved')} />
              <Select size="sm" label="Faces for a new person" value={sw.face_min_group} disabled={!can} onChange={v => save({ face_min_group: v }, 'Saved')}
                options={[2, 3, 4, 5, 6, 8, 10].map(n => ({ value: n, label: `New person from ${n} alike faces` }))} />
              <button type="button" className="btn sm" disabled={!can || !sw.faces} onClick={regroup}><Icon name="users" size={14} />Group again</button>
            </div>
          </SettingRow>
          <SettingRow title="Duplicates" help={`How alike two photos have to be. “Identical” only finds the same picture saved twice; “Very alike” also finds shots taken a second apart. Changing it checks the library again (groups you kept come back). Now ${sw.duplicate_match.toFixed(3)} (default ${st.defaults.duplicate_match.toFixed(3)}).`} stack>
            <Segmented size="sm" label="Duplicates" value={nearest(DUP_MATCH, sw.duplicate_match)} options={DUP_MATCH.map(o => ({ ...o, disabled: !can || !sw.duplicates }))} onChange={v => save({ duplicate_match: v }, 'Saved: the library is checked again')} />
          </SettingRow>
          {st.answering && <p className="muted small">The add-on{st.version ? ` ${st.version}` : ''} runs smart search on the {device === 'gpu' ? 'GPU' : 'CPU'} and faces on the {faceDev === 'gpu' ? 'GPU' : 'CPU'}, and lets a model go after a few minutes unused to give its memory back.</p>}
        </>}
      </div>
    </Section>
  )
}

/** Read-in-place external libraries: index mounted folders without copying originals. */
function ExternalLibraries({ admin }: { admin: boolean }) {
  const { toast } = useToast()
  const [items, setItems] = useState<ExternalLib[] | null>(null)
  const [name, setName] = useState('')
  const [dir, setDir] = useState('')
  const [busy, setBusy] = useState(false)
  const load = () => api.get<{ items: ExternalLib[] }>(`${V1}/library/external`).then(v => setItems(v.items || [])).catch(() => {})
  useEffect(() => {
    load()
    const t = window.setInterval(load, 10000)
    return () => window.clearInterval(t)
  }, [])
  if (!items) return null
  if (!admin && !items.length) return null
  const add = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!dir.trim()) return
    setBusy(true)
    try {
      await api.post<ExternalLib>(`${V1}/library/external`, { name: name.trim(), path: dir.trim() })
      setName(''); setDir(''); load(); toast('Folder added — scanning in the background')
    } catch (ex) { toast(errMsg(ex), 'err') } finally { setBusy(false) }
  }
  const scan = async (id: number) => {
    setBusy(true)
    try { await api.post(`${V1}/library/external/${id}/scan`, {}); load(); toast('Scan started') } catch (ex) { toast(errMsg(ex), 'err') } finally { setBusy(false) }
  }
  const remove = async (lib: ExternalLib) => {
    setBusy(true)
    try { await api.del(`${V1}/library/external/${lib.id}`); load(); toast('Removed from catalog (files on disk untouched)') } catch (ex) { toast(errMsg(ex), 'err') } finally { setBusy(false) }
  }
  return (
    <Section title="External libraries (read-in-place)" sub="Index existing folders mounted in the container without copying originals. Files inside external folders are never modified or deleted by Pocket Photos.">
      <div className="stack">
        {items.map(lib => (
          <div className="row wrap" key={lib.id} style={{ justifyContent: 'space-between', padding: '6px 0', borderBottom: '1px solid var(--border)' }}>
            <div className="grow">
              <div><b>{lib.name}</b> <code className="xsmall">{lib.path}</code></div>
              <div className="muted xsmall">
                {plural(lib.asset_count, 'item')}
                {lib.scanning ? ' · Scanning…' : lib.last_scan_at ? ` · Last scanned ${new Date(lib.last_scan_at).toLocaleString()}` : ' · Not scanned yet'}
                {lib.owner_email ? ` · ${lib.owner_email}` : ''}
                {lib.last_error ? <span className="danger-text"> · {lib.last_error}</span> : null}
              </div>
            </div>
            <div className="row">
              <button type="button" className="btn sm" disabled={busy || lib.scanning} onClick={() => scan(lib.id)}><Icon name="refresh" size={14} />Scan</button>
              {admin && <button type="button" className="btn ghost sm" disabled={busy || lib.scanning} onClick={() => remove(lib)}>Remove</button>}
            </div>
          </div>
        ))}
        {!items.length && <p className="muted small" style={{ margin: 0 }}>No external folders mounted yet.</p>}
        {admin && (
          <form className="two-col" onSubmit={add} style={{ alignItems: 'end' }}>
            <Field label="Folder name"><input value={name} onChange={e => setName(e.target.value)} placeholder="NAS archive" /></Field>
            <Field label="Container path"><input value={dir} onChange={e => setDir(e.target.value)} placeholder="/disks/nas-photos" required /></Field>
            <div><button type="submit" className="btn sm primary" disabled={busy || !dir.trim()}><Icon name="plus" size={14} />Add folder</button></div>
          </form>
        )}
      </div>
    </Section>
  )
}

/** Phone backup: the WebDAV inbox (PhotoSync, FolderSync) and the watched folder, for any library. */
function PhoneBackup({ immich }: { immich?: boolean }) {
  const { toast } = useToast()
  const [inbox, setInbox] = useState<Inbox | null>(null)
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => { api.get<Inbox>(`${V1}/inbox`).then(setInbox).catch(() => {}) }, [])
  const make = async () => {
    setBusy(true)
    try {
      const v = await api.post<{ token: string }>(`${V1}/tokens`, { name: 'Phone backup' })
      setPassword(v.token)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  if (!inbox) return null
  return (
    <Section title="Phone backup" sub={immich
      ? 'Immich’s own phone app backs up straight to Immich. Any WebDAV backup app can send photos here too, and keeps working if the library moves.'
      : 'Point a backup app on your phone at this address: PhotoSync (iPhone and Android) or FolderSync (Android), as a WebDAV server.'}>
      {!inbox.enabled ? <p className="muted small">The phone inbox is switched off on this server (<code>INBOX_ENABLED</code>).</p> : <div className="stack">
        <Field label="Server address (WebDAV)"><CopyField value={inbox.url} label="WebDAV address" /></Field>
        <Field label="User name"><CopyField value={inbox.username} label="User name" /></Field>
        <Field label="Password" help="An app password just for the phone. It is shown once; remove it under Account → API tokens to stop the phone.">
          {password ? <CopyField value={password} label="App password" secret /> : <div><button type="button" className="btn sm" disabled={busy} onClick={make}><Icon name="key" size={14} />{busy ? 'Making…' : 'Make an app password'}</button></div>}
        </Field>
        <p className="muted small">In PhotoSync: Settings → Configure → WebDAV, this address, user name and password, and a folder such as <code>Camera</code>; then Autotransfer. Only whole files are added, and a photo sent twice is kept once.</p>
        {inbox.received > 0 && <p className="muted small">{plural(inbox.received, 'file')} received{inbox.duplicates ? `, ${inbox.duplicates} already in your library` : ''}{inbox.last_at ? `, the last ${new Date(inbox.last_at).toLocaleString()}` : ''}.</p>}
        {inbox.sidecars && (inbox.sidecars.kept > 0 || inbox.sidecars.waiting > 0) && <p className="muted small">Edits and metadata sent along (.aae, .xmp): {inbox.sidecars.kept} kept next to their photo{inbox.sidecars.waiting ? `, ${inbox.sidecars.waiting} waiting for their photo to arrive${inbox.driver !== 'native' ? ' (kept on this server: Immich has no place for them)' : ''}` : ''}.</p>}
        {inbox.watch && <p className="muted small">Watched folder: files put in the <code>{inbox.watch.folder}</code> folder on the server are taken in too ({inbox.watch.after === 'move' ? 'then moved to .imported' : inbox.watch.after === 'delete' ? 'then removed' : 'and left there'}){inbox.watch.imported ? `; ${inbox.watch.imported} so far` : ''}.</p>}
      </div>}
    </Section>
  )
}

export function SourcesTab() {
  const { clouds, reloadClouds, status } = useApp()
  // Pocket Files and Pocket Documents are reached only through Pocket Core.
  const noCore = !!status && !status.core_configured
  const { toast } = useToast()
  const [sp, setSp] = useSearchParams()
  const [adding, setAdding] = useState(false)
  const [editing, setEditing] = useState<CloudAccount | null>(null)
  const [removing, setRemoving] = useState<CloudAccount | null>(null)
  const [returned, setReturned] = useState('')

  // Back from a cloud's sign-in page (?cloud=ID or ?error=…), or sent here to add one (?add=1).
  useEffect(() => {
    const added = sp.get('cloud'), err = sp.get('error'), add = sp.get('add')
    if (!added && !err && !add) return
    if (added) { reloadClouds(); toast('Connected — Photos is looking for your photos now') }
    if (err) setReturned(err)
    if (add) setAdding(true)
    setSp({}, { replace: true })
  }, [sp]) // eslint-disable-line react-hooks/exhaustive-deps

  const act = async (fn: () => Promise<unknown>, ok: string) => { try { await fn(); await reloadClouds(); toast(ok) } catch (e) { toast(errMsg(e), 'err') } }
  const reconnect = async (a: CloudAccount) => { try { const { url } = await cloudApi.oauthStart(a.kind, a.id); window.location.href = url } catch (e) { toast(errMsg(e), 'err') } }

  return (
    <div className="stack loose">
      <Section title="Clouds" sub="Index the photos in your other clouds without copying them: review them here, see them on the map and import what you pick. Only you see your clouds."
        actions={<button type="button" className="btn sm primary" onClick={() => setAdding(true)}><Icon name="plus" size={15} />Add a cloud</button>}>
        {returned && <div className="callout danger"><Icon name="alert" size={15} /><span className="grow">The cloud was not connected: {returned}</span><button type="button" className="btn ghost icon-only sm" aria-label="Dismiss" onClick={() => setReturned('')}><Icon name="x" size={14} /></button></div>}
        {clouds && !clouds.length && <p className="muted small">No clouds yet. Connect Nextcloud, any WebDAV server, an S3 bucket, Google Drive, OneDrive or Dropbox.</p>}
        {!!clouds?.length && (
          <div className="set-list clouds-list">
            {clouds.map(a => (
              <div key={a.id} className={`set-list-row cloud-row ${a.status}`}>
                <span className="acct-ico"><Icon name={cloudKind(a.kind).icon} size={18} /></span>
                <div className="grow">
                  <div className="acct-name"><span className="ellipsis">{a.name}</span>{a.status === 'scanning' && <Spinner size={12} />}</div>
                  <div className="muted small">{cloudKind(a.kind).label}{a.via === 'core' ? ' · via Pocket Core' : a.login ? ' · ' + a.login : ''}{a.root ? ' · ' + a.root : ''}</div>
                  <div className={`small ${a.status === 'error' || a.status === 'reconnect' ? 'danger-text' : 'muted'}`}>{cloudStatus(a)} · {cloudCounts(a)}</div>
                </div>
                <div className="row cloud-actions">
                  {a.status === 'reconnect' && <button type="button" className="btn sm primary" onClick={() => reconnect(a)}>Reconnect</button>}
                  <Link className="btn sm" to={`/sources/cloud/${a.id}`}>Open</Link>
                  <button type="button" className="btn sm" disabled={a.status === 'scanning'} onClick={() => act(() => cloudApi.scan(a.id), `Scanning ${a.name}…`)}>Rescan</button>
                  <button type="button" className="btn ghost sm" onClick={() => setEditing(a)}>Edit</button>
                  <button type="button" className="btn ghost icon-only sm" aria-label={`Remove ${a.name}`} title="Remove" onClick={() => setRemoving(a)}><Icon name="trash" size={15} /></button>
                </div>
              </div>
            ))}
          </div>
        )}
      </Section>
      <Section title="Your Pocket apps" sub="Pocket Core decides what Photos may read, with your own permissions. Manage it in Core → Apps acting for me.">
        <div className="set-list">
          {SOURCES.map(s => (
            <div key={s.id} className={`set-list-row ${noCore ? 'needs-core-row' : ''}`} aria-disabled={noCore || undefined}>
              <img className="source-app-icon" src={s.appIcon} alt="" width={36} height={36} />
              <div className="grow"><div className="acct-name">{s.label}</div><div className="muted small">{s.desc} Read only.</div></div>
              {noCore ? <button type="button" className="btn sm" disabled>Browse</button> : <Link className="btn sm" to={`/sources/${s.id}`}>Browse</Link>}
            </div>
          ))}
        </div>
        {noCore && <NeedsCore />}
      </Section>
      <Section title="How importing works">
        <ul className="set-bullets">
          <li>You pick the photos; Photos copies those originals into your Immich. Nothing syncs in the background.</li>
          <li>Clouds, Pocket Files and Pocket Documents are only ever read: nothing there is changed, moved or deleted.</li>
          <li>Clouds are rescanned by themselves every few hours; unchanged files are not read again.</li>
          <li>Immich recognises duplicates, so importing the same photo twice does no harm.</li>
          <li>A copy in your library stays yours even if access to the source is taken away later.</li>
        </ul>
      </Section>
      {adding && <AddCloud onClose={() => setAdding(false)} onAdded={a => { setAdding(false); reloadClouds(); toast(`${a.name} connected — Photos is looking for your photos now`) }} />}
      {editing && <EditCloud account={editing} onClose={() => setEditing(null)} onSaved={() => { setEditing(null); reloadClouds(); toast('Saved') }} />}
      {removing && <Confirm title={`Remove ${removing.name}?`} confirmLabel="Remove"
        message={<>Photos forgets this cloud, its index and thumbnails. Nothing in {removing.name} is touched, and photos you already imported stay in your library.</>}
        onCancel={() => setRemoving(null)} onConfirm={() => { const a = removing; setRemoving(null); act(() => cloudApi.remove(a.id), `${a.name} removed`) }} />}
    </div>
  )
}

function EditCloud({ account, onClose, onSaved }: { account: CloudAccount; onClose: () => void; onSaved: () => void }) {
  const [name, setName] = useState(account.name)
  const [root, setRoot] = useState(account.root)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const save = async () => {
    setBusy(true); setError('')
    try { await cloudApi.update(account.id, { name: name.trim() || account.name, root: root.trim() }); onSaved() } catch (e) { setError(errMsg(e)) } finally { setBusy(false) }
  }
  return (
    <Modal title={`Edit ${account.name}`} onClose={onClose} footer={<><span className="spacer" /><button type="button" className="btn" onClick={onClose}>Cancel</button><button type="button" className="btn primary" disabled={busy} onClick={save}>{busy ? 'Saving…' : 'Save'}</button></>}>
      <form className="stack" onSubmit={e => { e.preventDefault(); save() }}>
        <Field label="Name"><input value={name} onChange={e => setName(e.target.value)} autoFocus /></Field>
        <Field label="Folder (optional)" help="Only photos below this folder; empty = everything. A change rescans the cloud."><input value={root} onChange={e => setRoot(e.target.value)} placeholder="/Photos" spellCheck={false} /></Field>
        {error && <div className="callout danger"><Icon name="alert" size={15} /><span>{error}</span></div>}
        <button type="submit" hidden />
      </form>
    </Modal>
  )
}

export function AccountTab() {
  const { user, status, setUser } = useApp()
  const { toast } = useToast()
  const navigate = useNavigate()
  const [f, setF] = useState({ name: user?.name || '', email: user?.email || '' })
  const [pw, setPw] = useState({ current: '', next: '', confirm: '' })
  const [busy, setBusy] = useState(false)
  useEffect(() => { if (user) setF({ name: user.name, email: user.email }) }, [user])
  if (!user) return null
  const dirty = f.name !== user.name || f.email !== user.email

  const save = async () => {
    setBusy(true)
    try { const u = await api.put<User>(`${V1}/auth/me`, f); setUser(u); toast('Profile saved') } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const changePw = async () => {
    if (pw.next !== pw.confirm) { toast('The new passwords don’t match', 'err'); return }
    setBusy(true)
    try { await api.put(`${V1}/auth/me`, { current_password: pw.current, new_password: pw.next }); setPw({ current: '', next: '', confirm: '' }); toast('Password changed') } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const signOut = async () => { await api.post(`${V1}/auth/logout`).catch(() => {}); setUser(null); navigate('/login') }

  return (
    <div className="stack loose">
      <Section title="You">
        <div className="set-profile">
          <Avatar name={user.name} email={user.email} size={52} />
          <div className="grow stack">
            <div className="two-col">
              <Field label="Name"><input value={f.name} onChange={e => setF({ ...f, name: e.target.value })} autoComplete="name" /></Field>
              <Field label="Email"><input type="email" value={f.email} onChange={e => setF({ ...f, email: e.target.value })} autoComplete="email" /></Field>
            </div>
            <div className="row"><button className="btn primary" disabled={!dirty || busy} onClick={save}>Save</button>{user.role === 'admin' && <span className="badge accent">Admin</span>}</div>
          </div>
        </div>
      </Section>

      {status?.auth_mode === 'local' && (
        <Section title="Password">
          <form className="stack" onSubmit={e => { e.preventDefault(); changePw() }}>
            <input type="text" autoComplete="username" value={user.email} readOnly hidden />
            <Field label="Current password"><input type="password" value={pw.current} onChange={e => setPw({ ...pw, current: e.target.value })} autoComplete="current-password" /></Field>
            <div className="two-col">
              <Field label="New password" help="At least 8 characters."><input type="password" value={pw.next} onChange={e => setPw({ ...pw, next: e.target.value })} autoComplete="new-password" minLength={8} /></Field>
              <Field label="Repeat new password"><input type="password" value={pw.confirm} onChange={e => setPw({ ...pw, confirm: e.target.value })} autoComplete="new-password" /></Field>
            </div>
            <div className="row"><button className="btn" disabled={busy || pw.next.length < 8 || !pw.confirm}>Change password</button></div>
          </form>
        </Section>
      )}

      <Section title="Session">
        <div className="row">
          {status?.auth_mode === 'local' && <button className="btn danger-ghost" onClick={signOut}><Icon name="log-out" size={15} />Sign out</button>}
          {status?.auth_mode !== 'local' && <span className="muted small">Sign-in is handled by {status?.auth_mode === 'proxy' ? 'the reverse proxy' : 'this box’s setup'}.</span>}
        </div>
      </Section>
    </div>
  )
}

export function AboutTab() {
  const { status, stats, connection, features } = useApp()
  const rows: [string, React.ReactNode][] = [
    ['Version', <code key="v">{status?.version || 'dev'}</code>],
    ['Sign-in', status?.auth_mode || ''],
    ['Library', connection?.connected ? `Immich (${connection.via === 'core' ? 'through Pocket Core' : connection.via === 'bundled' ? 'included' : 'direct'})` : 'not connected'],
    ['Library driver', <code key="d">{features?.driver || connection?.driver || '—'}</code>],
    ['In your library', stats ? `${plural(stats.images, 'photo')}, ${plural(stats.videos, 'video')}` : '—'],
  ]
  return (
    <div className="stack loose">
      <div className="set-about-hero">
        <img src="/favicon.svg" alt="" width={48} height={48} />
        <div>
          <h3>Pocket Photos</h3>
          <p className="muted small">Your photos, together — Immich, Pocket Files and Pocket Documents in one library. Part of the Pocket apps.</p>
        </div>
      </div>
      <Section title="Pocket Core">
        <div className="row">
          <StatusDot status={status?.core_configured ? 'ok' : 'off'} />
          <span>{status?.core_configured ? 'Connected — sign-in, your Immich account and the other Pocket apps come from Core' : 'Not configured on this box'}</span>
        </div>
      </Section>
      <Section title="This server">
        <dl className="set-dl">{rows.map(([k, v]) => <div key={k}><dt>{k}</dt><dd>{v}</dd></div>)}</dl>
      </Section>
      <Section title="Where things are kept">
        <ul className="set-bullets">
          <li>Originals, albums, faces, search and shared links live in Immich — back it up on its own.</li>
          <li>Photos keeps only accounts and encrypted Immich connections in its own small database.</li>
          <li>Uploads in the browser run while the page is open. For background camera backup use the Immich app.</li>
        </ul>
      </Section>
      <div className="row wrap">
        <button className="btn" onClick={() => window.dispatchEvent(new CustomEvent('pp:shortcuts'))}><Icon name="keyboard" size={15} />Keyboard shortcuts</button>
        <a className="btn" href="https://github.com/abjelosevic88/pocket-homelab-photos" target="_blank" rel="noreferrer"><Icon name="external" size={15} />Project on GitHub</a>
      </div>
    </div>
  )
}
