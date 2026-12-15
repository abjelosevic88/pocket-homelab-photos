// Minimal fetch wrapper for the JSON API, the library (Pocket's contract) and the clouds.
import type { Album, AlbumActivityItem, AlbumChange, Asset, Bucket, CloudAccount, CloudItem, CloudItemsPage, CloudMarker, CloudProvider, DuplicateGroup, Face, Features, MapMarker, Memory, Partner, Partners, People, Person, PhotoPage, PhotoQuery, SharedLink, Stats, VaultStatus } from './types'
export class ApiError extends Error {
  status: number
  data: Record<string, unknown>
  constructor(status: number, message: string, data: Record<string, unknown> = {}) {
    super(message)
    this.status = status
    this.data = data
  }
}

async function request<T>(method: string, url: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const headers: Record<string, string> = { 'X-Pocket-Source': 'web' }
  const init: RequestInit = { method, headers, credentials: 'same-origin', signal }
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    init.body = JSON.stringify(body)
  }
  const res = await fetch(url, init)
  if (res.status === 401 && !url.includes('/auth/') && !url.includes('/locked/unlock')) window.dispatchEvent(new CustomEvent('pp:unauthorized'))
  if (!res.ok) {
    let msg = res.statusText || `Request failed (${res.status})`
    let data: Record<string, unknown> = {}
    try {
      data = await res.json()
      // Photos answers { error }; an older proxy { message: string | string[] }
      const m = data.message
      msg = (data.error as string) || (Array.isArray(m) ? m.join(', ') : (m as string)) || msg
    } catch {}
    if (data.code === 'connection_unavailable') window.dispatchEvent(new CustomEvent('pp:connection-unavailable', { detail: msg }))
    throw new ApiError(res.status, msg, data)
  }
  if (res.status === 204) return undefined as T
  const text = await res.text()
  return (text ? JSON.parse(text) : undefined) as T
}

export const api = {
  get: <T>(url: string, signal?: AbortSignal) => request<T>('GET', url, undefined, signal),
  post: <T>(url: string, body?: unknown, signal?: AbortSignal) => request<T>('POST', url, body, signal),
  put: <T>(url: string, body?: unknown) => request<T>('PUT', url, body),
  patch: <T>(url: string, body?: unknown) => request<T>('PATCH', url, body),
  del: <T>(url: string, body?: unknown) => request<T>('DELETE', url, body),
}

export const V1 = '/api/v1'
/** Pocket's library contract: the same routes and shapes whichever library is behind Photos. */
export const PHOTOS = V1 + '/photos'

