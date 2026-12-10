export interface User {
  id: number
  email: string
  name: string
  username?: string
  role: 'admin' | 'user'
}

export interface AuthStatus {
  photolab_url?: string
  needs_setup: boolean
  auth_mode: 'local' | 'proxy' | 'none'
  authenticated: boolean
  user: User | null
  version: string
  title?: string
  oidc?: boolean
  oidc_name?: string
  core_configured?: boolean
  /** The Immich versions this release was tested with, and the one it bundles. */
  immich?: { tested_min: string; tested_max: string; bundled: string }
}

/** Who the person is on their library (Pocket's shape, not the library's own). */
export interface LibraryUser {
  name?: string
  email?: string
  quota_bytes?: number | null
  used_bytes?: number | null
}

/** GET /connection: whose Immich this person reaches, and how. */
export interface Connection {
  connected: boolean
  via?: 'core' | 'direct' | 'bundled' | 'native'
  core?: boolean
  /** Pocket Photos came with its own Immich (everyone has an account there). */
  bundled?: boolean
  /** Your own login on that Immich, for Immich's phone app. */
  immich_login?: { email: string; password: string }
  /** Admins: Immich's administrator. */
  bundled_admin?: { email: string; password: string }
  public_url?: string
  server_configured?: boolean
  message?: string
  user?: LibraryUser
  /** Where the library lives: "immich-bundled", "immich-external" or "native". */
  driver?: string
  /** The Immich version behind this connection and whether this release was tested with it. */
  immich?: ImmichCompat
}

/** GET /inbox: where a phone backup app sends photos (any library). */
export interface Inbox {
  enabled: boolean
  url: string
  username: string
  driver: string
  received: number
  /** .aae / .xmp sent along: kept next to their photo, or waiting for it to arrive */
  sidecars?: { kept: number; waiting: number }
  duplicates: number
  last_at?: string
  watch?: { folder: string; imported: number; last_at?: string; after: string }
}

/** GET /library/status: the Pocket library (driver "native"). */
export interface LibraryStatus {
  driver: string
  counts?: { assets: number; images: number; videos: number; trashed: number; bytes: number; waiting: number; failed: number; jobs: number; failed_jobs: number }
  tools?: Record<string, boolean>
  workers?: { metadata: number; thumbnail: number; video: number }
  free_bytes?: number
  dir?: string
  holds?: { id: string; reason: string; expires: string }[]
}

/** The ML add-on (Settings → Your photo library, GET /library/ml). */
export interface MLSettings {
  smart_search: boolean
  faces: boolean
  ocr: boolean
  duplicates: boolean
  search_language: 'english' | 'multilingual'
  search_cutoff: number
  face_model: 'sface' | 'buffalo_l'
  face_match: number
  face_min_group: number
  duplicate_match: number
}

export interface ExternalLib {
  id: number
  owner_id: number
  owner_email?: string
  name: string
  path: string
  last_scan_at?: string
  last_error?: string
  asset_count: number
  created_at: string
  scanning?: boolean
}

export interface MLStatus {
  driver: string
  configured: boolean
  answering: boolean
  error?: string
  url?: string
  version?: string
  switches: MLSettings
  defaults: MLSettings
  addon?: Partial<Record<'embed' | 'faces' | 'faces_buffalo_l' | 'ocr' | 'multilingual', { state: string; model: string; loaded?: boolean; device?: string; error?: string }>>
  features?: Partial<Record<'smart_search' | 'faces' | 'ocr', Feature>>
  progress?: { photos: number; done: Record<string, number>; queued: Record<string, number>; failed: Record<string, number>; people: number; faces: number; duplicates: number }
}

/** A face on a photo: its box in fractions of the picture (x1, y1, x2, y2). */
export interface Face { id: string; box: [number, number, number, number]; person_id?: string; person_name?: string; manual?: boolean }

export interface DuplicateGroup { id: string; assets: Asset[] }

export interface ImmichCompat { version: string; tested: boolean; tested_min: string; tested_max: string }

// ---------- Pocket's library contract (sdk/photos.go in Pocket Core) ----------

export interface Place {
  city?: string
  state?: string
  country?: string
  lat?: number
  lon?: number
}

export interface Camera {
  make?: string
  model?: string
  lens?: string
  f_number?: number
  exposure?: string
  iso?: number
  focal_length?: number
}

export interface Asset {
  id: string
  kind: 'image' | 'video' | string
  name: string
  mime?: string
  /** The clock where it was taken, without a zone: "2024-06-14T18:20:00". */
  taken_at?: string
  /** The moment, RFC 3339. */
  taken?: string
  added_at?: string
  favorite: boolean
  archived: boolean
  trashed: boolean
  locked?: boolean
  edited?: boolean
  width?: number
  height?: number
  duration_ms?: number
  live_video_id?: string
  stack_id?: string
  thumbhash?: string
  description?: string
  rating?: number
  size?: number
  place?: Place
  camera?: Camera
  people?: { id: string; name?: string }[]
}

