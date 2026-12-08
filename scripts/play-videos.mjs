// Plays videos in a real browser (Playwright's Chromium, or Firefox with
// BROWSER=firefox) and says, for each,
// whether it plays: picture (size, time moving) and sound (bytes of audio
// decoded). For what TestRealVideos leaves in PPV_OUT (docs/native-library.md).
//
//	node scripts/play-videos.mjs DIR [file.mp4 ...]   (default: every *.mp4/*.mov in DIR)
import { createRequire } from 'node:module'
import http from 'node:http'
import fs from 'node:fs'
import path from 'node:path'

const require = createRequire(new URL('../web/package.json', import.meta.url))
const pw = require('playwright')
const which = process.env.BROWSER || 'chromium'

const dir = process.argv[2]
if (!dir) {
  console.error('usage: node scripts/play-videos.mjs DIR [files...]')
  process.exit(2)
}
const files = process.argv.length > 3 ? process.argv.slice(3) : fs.readdirSync(dir).filter((f) => /\.(mp4|mov)$/i.test(f)).sort()

// a tiny server with byte ranges, as the app serves videos
const server = http.createServer((req, res) => {
  const name = decodeURIComponent(new URL(req.url, 'http://x').pathname.slice(1))
  if (name === '') {
    res.end('<!doctype html><title>play</title>')
    return
  }
  const file = path.join(dir, path.basename(name))
  if (!fs.existsSync(file)) {
    res.writeHead(404).end()
    return
  }
  const size = fs.statSync(file).size
  const m = /bytes=(\d*)-(\d*)/.exec(req.headers.range || '')
  const type = 'video/mp4' // what the app says of a QuickTime file too
  if (m) {
    const start = m[1] ? +m[1] : size - +m[2]
    const end = m[1] && m[2] ? Math.min(+m[2], size - 1) : size - 1
    res.writeHead(206, { 'Content-Type': type, 'Accept-Ranges': 'bytes', 'Content-Range': `bytes ${start}-${end}/${size}`, 'Content-Length': end - start + 1 })
    fs.createReadStream(file, { start, end }).pipe(res)
  } else {
    res.writeHead(200, { 'Content-Type': type, 'Accept-Ranges': 'bytes', 'Content-Length': size })
    fs.createReadStream(file).pipe(res)
  }
})
await new Promise((r) => server.listen(0, '127.0.0.1', r))
const base = `http://127.0.0.1:${server.address().port}/`

const browser = await pw[which].launch(
  which === 'firefox' ? { firefoxUserPrefs: { 'media.autoplay.default': 0, 'media.autoplay.blocking_policy': 0 } } : { args: ['--autoplay-policy=no-user-gesture-required'] },
)
const page = await browser.newPage()
await page.goto(base)
console.log(which, 'canPlayType H.264/AAC:', await page.evaluate(() => document.createElement('video').canPlayType('video/mp4; codecs="avc1.640028, mp4a.40.2"')))
let bad = 0
for (const f of files) {
  const r = await page.evaluate(async (src) => {
    const v = document.createElement('video')
    v.muted = false
    v.src = src
    document.body.appendChild(v)
    const t0 = performance.now()
    const out = await new Promise((resolve) => {
      const done = (why) => resolve(why)
      v.onerror = () => done('error ' + (v.error && v.error.code) + ' ' + (v.error && v.error.message))
      v.onplaying = () => setTimeout(() => done('ok'), 1500)
      setTimeout(() => done('timeout'), 15000)
      v.play().catch((e) => done('play() ' + e.message))
    })
    const res = {
      result: out,
      startMs: Math.round(performance.now() - t0),
      size: `${v.videoWidth}x${v.videoHeight}`,
      time: +v.currentTime.toFixed(2),
      // sound: bytes decoded (Chromium) or whether it has any it can play (Firefox)
      audio: v.webkitAudioDecodedByteCount ?? (v.mozHasAudio === undefined ? '?' : v.mozHasAudio ? 'yes' : 'no'),
      frames: v.getVideoPlaybackQuality().totalVideoFrames,
    }
    v.remove()
    return res
  }, base + encodeURIComponent(f))
  const ok = r.result === 'ok' && r.time > 0.5 && r.frames > 0
  if (!ok) bad++
  console.log(`${ok ? 'PLAYS ' : 'FAILS '} ${f}: ${r.result}, ${r.size}, at ${r.time}s after 1.5 s, started in ${r.startMs} ms, sound ${r.audio}, ${r.frames} frames`)
}
await browser.close()
server.close()
process.exit(bad ? 1 : 0)
