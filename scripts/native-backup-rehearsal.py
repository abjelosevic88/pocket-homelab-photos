#!/usr/bin/env python3
"""A backup of the Pocket library taken while photos arrive and photos are
deleted for good, restored onto a clean install, every checksum checked.

  scripts/native-backup-rehearsal.py --base http://127.0.0.1:18371 --container pp-native-a \
      --email owner@test.local --password … --load DIR --backup-dir /backup --restore-image pocket-photos:native-test \
      --restore-data HOSTDIR --backup-host HOSTDIR

The container must mount the backup folder at --backup-dir (host path --backup-host).
What it does, in order:
  1. sends half of --load through the phone inbox (WebDAV) and waits for the jobs;
  2. starts sending the other half, and deleting random photos for good, both in the background;
  3. while those run: `pocket-photos backup-begin` (catalog + secret.key, a hold opens), then
     copies LIBRARY_DIR/originals and derived the slow way (as a backup program would), then
     `pocket-photos backup-end`;
  4. stops the background work and counts what happened during the backup;
  5. restores into an empty data folder with `pocket-photos restore` (a new container, nothing shared
     with the first but the backup) and prints its SHA-1 check of every original.
"""
import argparse, base64, json, os, random, subprocess, sys, threading, time, urllib.request, http.cookiejar

ap = argparse.ArgumentParser()
ap.add_argument('--base', required=True); ap.add_argument('--container', required=True)
ap.add_argument('--email', required=True); ap.add_argument('--password', required=True)
ap.add_argument('--load', required=True); ap.add_argument('--backup-dir', default='/backup')
ap.add_argument('--backup-host', required=True); ap.add_argument('--restore-image', required=True)
ap.add_argument('--restore-data', required=True)
a = ap.parse_args()

cj = http.cookiejar.CookieJar()
op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(cj))
def api(method, path, body=None):
    r = urllib.request.Request(a.base + path, method=method, data=json.dumps(body).encode() if body is not None else None, headers={'Content-Type': 'application/json'})
    with op.open(r, timeout=120) as f:
        b = f.read()
        return json.loads(b) if b else None
api('POST', '/api/v1/auth/login', {'email': a.email, 'password': a.password})
token = api('POST', '/api/v1/tokens', {'name': 'rehearsal'})['token']
auth = 'Basic ' + base64.b64encode(f'{a.email}:{token}'.encode()).decode()

def put(path, name):
    with open(path, 'rb') as f:
        data = f.read()
    r = urllib.request.Request(a.base + '/dav/Load/' + urllib.request.quote(name), method='PUT', data=data, headers={'Authorization': auth, 'X-OC-Mtime': str(int(os.stat(path).st_mtime))})
    with urllib.request.urlopen(r, timeout=300) as f:
        return f.status

def wait_jobs():
    for _ in range(600):
        st = api('GET', '/api/v1/library/status')
        c = st['counts']
        if c['jobs'] == c['failed_jobs']:
            return st
        time.sleep(2)
    return st

def sh(*cmd, **kw):
    print('$', ' '.join(cmd), flush=True)
    return subprocess.run(cmd, check=True, text=True, capture_output=True, **kw)

files = sorted(os.listdir(a.load))
half = len(files) // 2
t0 = time.time()
for n in files[:half]:
    put(os.path.join(a.load, n), n)
st = wait_jobs()
print(f'1. seeded: {st["counts"]} in {time.time()-t0:.0f}s', flush=True)

stop = threading.Event()
stats = {'sent': 0, 'deleted': 0, 'errors': 0}
def uploader():
    for n in files[half:]:
        if stop.is_set():
            return
        try:
            put(os.path.join(a.load, n), n); stats['sent'] += 1
        except Exception as e:
            stats['errors'] += 1
        time.sleep(0.25)  # spread over the whole backup
def deleter():
    while not stop.is_set():
        try:
            items = api('POST', '/api/v1/photos/search', {'limit': 1000})['items']
            if items:
                victim = random.choice(items)['id']
                api('POST', '/api/v1/photos/assets/trash', {'ids': [victim], 'force': True}); stats['deleted'] += 1
        except Exception as e:
            stats['errors'] += 1
        time.sleep(0.3)
threads = [threading.Thread(target=uploader), threading.Thread(target=deleter)]
for t in threads:
    t.start()
time.sleep(3)

print('2. uploads and deletions running; taking the backup', flush=True)
before = dict(stats)
r = sh('docker', 'exec', a.container, 'pocket-photos', 'backup-begin', '-o', f'{a.backup_dir}/catalog.tar', '-reason', 'rehearsal')
print('  ', r.stderr.strip().replace('\n', ' | '), flush=True)
# the files, the slow way: one by one with a pause, while everything goes on
lib_backup = os.path.join(a.backup_host, 'library')
copy = subprocess.run(['docker', 'exec', a.container, 'sh', '-c',
    f'cd /data/library && find originals derived -type f | while read f; do mkdir -p "{a.backup_dir}/library/$(dirname "$f")"; cp -p "$f" "{a.backup_dir}/library/$f"; sleep 0.02; done'],
    text=True, capture_output=True)
if copy.returncode != 0:
    print('copy failed:', copy.stderr); sys.exit(1)
during = {k: stats[k] - before[k] for k in stats}
r = sh('docker', 'exec', a.container, 'pocket-photos', 'backup-end', '-reason', 'rehearsal')
print('  ', r.stderr.strip(), flush=True)
print(f'3. during the backup: {during["sent"]} photos arrived, {during["deleted"]} deleted for good, {during["errors"]} errors', flush=True)
stop.set()
for t in threads:
    t.join()
st = wait_jobs()
print(f'4. the live library now: {st["counts"]}', flush=True)

os.makedirs(a.restore_data, exist_ok=True)
r = subprocess.run(['docker', 'run', '--rm', '--user', '1000:1000', '-e', 'LIBRARY_DRIVER=native', '-e', 'TZ=UTC',
    '-v', f'{a.restore_data}:/data', '-v', f'{a.backup_host}:/backup:ro', a.restore_image,
    'restore', '-from', '/backup/catalog.tar', '-originals', '/backup/library'], text=True, capture_output=True)
print('5. restore onto an empty install:', r.stderr.strip(), flush=True)
print(r.stdout, flush=True)
sys.exit(r.returncode)
