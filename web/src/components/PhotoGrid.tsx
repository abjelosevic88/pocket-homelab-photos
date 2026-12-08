// The date-grouped grid of thumbnails, with selection (click, shift-click a range, a whole day).
//
// Only the rows near the screen are drawn: the layout (lib/layout) says where every
// tile goes, so the grid has its full height and the month at the top without the
// browser measuring thousands of tiles, and a long scroll stays light on a phone.
import { memo, type MouseEvent, useCallback, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useApp } from '../lib/app-context'
import { boxAt, HEAD, layout, type Metrics, ratio, rowAt } from '../lib/layout'
import { fmtDuration, type Grouping, groupAssets, groupLabel, isVideo, takenAt, thumb } from '../lib/photos'
import { thumbhashURL } from '../lib/thumbhash'
import type { Asset } from '../lib/types'
import { Icon } from './icons'
import { useMediaQuery } from './ui'

/** The window of the grid drawn: [top, bottom) in px from the grid's top. */
type Span = { top: number; bottom: number }
/** Fewer photos than this are all drawn: too few for leaving some out to matter. */
const SMALL = 200
const EVERYTHING: Span = { top: 0, bottom: Infinity }

export function PhotoGrid({ assets, grouping, selected, setSelected, selecting, onOpen, onTopMonth }: {
  assets: Asset[]
  grouping: Grouping
  selected: Set<string>
  setSelected: (fn: (s: Set<string>) => Set<string>) => void
  selecting: boolean
  onOpen: (index: number) => void
  /** The month ("2024-06") of the photos at the top of the screen, "" at the very top. */
  onTopMonth?: (month: string) => void
}) {
  const { density } = useApp()
  const mobile = useMediaQuery('(max-width: 767px)')
  const last = useRef<string | null>(null)
  const groups = useMemo(() => groupAssets(assets, grouping), [assets, grouping])
  const index = useMemo(() => new Map(assets.map((a, i) => [a.id, i])), [assets])
  const picking = selecting || selected.size > 0

  const el = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(0)
  useLayoutEffect(() => {
    const node = el.current
    if (!node) return
    setWidth(Math.floor(node.getBoundingClientRect().width))
    const ro = new ResizeObserver(es => setWidth(Math.floor(es[0].contentRect.width)))
    ro.observe(node)
    return () => ro.disconnect()
  }, [])
  const compact = density === 'compact'
  const m: Metrics = useMemo(() => ({
    width, headed: grouping !== 'all',
    row: mobile ? (compact ? 84 : 112) : compact ? 128 : 190,
    gap: mobile ? 2 : compact ? 3 : 4,
  }), [width, grouping, mobile, compact])
  const { boxes, height } = useMemo(() => (width ? layout(groups, m) : { boxes: [], height: 0 }), [groups, m, width])

  // what is near the screen, followed on scroll (one read of the grid's place per frame)
  const [span, setSpan] = useState<Span>({ top: 0, bottom: 0 })
  const report = useRef(onTopMonth)
  report.current = onTopMonth
  const reporting = !!onTopMonth
  useLayoutEffect(() => {
    const node = el.current
    const root = (node?.closest('.content') as HTMLElement | null) || document.scrollingElement as HTMLElement | null
    if (!node || !root) return
    let frame = 0
    const update = () => {
      const view = root === document.scrollingElement ? { top: 0, height: window.innerHeight } : root.getBoundingClientRect()
      const gridTop = node.getBoundingClientRect().top - view.top // where the grid starts, on screen
      const extra = Math.max(600, view.height) // drawn above and below, so a fling doesn't show holes
      const step = extra / 2
      const top = Math.max(0, Math.floor((-gridTop - extra) / step) * step)
      const bottom = Math.ceil((view.height - gridTop + extra) / step) * step
      setSpan(old => (old.top === top && old.bottom === bottom ? old : { top, bottom }))
      if (report.current) {
        let month = ''
        if (root.scrollTop >= 80 && boxes.length) {
          const y = 100 - gridTop // 100px under the top of the screen, in the grid
          const b = boxes[Math.min(boxAt(boxes, y), boxes.length - 1)]
          const row = b.rows[Math.min(rowAt(b, y - b.top, m), b.rows.length - 1)]
          month = row ? takenAt(b.items[row.start]).slice(0, 7) : ''
        }
        report.current(month) // the same month again changes nothing
      }
    }
    const onScroll = () => { cancelAnimationFrame(frame); frame = requestAnimationFrame(update) }
    const target: EventTarget = root === document.scrollingElement ? window : root
    target.addEventListener('scroll', onScroll, { passive: true })
    window.addEventListener('resize', onScroll)
    update()
    return () => { cancelAnimationFrame(frame); target.removeEventListener('scroll', onScroll); window.removeEventListener('resize', onScroll) }
  }, [boxes, m, reporting])

  const toggle = (a: Asset, range: boolean) => {
    setSelected(old => {
      const n = new Set(old)
      if (range && last.current && index.has(last.current)) {
        const s = index.get(last.current)!, e = index.get(a.id)!
        assets.slice(Math.min(s, e), Math.max(s, e) + 1).forEach(x => n.add(x.id))
      } else if (n.has(a.id)) n.delete(a.id)
      else n.add(a.id)
      return n
    })
    last.current = a.id
  }
  const open = (a: Asset, e: MouseEvent) => { if (picking || e.shiftKey) toggle(a, e.shiftKey); else onOpen(index.get(a.id)!) }
  // the same functions for every render, so a tile only draws again when it changes
  const latest = useRef({ toggle, open })
  latest.current = { toggle, open }
  const onToggle = useCallback((a: Asset, range: boolean) => latest.current.toggle(a, range), [])
  const onTile = useCallback((a: Asset, e: MouseEvent) => latest.current.open(a, e), [])

  const win = assets.length < SMALL ? EVERYTHING : span
  const first = boxAt(boxes, win.top)
  const shown = []
  for (let i = first; i < boxes.length && boxes[i].top < win.bottom; i++) shown.push(boxes[i])
  return (
    <div ref={el} className={`photo-groups virtual ${picking ? 'picking' : ''}`} style={{ height }}>
      {shown.map(b => {
        const all = b.items.every(a => selected.has(a.id))
        const from = rowAt(b, win.top - b.top, m)
        const rows = []
        for (let r = from; r < b.rows.length && b.top + b.rowsTop + b.rows[r].top < win.bottom; r++) rows.push(r)
        return (
          <section className="photo-group" key={b.key} style={{ top: b.top, height: b.height }}>
            {m.headed && (
              <h2 className="group-head" style={{ height: HEAD }}>
                <button type="button" className={`group-check ${all ? 'on' : ''}`} aria-label={`Select ${groupLabel(b.key, grouping)}`} aria-pressed={all}
                  onClick={() => setSelected(old => { const n = new Set(old); b.items.forEach(a => (all ? n.delete(a.id) : n.add(a.id))); return n })}>
                  <Icon name={all ? 'check-circle' : 'circle'} size={17} />
                </button>
                <span>{groupLabel(b.key, grouping)}</span>
                <span className="group-count tnum">{b.items.length}</span>
              </h2>
            )}
            {rows.map(r => {
              const row = b.rows[r]
              return (
                <div key={row.start} className={`photo-row ${r === b.rows.length - 1 ? 'last' : ''}`}
                  style={{ top: b.rowsTop + row.top, height: m.row, gap: m.gap, ['--row' as string]: m.row + 'px' }}>
                  {b.items.slice(row.start, row.end).map(a => <Tile key={a.id} a={a} on={selected.has(a.id)} toggle={onToggle} open={onTile} />)}
                </div>
              )
            })}
          </section>
        )
      })}
    </div>
  )
}

