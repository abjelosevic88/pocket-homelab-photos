// Small helpers for assets: image URLs, dates, sizes, durations.
import { PHOTOS } from './api'
import type { Asset } from './types'

/** Thumbnail ("thumbnail" ≈ 400px on its short side, "preview" ≈ 1440px) of an asset, edits applied. */
export function thumb(a: Asset | string, size: 'thumbnail' | 'preview' | 'fullsize' = 'thumbnail', edited = true) {
  const id = typeof a === 'string' ? a : a.id
  const c = typeof a === 'string' ? '' : '&c=' + encodeURIComponent(a.thumbhash || '')
  return `${PHOTOS}/assets/${id}/thumbnail?size=${size}&edited=${edited}${c}`
}
export const original = (id: string) => `${PHOTOS}/assets/${id}/original`
export const playback = (id: string) => `${PHOTOS}/assets/${id}/video`
export const faceThumb = (personId: string) => `${PHOTOS}/people/${personId}/thumbnail`
export const isVideo = (a: Pick<Asset, 'kind'>) => a.kind === 'video'

export function bytes(n: number) {
  if (!n) return '0 B'
  const i = Math.min(Math.floor(Math.log(n) / Math.log(1024)), 4)
  return (n / 1024 ** i).toFixed(i ? 1 : 0) + ' ' + ['B', 'KB', 'MB', 'GB', 'TB'][i]
}

/** When it was taken, on the clock where it was taken ("2024-06-14T18:20:00", no zone). */
export const takenAt = (a: Asset) => a.taken_at || a.taken || ''

/** A wall-clock time without a zone is read as written (UTC), not in the browser's zone. */
const asWritten = (s: string) => (/T\d\d:\d\d(:\d\d(\.\d+)?)?$/.test(s) ? s + 'Z' : s)

export function fmtDate(s: string | undefined | null, opts: Intl.DateTimeFormatOptions = { day: 'numeric', month: 'long', year: 'numeric' }) {
  if (!s) return 'Unknown date'
  const d = new Date(asWritten(s))
  return isNaN(+d) ? 'Unknown date' : d.toLocaleDateString(undefined, { timeZone: 'UTC', ...opts })
}
export const fmtTime = (s: string) => new Date(asWritten(s)).toLocaleTimeString(undefined, { timeZone: 'UTC', hour: '2-digit', minute: '2-digit' })

/** Milliseconds → "1:23". */
export function fmtDuration(ms: number | undefined | null): string {
  if (!ms) return ''
  let secs = ms / 1000
  secs = Math.round(secs)
  if (!secs) return ''
  const h = Math.floor(secs / 3600), m = Math.floor(secs / 60) % 60, s = secs % 60
  return (h ? `${h}:${String(m).padStart(2, '0')}` : String(m)) + ':' + String(s).padStart(2, '0')
}

export type Grouping = 'all' | 'day' | 'month' | 'year'

export function groupLabel(key: string, g: Grouping) {
  if (g === 'all' || key === 'Unknown date') return key
  if (g === 'year') return key
  if (g === 'month') return fmtDate(key + '-01T12:00:00Z', { month: 'long', year: 'numeric' })
  return fmtDate(key + 'T12:00:00Z', { weekday: 'short', day: 'numeric', month: 'long', year: 'numeric' })
}

export function groupAssets(assets: Asset[], g: Grouping): [string, Asset[]][] {
  const out = new Map<string, Asset[]>()
  for (const a of assets) {
    const raw = takenAt(a)
    const key = g === 'all' ? 'All photos' : raw?.slice(0, g === 'year' ? 4 : g === 'month' ? 7 : 10) || 'Unknown date'
    const list = out.get(key)
    if (list) list.push(a)
    else out.set(key, [a])
  }
  return [...out.entries()]
}

export const plural = (n: number, one: string, many = one + 's') => `${n.toLocaleString()} ${n === 1 ? one : many}`

export function placeName(c: { city?: string | null; state?: string | null; country?: string | null } | undefined) {
  return c ? [c.city, c.country].filter(Boolean).join(', ') : ''
}
