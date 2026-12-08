// Where every tile of the photo grid goes, worked out here rather than by the
// browser: so the grid can draw only the rows near the screen and still know
// how tall all of it is, and which month is at the top, without measuring tiles.
import type { Asset } from './types'

export type Metrics = { width: number; row: number; gap: number; headed: boolean }
/** A row of tiles: items[start, end) of its group, at top (px from the group's top). */
export type Row = { top: number; start: number; end: number }
export type Box = { key: string; items: Asset[]; top: number; height: number; rowsTop: number; rows: Row[] }

/** The group heading's height and the space under it, and between groups (as in photos.css). */
export const HEAD = 32, HEAD_GAP = 8, GROUP_GAP = 22

/** A tile's width / height, as the CSS keeps it (between 0.6 and 2.2). */
export const ratio = (a: Asset) => Math.min(2.2, Math.max(0.6, a.width && a.height ? a.width / a.height : 1))

/** Tiles go left to right at their natural width until the next one wouldn't fit (what flex-wrap does). */
export function rows(items: Asset[], m: Metrics): Row[] {
  const out: Row[] = []
  let start = 0, used = 0
  for (let i = 0; i < items.length; i++) {
    const w = ratio(items[i]) * m.row
    if (i > start && used + m.gap + w > m.width) {
      out.push({ top: out.length * (m.row + m.gap), start, end: i })
      start = i; used = w
    } else used += (i > start ? m.gap : 0) + w
  }
  if (items.length) out.push({ top: out.length * (m.row + m.gap), start, end: items.length })
  return out
}

export function layout(groups: [string, Asset[]][], m: Metrics): { boxes: Box[]; height: number } {
  const boxes: Box[] = []
  let top = 0
  for (const [key, items] of groups) {
    const rs = rows(items, m)
    const rowsTop = m.headed ? HEAD + HEAD_GAP : 0
    const height = rowsTop + (rs.length ? rs.length * m.row + (rs.length - 1) * m.gap : 0)
    boxes.push({ key, items, top, height, rowsTop, rows: rs })
    top += height + GROUP_GAP
  }
  return { boxes, height: Math.max(0, top - GROUP_GAP) }
}

/** The first box ending below y (binary search; boxes are in order). */
export function boxAt(boxes: Box[], y: number) {
  let lo = 0, hi = boxes.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (boxes[mid].top + boxes[mid].height < y) lo = mid + 1
    else hi = mid
  }
  return lo
}

/** The first row of a box ending below y (y from the box's top). */
export function rowAt(b: Box, y: number, m: Metrics) {
  let lo = 0, hi = b.rows.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (b.rowsTop + b.rows[mid].top + m.row < y) lo = mid + 1
    else hi = mid
  }
  return lo
}