export const photos = {
  features: (signal?: AbortSignal) => api.get<Features>(`${PHOTOS}/features`, signal),
  timeline: (signal?: AbortSignal) => api.get<Bucket[]>(`${PHOTOS}/timeline`, signal),
  search: (q: PhotoQuery, signal?: AbortSignal) => api.post<PhotoPage>(`${PHOTOS}/search`, q, signal),
  stats: (signal?: AbortSignal) => api.get<Stats>(`${PHOTOS}/stats`, signal),
  map: (signal?: AbortSignal) => api.get<MapMarker[]>(`${PHOTOS}/map`, signal),
  memories: (signal?: AbortSignal) => api.get<Memory[]>(`${PHOTOS}/memories`, signal),
  asset: (id: string, signal?: AbortSignal) => api.get<Asset>(`${PHOTOS}/assets/${id}`, signal),
  /** Whether a video plays in a browser yet: asked when it didn't. */
  videoState: (id: string) => api.get<{ state: 'ready' | 'preparing' | 'failed'; error?: string }>(`${PHOTOS}/assets/${id}/video/state`),
  update: (id: string, p: { favorite?: boolean; archived?: boolean; description?: string; rating?: number; taken_at?: string; lat?: number; lon?: number; clear_location?: boolean }) => api.patch<Asset>(`${PHOTOS}/assets/${id}`, p),
  updateMany: (ids: string[], p: { favorite?: boolean; archived?: boolean }) => api.patch<void>(`${PHOTOS}/assets`, { ids, ...p }),
  trash: (ids: string[], force = false) => api.post<void>(`${PHOTOS}/assets/trash`, { ids, force }),
  restore: (ids: string[]) => api.post<void>(`${PHOTOS}/assets/restore`, { ids }),
  edits: (id: string, signal?: AbortSignal) => api.get<{ edits: Edit[]; width?: number; height?: number }>(`${PHOTOS}/assets/${id}/edits`, signal),
  setEdits: (id: string, edits: Edit[]) => api.put<void>(`${PHOTOS}/assets/${id}/edits`, { edits }),
  clearEdits: (id: string) => api.del<void>(`${PHOTOS}/assets/${id}/edits`),
  albums: (signal?: AbortSignal) => api.get<Album[]>(`${PHOTOS}/albums`, signal),
  createAlbum: (name: string, ids: string[] = []) => api.post<Album>(`${PHOTOS}/albums`, { name, ids }),
  renameAlbum: (id: string, name: string) => api.patch<Album>(`${PHOTOS}/albums/${id}`, { name }),
  updateAlbum: (id: string, p: { name?: string; description?: string; cover_id?: string }) => api.patch<Album>(`${PHOTOS}/albums/${id}`, p),
  albumActivity: (albumId: string, signal?: AbortSignal) => api.get<{ items: AlbumActivityItem[] }>(`${PHOTOS}/albums/${albumId}/activity`, signal),
  addAlbumActivity: (albumId: string, p: { asset_id?: string; kind: 'comment' | 'like'; body?: string }) => api.post<AlbumActivityItem>(`${PHOTOS}/albums/${albumId}/activity`, p),
  deleteAlbumActivity: (albumId: string, activityId: string) => api.del<void>(`${PHOTOS}/albums/${albumId}/activity/${activityId}`),
  createCollage: (ids: string[]) => api.post<Asset>(`${PHOTOS}/creations/collage`, { ids }),
  createAnimation: (ids: string[], delay_ms = 550) => api.post<Asset>(`${PHOTOS}/creations/animation`, { ids, delay_ms }),
  deleteAlbum: (id: string) => api.del<void>(`${PHOTOS}/albums/${id}`),
  addToAlbum: (id: string, ids: string[]) => api.post<AlbumChange>(`${PHOTOS}/albums/${id}/assets`, { ids }),
  removeFromAlbum: (id: string, ids: string[]) => api.del<AlbumChange>(`${PHOTOS}/albums/${id}/assets`, { ids }),
  album: (id: string, signal?: AbortSignal) => api.get<Album>(`${PHOTOS}/albums/${id}`, signal),
  sharePeople: (signal?: AbortSignal) => api.get<{ email: string; name?: string }[]>(`${PHOTOS}/share-people`, signal),
  shareAlbum: (id: string, email: string, role: 'editor' | 'viewer') => api.put<Album>(`${PHOTOS}/albums/${id}/members`, { email, role }),
  unshareAlbum: (id: string, email: string) => api.del<void>(`${PHOTOS}/albums/${id}/members?email=${encodeURIComponent(email)}`),
  people: (page = 1, size = 100, signal?: AbortSignal, hidden = false) => api.get<People>(`${PHOTOS}/people` + qs({ page, size, hidden: hidden ? 'true' : undefined }), signal),
  person: (id: string) => api.get<Person>(`${PHOTOS}/people/${id}`),
  renamePerson: (id: string, name: string) => api.patch<Person>(`${PHOTOS}/people/${id}`, { name }),
  hidePerson: (id: string, hidden: boolean) => api.patch<Person>(`${PHOTOS}/people/${id}`, { hidden }),
  mergePeople: (id: string, ids: string[]) => api.post<Person>(`${PHOTOS}/people/${id}/merge`, { ids }),
  createPerson: (name: string) => api.post<Person>(`${PHOTOS}/people`, { name }),
  setPersonCover: (id: string, assetId: string) => api.patch<Person>(`${PHOTOS}/people/${id}`, { cover_asset_id: assetId }),
  faces: (assetId: string, signal?: AbortSignal) => api.get<{ items: Face[] }>(`${PHOTOS}/assets/${assetId}/faces`, signal),
  /** who a face is: a person there is (person_id, "" for nobody) or a new one (person_name) */
  setFace: (faceId: string, who: { person_id?: string; person_name?: string }) => api.patch<Face>(`${PHOTOS}/faces/${faceId}`, who),
  addFace: (assetId: string, box: Face['box'], who: { person_id?: string; person_name?: string }) => api.post<Face>(`${PHOTOS}/assets/${assetId}/faces`, { box, ...who }),
  removeFace: (faceId: string) => api.del<void>(`${PHOTOS}/faces/${faceId}`),
  duplicates: (signal?: AbortSignal) => api.get<{ items: DuplicateGroup[] }>(`${PHOTOS}/duplicates`, signal),
  resolveDuplicates: (id: string, keep: string[], trash: string[]) => api.post<{ ok: boolean }>(`${PHOTOS}/duplicates/${id}/resolve`, { keep, trash }),
  links: (signal?: AbortSignal) => api.get<SharedLink[]>(`${PHOTOS}/shared-links`, signal),
  createLink: (body: { album_id?: string; ids?: string[]; label?: string; password?: string; expires_at?: string; allow_download: boolean; allow_upload?: boolean; show_metadata: boolean }) => api.post<SharedLink>(`${PHOTOS}/shared-links`, body),
  deleteLink: (id: string) => api.del<void>(`${PHOTOS}/shared-links/${id}`),
  partners: (signal?: AbortSignal) => api.get<Partners>(`${PHOTOS}/partners`, signal),
  addPartner: (email: string) => api.put<Partner>(`${PHOTOS}/partners`, { email }),
  setPartnerTimeline: (email: string, show_in_timeline: boolean) => api.patch<{ ok: boolean }>(`${PHOTOS}/partners`, { email, show_in_timeline }),
  removePartner: (email: string, direction: 'out' | 'in' = 'out') => api.del<void>(`${PHOTOS}/partners` + qs({ email, direction })),
  vaultStatus: (signal?: AbortSignal) => api.get<VaultStatus>(`${PHOTOS}/locked/status`, signal),
  setVaultPIN: (pin: string, current_pin?: string) => api.post<{ ok: boolean; has_pin: boolean; unlocked: boolean }>(`${PHOTOS}/locked/pin`, { pin, current_pin }),
  unlockVault: (pin: string) => api.post<{ ok: boolean; unlocked: boolean }>(`${PHOTOS}/locked/unlock`, { pin }),
  lockVault: () => api.post<{ ok: boolean; unlocked: boolean }>(`${PHOTOS}/locked/lock`),
  lockAssets: (ids: string[]) => api.post<{ locked: number }>(`${PHOTOS}/assets/lock`, { ids }),
  unlockAssets: (ids: string[]) => api.post<{ unlocked: number }>(`${PHOTOS}/assets/unlock`, { ids }),
  /** A ZIP of the photos, as a Blob. */
  download: async (ids: string[]) => {
    const r = await fetch(`${PHOTOS}/download`, { method: 'POST', credentials: 'same-origin', headers: { 'Content-Type': 'application/json', 'X-Pocket-Source': 'web' }, body: JSON.stringify({ ids }) })
    if (!r.ok) throw new Error('The download could not be prepared')
    return r.blob()
  },
}

