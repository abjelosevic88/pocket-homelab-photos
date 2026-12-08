// ThumbHash placeholders: a photo's ~25-byte blurred preview (the format by
// Evan Wallace, MIT; see docs/attribution.md), drawn while its thumbnail loads.
// Both libraries send one with every photo, so a tile has its colours at once.

const cache = new Map<string, string>()
const CACHE_MAX = 3000
const SIDE = 20 // pixels on the longer side: plenty for a blur, cheap on an old phone
let canvas: HTMLCanvasElement | null = null

/** The placeholder of a base64 ThumbHash as an image URL ("" when there is none). */
export function thumbhashURL(hash: string | undefined | null): string {
  if (!hash) return ''
  const hit = cache.get(hash)
  if (hit !== undefined) return hit
  let url = ''
  try {
    const bytes = Uint8Array.from(atob(hash), c => c.charCodeAt(0))
    if (bytes.length >= 5) {
      const { w, h, rgba } = decode(bytes)
      canvas ||= document.createElement('canvas')
      canvas.width = w; canvas.height = h
      const ctx = canvas.getContext('2d')
      if (ctx) { ctx.putImageData(new ImageData(rgba, w, h), 0, 0); url = canvas.toDataURL() }
    }
  } catch { url = '' }
  if (cache.size >= CACHE_MAX) cache.delete(cache.keys().next().value!)
  cache.set(hash, url)
  return url
}

/** A ThumbHash's pixels (the reference decoder, at a fixed small size). */
export function decode(hash: Uint8Array): { w: number; h: number; rgba: Uint8ClampedArray<ArrayBuffer> } {
  const { PI, min, max, cos, round } = Math
  const header24 = hash[0] | (hash[1] << 8) | (hash[2] << 16)
  const header16 = hash[3] | (hash[4] << 8)
  const lDC = (header24 & 63) / 63
  const pDC = ((header24 >> 6) & 63) / 31.5 - 1
  const qDC = ((header24 >> 12) & 63) / 31.5 - 1
  const lScale = ((header24 >> 18) & 31) / 31
  const hasAlpha = header24 >> 23 !== 0
  const pScale = ((header16 >> 3) & 63) / 63
  const qScale = ((header16 >> 9) & 63) / 63
  const isLandscape = header16 >> 15 !== 0
  const lx = max(3, isLandscape ? (hasAlpha ? 5 : 7) : header16 & 7)
  const ly = max(3, isLandscape ? header16 & 7 : hasAlpha ? 5 : 7)
  const aDC = hasAlpha ? (hash[5] & 15) / 15 : 1
  const aScale = (hash[5] >> 4) / 15

  const acStart = hasAlpha ? 6 : 5
  let acIndex = 0
  const channel = (nx: number, ny: number, scale: number) => {
    const ac: number[] = []
    for (let cy = 0; cy < ny; cy++)
      for (let cx = cy ? 0 : 1; cx * ny < nx * (ny - cy); cx++) {
        ac.push((((hash[acStart + (acIndex >> 1)] >> ((acIndex & 1) << 2)) & 15) / 7.5 - 1) * scale)
        acIndex++
      }
    return ac
  }
  const lAC = channel(lx, ly, lScale)
  const pAC = channel(3, 3, pScale * 1.25) // saturation boosted to make up for quantization
  const qAC = channel(3, 3, qScale * 1.25)
  const aAC = hasAlpha ? channel(5, 5, aScale) : []

  const ratio = aspect(hash)
  const w = max(1, round(ratio > 1 ? SIDE : SIDE * ratio))
  const h = max(1, round(ratio > 1 ? SIDE / ratio : SIDE))
  const rgba = new Uint8ClampedArray(w * h * 4)
  const nx = max(lx, hasAlpha ? 5 : 3), ny = max(ly, hasAlpha ? 5 : 3)
  const fx = new Float64Array(nx), fy = new Float64Array(ny)
  for (let y = 0, i = 0; y < h; y++) {
    for (let cy = 0; cy < ny; cy++) fy[cy] = cos(PI / h * (y + 0.5) * cy)
    for (let x = 0; x < w; x++, i += 4) {
      let l = lDC, p = pDC, q = qDC, a = aDC
      for (let cx = 0; cx < nx; cx++) fx[cx] = cos(PI / w * (x + 0.5) * cx)
      for (let cy = 0, j = 0; cy < ly; cy++)
        for (let cx = cy ? 0 : 1, fy2 = fy[cy] * 2; cx * ly < lx * (ly - cy); cx++, j++) l += lAC[j] * fx[cx] * fy2
      for (let cy = 0, j = 0; cy < 3; cy++)
        for (let cx = cy ? 0 : 1, fy2 = fy[cy] * 2; cx < 3 - cy; cx++, j++) {
          const f = fx[cx] * fy2
          p += pAC[j] * f
          q += qAC[j] * f
        }
      if (hasAlpha)
        for (let cy = 0, j = 0; cy < 5; cy++)
          for (let cx = cy ? 0 : 1, fy2 = fy[cy] * 2; cx < 5 - cy; cx++, j++) a += aAC[j] * fx[cx] * fy2
      const b = l - 2 / 3 * p
      const r = (3 * l - b + q) / 2
      const g = r - q
      rgba[i] = 255 * min(1, max(0, r))
      rgba[i + 1] = 255 * min(1, max(0, g))
      rgba[i + 2] = 255 * min(1, max(0, b))
      rgba[i + 3] = 255 * min(1, max(0, a))
    }
  }
  return { w, h, rgba }
}

/** The width / height a ThumbHash was made from, roughly. */
function aspect(hash: Uint8Array) {
  const header = hash[3]
  const hasAlpha = (hash[2] & 0x80) !== 0
  const isLandscape = (hash[4] & 0x80) !== 0
  const lx = isLandscape ? (hasAlpha ? 5 : 7) : header & 7
  const ly = isLandscape ? header & 7 : hasAlpha ? 5 : 7
  return lx / ly || 1
}
