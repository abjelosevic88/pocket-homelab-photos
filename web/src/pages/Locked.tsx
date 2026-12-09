// PIN-protected locked folder (Pocket library).
import { useEffect, useState } from 'react'
import { isAbort, photos } from '../lib/api'
import { useApp } from '../lib/app-context'
import type { VaultStatus } from '../lib/types'
import { Icon } from '../components/icons'
import { NeedsLibrary } from '../components/Library'
import { Empty, Field, Loading, PageHeader, errMsg, useToast } from '../components/ui'
import Gallery from './Gallery'

export default function Locked() {
  return <NeedsLibrary><LockedInner /></NeedsLibrary>
}

function LockedInner() {
  const { features, bump } = useApp()
  const { toast } = useToast()
  const native = features?.driver === 'native'
  const [st, setSt] = useState<VaultStatus | null>(null)
  const [pin, setPin] = useState('')
  const [confirm, setConfirm] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')

  useEffect(() => {
    if (!native) return
    const c = new AbortController()
    photos.vaultStatus(c.signal).then(setSt).catch(e => { if (!isAbort(e)) setErr(errMsg(e)) })
    return () => c.abort()
  }, [native])

  if (!native) {
    return (
      <div className="page">
        <PageHeader title="Locked folder" sub="Private photos hidden behind a PIN." />
        <Empty icon="lock" title="Available in the Pocket library">Locked folders are supported when using the native Pocket library.</Empty>
      </div>
    )
  }

  if (!st) return <div className="page"><PageHeader title="Locked folder" /><Loading /></div>

  if (st.unlocked) {
    const lockNow = async () => {
      await photos.lockVault()
      setSt({ has_pin: true, unlocked: false })
      setPin('')
      bump()
      toast('Locked folder closed')
    }
    return (
      <div>
        <div className="row" style={{ justifyContent: 'flex-end', padding: '12px 24px 0' }}>
          <button type="button" className="btn sm" onClick={lockNow}><Icon name="lock" size={14} />Lock now</button>
        </div>
        <Gallery view="locked" />
      </div>
    )
  }

  const setup = async (e: React.FormEvent) => {
    e.preventDefault()
    if (pin.length < 4) { setErr('Use at least 4 characters'); return }
    if (pin !== confirm) { setErr('PINs do not match'); return }
    setBusy(true); setErr('')
    try {
      const r = await photos.setVaultPIN(pin)
      setSt({ has_pin: r.has_pin, unlocked: r.unlocked })
      setPin(''); setConfirm('')
      toast('Locked folder PIN saved')
    } catch (ex) { setErr(errMsg(ex)) } finally { setBusy(false) }
  }

  const unlock = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!pin) return
    setBusy(true); setErr('')
    try {
      const r = await photos.unlockVault(pin)
      setSt({ has_pin: true, unlocked: r.unlocked })
      setPin('')
    } catch (ex) { setErr(errMsg(ex)) } finally { setBusy(false) }
  }

  return (
    <div className="page">
      <PageHeader title="Locked folder" sub="Photos here are hidden from your timeline, search, albums, memories, map and sharing." />
      <form className="card stack" style={{ maxWidth: 380 }} onSubmit={st.has_pin ? unlock : setup}>
        <div className="row"><Icon name="lock" size={18} /><b>{st.has_pin ? 'Enter your PIN to open' : 'Set a PIN for your locked folder'}</b></div>
        {!st.has_pin && <p className="muted small" style={{ margin: 0 }}>Once set, you can move any photo here from the selection bar or photo viewer.</p>}
        <Field label="PIN">
          <input type="password" inputMode="numeric" autoComplete="off" value={pin} onChange={e => setPin(e.target.value)} minLength={4} maxLength={32} required autoFocus placeholder="4 or more characters" />
        </Field>
        {!st.has_pin && (
          <Field label="Confirm PIN">
            <input type="password" inputMode="numeric" autoComplete="off" value={confirm} onChange={e => setConfirm(e.target.value)} minLength={4} maxLength={32} required placeholder="Repeat PIN" />
          </Field>
        )}
        {err && <div className="callout danger"><Icon name="alert" size={15} /><span>{err}</span></div>}
        <div className="row"><button type="submit" className="btn primary" disabled={busy}>{busy ? 'Checking…' : st.has_pin ? 'Unlock' : 'Set PIN & open'}</button></div>
      </form>
    </div>
  )
}