export type Edit =
  | { op: 'crop'; x: number; y: number; width: number; height: number }
  | { op: 'rotate'; angle: number }
  | { op: 'mirror'; axis: 'horizontal' | 'vertical' }
  | { op: 'adjust'; brightness?: number; contrast?: number; saturation?: number }

export const qs = (o: Record<string, string | number | boolean | undefined | null>) => {
  const p = new URLSearchParams()
  for (const [k, v] of Object.entries(o)) if (v !== undefined && v !== null && v !== '' && v !== false) p.set(k, String(v))
  const s = p.toString()
  return s ? '?' + s : ''
}

export const isAbort = (e: unknown) => (e as Error)?.name === 'AbortError'

// ---------- clouds: Nextcloud, WebDAV, S3, Google Drive, OneDrive, Dropbox (docs/clouds.md) ----------

const CLOUDS = V1 + '/clouds'
export type CloudFilter = 'all' | 'new' | 'imported' | 'located' | 'unlocated'

export const clouds = {
  timeline: (p: { account: number; filter?: CloudFilter; type?: 'image' | 'video' | ''; q?: string }, signal?: AbortSignal) => api.get<{ timeBucket: string; count: number }[]>(`${CLOUDS}/timeline` + qs(p), signal),
  providers: (signal?: AbortSignal) => api.get<CloudProvider[]>(`${CLOUDS}/providers`, signal),
  list: (signal?: AbortSignal) => api.get<CloudAccount[]>(CLOUDS, signal),
  create: (body: { kind: string; name: string; root: string; via?: 'core'; fields: Record<string, string> }) => api.post<CloudAccount>(CLOUDS, body),
  update: (id: number, body: { name?: string; root?: string; fields?: Record<string, string> }) => api.put<CloudAccount>(`${CLOUDS}/${id}`, body),
  remove: (id: number) => api.del<void>(`${CLOUDS}/${id}`),
  scan: (id: number) => api.post<CloudAccount>(`${CLOUDS}/${id}/scan`),
  oauthStart: (kind: string, account?: number) => api.get<{ url: string }>(`${CLOUDS}/oauth/${kind}/start` + qs({ json: 1, account })),
  items: (p: { account?: number; cursor?: string | null; limit?: number; filter?: CloudFilter; type?: 'image' | 'video' | ''; q?: string; date?: string; order?: 'desc' | 'asc' }, signal?: AbortSignal) =>
    api.get<CloudItemsPage>(`${CLOUDS}/items` + qs({ ...p, filter: p.filter === 'all' ? undefined : p.filter }), signal),
  item: (id: number, signal?: AbortSignal) => api.get<CloudItem>(`${CLOUDS}/items/${id}`, signal),
  importItem: (id: number) => api.post<{ status: 'imported' | 'duplicate'; asset_id?: string }>(`${CLOUDS}/items/${id}/import`),
  map: (account?: number, signal?: AbortSignal) => api.get<CloudMarker[]>(`${CLOUDS}/map` + qs({ account }), signal),
}
export const cloudThumb = (id: number) => `${CLOUDS}/items/${id}/thumb`
export const cloudPreview = (id: number) => `${CLOUDS}/items/${id}/preview`
export const cloudOriginal = (id: number) => `${CLOUDS}/items/${id}/original`