const Tile = memo(function Tile({ a, on, toggle, open }: { a: Asset; on: boolean; toggle: (a: Asset, range: boolean) => void; open: (a: Asset, e: MouseEvent) => void }) {
  const ph = thumbhashURL(a.thumbhash)
  return (
    <div data-photo-month={takenAt(a).slice(0, 7)} className={`tile ${on ? 'selected' : ''}`} style={{ ['--ar' as string]: ratio(a) }}>
      <button type="button" className="tile-open" aria-label={`Open ${a.description || a.name || 'photo'}`} onClick={e => open(a, e)}>
        <img src={thumb(a)} loading="lazy" decoding="async" alt="" draggable={false} style={ph ? { backgroundImage: `url(${ph})` } : undefined}
          onError={e => e.currentTarget.classList.add('broken')} />
        {isVideo(a) && <span className="tile-badge"><Icon name="play" size={10} />{fmtDuration(a.duration_ms) || 'Video'}</span>}
        {a.live_video_id && <span className="tile-badge"><Icon name="live" size={11} />Live</span>}
        {a.favorite && <span className="tile-fav"><Icon name="heart" size={15} fill /></span>}
      </button>
      <button type="button" className="tile-check" aria-label={`Select ${a.name || 'photo'}`} aria-pressed={on} onClick={e => toggle(a, e.shiftKey)}>
        <Icon name={on ? 'check' : 'circle'} size={on ? 13 : 20} strokeWidth={on ? 3 : 1.75} />
      </button>
    </div>
  )
})