export interface PhotoQuery {
  text?: string
  match?: 'smart' | 'metadata' | 'filename' | 'ocr'
  kind?: 'image' | 'video' | ''
  favorite?: boolean
  archived?: boolean
  trashed?: boolean
  locked?: boolean
  partner_email?: string
  album_id?: string
  person_id?: string
  person_ids?: string[]
  city?: string
  state?: string
  country?: string
  make?: string
  model?: string
  rating_min?: number
  from?: string
  until?: string
  before?: string
  sort?: 'taken' | 'added'
  order?: 'desc' | 'asc'
  cursor?: string
  limit?: number
  details?: boolean
}

export interface PhotoPage { items: Asset[]; next?: string }

export interface Album {
  id: string
  name: string
  description?: string
  count: number
  cover_id?: string
  shared?: boolean
  start?: string
  end?: string
  members?: { email?: string; name?: string; role: string }[]
}

export interface AlbumChange { done: string[]; failed?: { id: string; reason: string }[] }

export interface AlbumActivityItem {
  id: string
  album_id: string
  asset_id?: string
  user_email?: string
  user_name?: string
  kind: 'comment' | 'like'
  body?: string
  created_at: string
  mine: boolean
}

export interface Person {
  id: string
  name: string
  birth_date?: string
  hidden?: boolean
}

export interface People { items: Person[]; more?: boolean; total: number }

export interface Memory {
  id: string
  kind: string
  at: string
  year?: number
  title?: string
  assets: Asset[]
}

export interface SharedLink {
  id: string
  url?: string
  kind: 'album' | 'photos'
  label?: string
  protected?: boolean
  expires_at?: string
  allow_download: boolean
  allow_upload?: boolean
  show_metadata: boolean
  album_id?: string
  album_name?: string
  cover_id?: string
  ids?: string[]
}

export interface Partner {
  email: string
  name?: string
  show_in_timeline: boolean
  created_at?: string
}

export interface Partners {
  sharing_with: Partner[]
  shared_by: Partner[]
}

export interface VaultStatus {
  has_pin: boolean
  unlocked: boolean
}

export interface MapMarker {
  id: string
  lat: number
  lon: number
  city?: string | null
  state?: string | null
  country?: string | null
  /** A photo in a cloud rather than in the library: its thumbnail, drawn with a hollow ring. */
  cloud?: boolean
  src?: string
}

export interface Stats { images: number; videos: number; total: number }

export interface Bucket { date: string; count: number }

export type FeatureName = 'smart_search' | 'faces' | 'ocr' | 'memories' | 'map' | 'shared_links' | 'viewer_edits' | 'stacks' | 'phone_backup' | 'trash'
export interface Feature { status: 'ok' | 'needs_addon' | 'unavailable' | 'unsupported'; reason?: string }
/** What the library can do for this person now (GET /photos/features). */
export interface Features { contract: string; driver: string; features: Partial<Record<FeatureName, Feature>> }

// ---------- clouds (docs/clouds.md) ----------
export type CloudKind = 'nextcloud' | 'webdav' | 's3' | 'gdrive' | 'onedrive' | 'dropbox'

export interface CloudField { key: string; label: string; secret?: boolean; placeholder?: string; help?: string; optional?: boolean }

/** GET /clouds/providers: what can be connected on this box, and how. */
export interface CloudProvider {
  kind: CloudKind
  name: string
  auth: 'form' | 'oauth' | 'core'
  configured: boolean
  fields: CloudField[]
  help?: string
  setup?: { console: string; console_name: string; steps: string[]; redirect_uri: string; env: string[] } | null
}

export interface CloudCounts { items: number; photos: number; videos: number; located: number; imported: number }

export interface CloudAccount {
  id: number
  kind: CloudKind
  name: string
  root: string
  via?: 'core' | ''
  login?: string
  status: 'idle' | 'scanning' | 'error' | 'reconnect'
  error?: string
  last_scan_at?: string
  next_scan_at?: string
  scan?: { seen: number; indexed: number }
  counts: CloudCounts
  created_at: string
}

export interface CloudItem {
  id: number
  account_id: number
  name: string
  path: string
  mime: string
  size: number
  taken_at?: string
  modified_at?: string
  width?: number
  height?: number
  lat?: number
  lon?: number
  city?: string
  country?: string
  camera?: string
  video: boolean
  duration_ms?: number
  imported_asset_id?: string
  import_status?: '' | 'imported' | 'duplicate'
  has_thumb: boolean
  web_url?: string
}

export interface CloudItemsPage { items: CloudItem[]; next_cursor?: string | null; total: number }

/** GET /clouds/map: every located item (city/country are optional extras). */
export interface CloudMarker { id: number; lat: number; lon: number; account_id: number; city?: string; country?: string }
