"""Loopback-only recorder fixture. Run with Python 3.10+ and ffmpeg on PATH."""
import argparse
from bisect import bisect_right
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import math
from pathlib import Path
import socket
import struct
import tempfile
from threading import Condition, Lock
import time
from urllib.parse import parse_qs, urlsplit
from uuid import uuid4

import pictures


def iso(offset=0):
    return datetime.fromtimestamp(time.time() + offset, timezone.utc).isoformat()


def date(text):
    return datetime.fromisoformat(text.replace('Z', '+00:00'))


def review_day():
    # Aligned with the generated loop so the first frame after the gap is a key frame.
    base = int(time.time()) // 12 * 12
    end = base - 3600
    minutes = [4, 13, 19, 29, 42, 56, 85, 101, 114, 126, 138, 173, 184, 216, 290,
               349, 429, 497, 521, 566, 653, 784, 822, 1163, 1251, 1335]
    labels = ['person', 'car', 'dog', 'cat', 'person', 'car', 'person']
    events.clear()
    for i, minute in enumerate(minutes + [m + 1440 for m in minutes if m % 3]):
        for camera in cameras:
            stamp = base - minute * 60
            events.append(dict(id=str(len(events)), camera_id=camera['id'], label=labels[i % len(labels)],
                               started_at=datetime.fromtimestamp(stamp, timezone.utc).isoformat(),
                               ended_at=datetime.fromtimestamp(stamp + 7, timezone.utc).isoformat(),
                               has_recording=True, starred=i == 1, reviewed=i > 2, zones=['Path']))
    return end - 1200, end


def pack_record(kind, flags, ts_us, payload):
    return struct.pack('>BBHIq', kind, flags, 0, len(payload), ts_us) + payload


class RateLimiter:
    """Shared token bucket simulating a phone network's downlink rate limit."""

    def __init__(self, mbps):
        self.rate = mbps * 1_000_000.0 / 8.0 if mbps > 0 else 0.0
        self.burst = max(32768.0, self.rate * 0.08) if self.rate > 0 else 0.0
        self.tokens = self.burst
        self.updated = time.monotonic()
        self.lock = Lock()

    def consume(self, count):
        if self.rate <= 0 or count <= 0:
            return
        while True:
            with self.lock:
                now = time.monotonic()
                self.tokens = min(self.burst, self.tokens + (now - self.updated) * self.rate)
                self.updated = now
                if self.tokens >= count:
                    self.tokens -= count
                    return
                wait = (count - self.tokens) / self.rate
            time.sleep(min(wait, 0.05))


class TrackLoop:
    """Pre-parsed 12-second video + audio loop for instant zero-subprocess serving."""

    def __init__(self, path):
        tracks = pictures.parse_mp4(path)
        self.video_config, self.duration_us, self.video = tracks['vide']
        self.video_offsets = [s[0] for s in self.video]
        self.keyframes = [i for i, s in enumerate(self.video) if s[1]] or [0]
        if 'soun' in tracks:
            self.audio_config, self.audio_duration_us, self.audio = tracks['soun']
            self.audio_offsets = [s[0] for s in self.audio]
        else:
            self.audio_config, self.audio_duration_us, self.audio = None, 0, []
            self.audio_offsets = []

    def keyframe_at_or_before(self, loop_us):
        chosen = self.keyframes[0]
        for idx in self.keyframes:
            if self.video[idx][0] <= loop_us:
                chosen = idx
            else:
                break
        return chosen


names = ['Porch', 'Garden', 'Drive', 'Gate', 'Orchard']
cameras = [
    dict(id=str(i), name=name, enabled=True, audio=True,
         main=dict(url='rtsp://camera.example.com/main'),
         sub=dict(url='rtsp://camera.example.com/sub'),
         status=dict(state='online' if i != 4 else 'offline', recording=i != 4, width=640, height=360),
         can=dict(audio=True),
         zones=[dict(name='Path', area=[[.2, .9], [.4, .7], [.6, .7], [.8, .9]])],
         motion=dict(enabled=True, sensitivity=55, masks=[]))
    for i, name in enumerate(names)]
event_labels = ['person', 'cat', 'car', 'motion', 'dog', 'bird', 'bicycle', 'horse', 'sheep', 'cow', 'bear', 'fox']
events = [dict(id=str(i), camera_id=str(i % 4), label=label,
               started_at=iso(-60 - i * 93), ended_at=iso(-52 - i * 93),
               has_recording=i != 3, starred=i == 1, reviewed=i > 2, zones=['Path'])
          for i, label in enumerate(event_labels)]
users = [dict(id=role, username=role, role=role, camera_ids=None) for role in ('admin', 'operator', 'viewer')]
preferences = {}
state = {
    'users': users, 'cameras': cameras, 'events': events, 'exports': [],
    'tokens': [dict(id='admin', name='Phone', role='admin', user_id='admin', agent=False,
                    created_at=iso(-86400), last_used_at=iso(-45)),
               dict(id='agent', name='Automation', role='operator', user_id='admin', agent=True,
                    created_at=iso(-7200), last_used_at=iso(-420))],
    'detectors': [dict(id='1', kind='coral_usb', name='Coral USB', state='active'),
                  dict(id='2', kind='cpu', name='CPU', state='ready')],
    'detection': dict(order=['coral_usb', 'cpu'], model='Example'),
    'profiles': [dict(id=str(i), name=name, active=i == 0) for i, name in enumerate(['Home', 'Away', 'Night'])],
    'alert-rules': [dict(id='0', name='Garden activity', enabled=True, labels=['cat', 'dog'],
                         actions=[dict(kind='push', picture=True)])],
    'settings': dict(home=None, name='Cedar', timezone='UTC', storage=dict(keep_free_percent=5),
                     display=dict(mode='off'),
                     updates=dict(mode='automatic', from_hour=3, to_hour=5),
                     remote=dict(enabled=False, address='', stun=''), email=None, mqtt=None),
    'system': dict(name='Cedar', version='0.1.0', cpu_percent=12, memory_percent=24, temperature=42,
                   days_of_recording=18.5, disks=[dict(path='/video', total_gb=4000, used_gb=2140)]),
    'update': dict(version='0.1.0', newest='0.1.1', notes='Example release', state='idle', can_roll_back=True),
    'changes': [dict(id='0', by='Automation', by_agent=True, operation='updateCamera', target_id='0',
                     at=iso(-840), can_undo=True), dict(id='1', by='admin', by_agent=False,
                     operation='createUser', target_id='viewer', at=iso(-2500), can_undo=False)]
}
condition = Condition()
revision = 0
invites = {'DEMO': 'admin'}
started = time.monotonic()


def changed():
    global revision
    with condition:
        revision += 1
        condition.notify_all()


def item(collection, key):
    return next(obj for obj in state[collection] if obj['id'] == key)


def load_loops(media_dir):
    loops = {}
    for idx in range(5):
        key = str(idx)
        folder = media_dir / key
        strips = [(folder / f'strip{n}.jpg').read_bytes() for n in range(6)]
        loops[key] = {
            'sub': TrackLoop(folder / 'sub.mp4'),
            'main': TrackLoop(folder / 'main.mp4'),
            'strips': strips,
        }
    return loops


class Handler(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def setup(self):
        super().setup()
        try:
            self.connection.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        except OSError:
            pass

    # Keep credentials and signed URLs out of logs.
    def log_message(self, *_):
        pass

    def write_throttled(self, data):
        limiter = self.server.limiter
        if limiter.rate <= 0:
            self.wfile.write(data)
            return
        step = 16384
        view = memoryview(data)
        for off in range(0, len(view), step):
            piece = view[off:off + step]
            limiter.consume(len(piece))
            self.wfile.write(piece)
            self.wfile.flush()

    def send_chunk(self, data):
        if not data:
            return
        header = f'{len(data):x}\r\n'.encode('ascii')
        self.write_throttled(header + data + b'\r\n')
        self.wfile.flush()

    def end_chunks(self):
        self.wfile.write(b'0\r\n\r\n')
        self.wfile.flush()

    def reply(self, body=None, status=200, mime='application/json', box=None):
        data = body if isinstance(body, bytes) else json.dumps(body).encode() if body is not None else b''
        self.send_response(status)
        self.send_header('Content-Type', mime)
        self.send_header('Content-Length', str(len(data)))
        self.send_header('Cache-Control', 'no-store')
        if box:
            self.send_header('Jiris-Box', box)
        self.end_headers()
        if data:
            self.write_throttled(data)
            self.wfile.flush()

    def thumbnail(self, event_id):
        event = item('events', event_id)
        folder = self.folder(event['camera_id'])
        name, box = 'still.jpg', None
        if event['label'] in pictures.SUBJECTS:
            name = event['label'] + '.jpg'
            x, y, w, h = pictures.SUBJECTS[event['label']]
            box = f'{x / pictures.WIDTH},{y / pictures.HEIGHT},{w / pictures.WIDTH},{h / pictures.HEIGHT}'
        return self.reply((folder / name).read_bytes(), mime='image/jpeg', box=box)

    def fail(self, code='not_found', status=404):
        self.reply(dict(code=code, message=code), status)

    def stream(self):
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.send_header('Transfer-Encoding', 'chunked')
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()
        current = revision
        while True:
            with condition:
                condition.wait_for(lambda: current != revision, timeout=5)
            message = b': ping\n\n' if current == revision else b'event: settings.changed\ndata: {}\n\n'
            current = revision
            self.send_chunk(message)

    def media_key(self, camera_id):
        return camera_id if camera_id in ('0', '1', '2', '3', '4') else str(int(camera_id) % 4) if camera_id.isdigit() else '0'

    def live_stream(self, camera_id, query):
        cam = item('cameras', camera_id)
        if cam['status']['state'] != 'online':
            return self.fail('camera_offline', 503)
        which = 'sub' if query.get('stream', ['main'])[0] == 'sub' else 'main'
        want_audio = query.get('audio', ['false'])[0].lower() == 'true'
        if which == 'main':
            with self.server.count_lock:
                counts = self.server.main_requests
                counts[camera_id] = counts.get(camera_id, 0) + 1
        loop = self.server.loops[self.media_key(camera_id)][which]

        self.send_response(200)
        self.send_header('Content-Type', 'application/x-jiris-stream')
        self.send_header('Transfer-Encoding', 'chunked')
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()

        dur = loop.duration_us
        now_us = int(time.time() * 1_000_000)
        cycle_base = (now_us // dur) * dur
        loop_pos = now_us - cycle_base
        kf_idx = loop.keyframe_at_or_before(loop_pos)
        cur_idx = max(kf_idx, bisect_right(loop.video_offsets, loop_pos) - 1)

        burst = bytearray()
        kf_ts = cycle_base + loop.video[kf_idx][0]
        burst += pack_record(1, 0, kf_ts, loop.video_config)
        if want_audio and loop.audio_config:
            burst += pack_record(3, 0, kf_ts, loop.audio_config)
        for i in range(kf_idx, cur_idx + 1):
            off_us, is_key, payload = loop.video[i]
            burst += pack_record(2, 1 if is_key else 0, cycle_base + off_us, payload)
        self.send_chunk(bytes(burst))

        # Continue live at real-time cadence.
        v_idx = cur_idx + 1
        v_base = cycle_base
        if v_idx >= len(loop.video):
            v_idx = 0
            v_base += dur

        a_idx = 0
        a_base = cycle_base
        if want_audio and loop.audio:
            last_v_off = loop.video[cur_idx][0]
            a_idx = bisect_right(loop.audio_offsets, last_v_off)
            if a_idx >= len(loop.audio):
                a_idx = 0
                a_base += dur

        while True:
            off_us, is_key, payload = loop.video[v_idx]
            frame_ts = v_base + off_us
            wait_s = (frame_ts - int(time.time() * 1_000_000)) / 1_000_000.0
            if wait_s > 0:
                time.sleep(wait_s)
            out = bytearray()
            out += pack_record(2, 1 if is_key else 0, frame_ts, payload)
            if want_audio and loop.audio:
                while True:
                    a_off, _, a_payload = loop.audio[a_idx]
                    a_ts = a_base + a_off
                    if a_ts > frame_ts + 40_000:
                        break
                    out += pack_record(4, 0, a_ts, a_payload)
                    a_idx += 1
                    if a_idx >= len(loop.audio):
                        a_idx = 0
                        a_base += dur
            self.send_chunk(bytes(out))
            v_idx += 1
            if v_idx >= len(loop.video):
                v_idx = 0
                v_base += dur

    def recording_stream(self, camera_id, query):
        _ = item('cameras', camera_id)
        from_us = int(date(query['from'][0]).timestamp() * 1_000_000)
        still = query.get('still', ['false'])[0].lower() == 'true'
        speed = max(1.0, min(16.0, float(query.get('speed', ['1'])[0])))
        want_audio = (not still) and speed <= 1.0 and query.get('audio', ['false'])[0].lower() == 'true'
        loop = self.server.loops[self.media_key(camera_id)]['main']

        now_us = int(time.time() * 1_000_000)
        rec_start = now_us - self.server.retention * 1_000_000
        if from_us > now_us:
            return self.fail('no_recording', 404)
        jumped = False
        effective_from = from_us
        gap_start, gap_end = (s * 1_000_000 for s in self.server.gap)
        if gap_start <= effective_from < gap_end:
            effective_from = gap_end
            jumped = True
        if effective_from < rec_start:
            effective_from = rec_start
            jumped = True

        dur = loop.duration_us
        cycle_base = (effective_from // dur) * dur
        loop_pos = effective_from - cycle_base
        kf_idx = loop.keyframe_at_or_before(loop_pos)
        kf_off, _, kf_payload = loop.video[kf_idx]
        kf_ts = cycle_base + kf_off

        if still:
            body = pack_record(1, 0, kf_ts, loop.video_config) + pack_record(2, 1 | (2 if jumped else 0), kf_ts, kf_payload)
            return self.reply(body, mime='application/x-jiris-stream')

        self.send_response(200)
        self.send_header('Content-Type', 'application/x-jiris-stream')
        self.send_header('Transfer-Encoding', 'chunked')
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()

        pending_head = bytearray(pack_record(1, 0, kf_ts, loop.video_config))
        if want_audio and loop.audio_config:
            pending_head += pack_record(3, 0, kf_ts, loop.audio_config)

        v_idx = kf_idx
        v_base = cycle_base
        a_idx = bisect_right(loop.audio_offsets, max(0, effective_from - cycle_base)) if (want_audio and loop.audio) else 0
        a_base = cycle_base
        if want_audio and loop.audio and a_idx >= len(loop.audio):
            a_idx = 0
            a_base += dur

        play_wall_start = time.monotonic()
        lead_us = 3_000_000
        first = True
        key_only = speed > 4.0

        while True:
            off_us, is_key, payload = loop.video[v_idx]
            frame_ts = v_base + off_us
            if frame_ts > now_us:
                break
            if gap_start <= frame_ts < gap_end:
                v_base, v_idx = gap_end, 0
                a_base, a_idx = gap_end, 0
                effective_from += gap_end - gap_start
                jumped = first = True
                continue
            if not key_only or is_key:
                ahead_us = frame_ts - effective_from
                if ahead_us > lead_us:
                    target_elapsed = ((ahead_us - lead_us) / 1_000_000.0) / speed
                    sleep_s = target_elapsed - (time.monotonic() - play_wall_start)
                    if sleep_s > 0:
                        time.sleep(sleep_s)
                flags = (1 if is_key else 0) | (2 if (first and jumped) else 0)
                first = False
                out = pending_head if pending_head else bytearray()
                pending_head = None
                out += pack_record(2, flags, frame_ts, payload)
                if want_audio and loop.audio and frame_ts >= effective_from:
                    while True:
                        a_off, _, a_payload = loop.audio[a_idx]
                        a_ts = a_base + a_off
                        if a_ts > frame_ts + 40_000 or a_ts > now_us:
                            break
                        if a_ts >= effective_from:
                            out += pack_record(4, 0, a_ts, a_payload)
                        a_idx += 1
                        if a_idx >= len(loop.audio):
                            a_idx = 0
                            a_base += dur
                self.send_chunk(bytes(out))
            v_idx += 1
            if v_idx >= len(loop.video):
                v_idx = 0
                v_base += dur

        self.send_chunk(pack_record(5, 0, now_us, b''))
        self.end_chunks()

    def recording_strip(self, camera_id, query):
        _ = item('cameras', camera_id)
        from_sec = int(date(query['from'][0]).timestamp())
        to_sec = int(date(query['to'][0]).timestamp())
        every = max(2, min(3600, int(query.get('every', ['60'])[0])))
        now_sec = int(time.time())
        rec_start = now_sec - self.server.retention
        gap_start, gap_end = self.server.gap
        strips = self.server.loops[self.media_key(camera_id)]['strips']

        out = bytearray()
        step = (from_sec // every) * every
        count = 0
        while step < to_sec and count < 2000:
            win_start = max(step, from_sec, rec_start)
            win_end = min(step + every, to_sec, now_sec)
            if win_start < win_end:
                pic_t = win_start if win_start % 2 == 0 else win_start + 1
                if pic_t < win_end and not gap_start <= pic_t < gap_end:
                    jpeg = strips[(pic_t // 2) % len(strips)]
                    out += pack_record(6, 0, pic_t * 1_000_000, jpeg)
                    count += 1
            step += every
        return self.reply(bytes(out), mime='application/x-jiris-stream')

    def playlist(self, live, query):
        if live:
            begin = int((time.monotonic() - started) / 2)
            count = 6
        else:
            begin = 0
            count = max(1, math.ceil((date(query['to'][0]) - date(query['from'][0])).total_seconds() / 2))
        lines = ['#EXTM3U', '#EXT-X-VERSION:7', '#EXT-X-MAP:URI="init.mp4?access_token=watch"', '#EXT-X-TARGETDURATION:2',
                 f'#EXT-X-MEDIA-SEQUENCE:{begin}', f'#EXT-X-DISCONTINUITY-SEQUENCE:{begin // 6}']
        for n in range(begin, begin + count):
            if n != begin and n % 6 == 0:
                lines.append('#EXT-X-DISCONTINUITY')
            lines += ['#EXTINF:2.000000,', f'video{n % 6}.m4s?access_token=watch&n={n}']
        if not live:
            lines.append('#EXT-X-ENDLIST')
        self.reply(('\n'.join(lines) + '\n').encode(), mime='application/vnd.apple.mpegurl')

    def dispatch(self):
        if self.server.delay_s > 0:
            time.sleep(self.server.delay_s)
        url = urlsplit(self.path)
        path = url.path.removeprefix('/api/v1/').strip('/')
        parts = path.split('/')
        kind = parts[0]
        query = parse_qs(url.query)
        length = int(self.headers.get('Content-Length', '0'))
        body = json.loads(self.rfile.read(length)) if length and self.headers.get_content_type() == 'application/json' else {}
        method = self.command
        if path == 'mock/legacy':
            self.server.legacy = method == 'PUT'
            return self.reply(status=204)
        if path == 'mock/activity':
            with self.server.count_lock:
                counts = self.server.activity.copy()
            return self.reply(counts)
        if path == 'mock/main-requests':
            with self.server.count_lock:
                return self.reply(self.server.main_requests.copy())
        if path == 'health':
            return self.reply(dict(ok=True, version='0.1.0'))
        if path == 'login':
            role = body.get('username')
            if role == 'limited':
                return self.fail('too_many_tries', 429)
            if role not in ['viewer', 'operator', 'admin'] or body.get('password') != 'demo':
                return self.fail('invalid_credentials', 401)
            return self.reply(dict(id=role, token=role, role=role))
        if path == 'pair':
            role = invites.pop(body.get('code'), None)
            if role is None:
                return self.fail('invalid_code', 401)
            return self.reply(dict(id=role, token=role, role=role))
        if method == 'GET' and kind == 'cameras' and len(parts) == 4 and parts[2] in ['live', 'recording']:
            if parts[3] in ['index.m3u8', 'init.mp4'] or parts[3] in [f'video{i}.m4s' for i in range(6)]:
                if query.get('access_token') != ['watch']:
                    return self.fail('unauthorized', 401)
                if parts[3] == 'index.m3u8':
                    return self.playlist(parts[2] == 'live', query)
                return self.reply((self.folder(parts[1]) / parts[3]).read_bytes(), mime='video/mp4')
        if method == 'GET' and kind == 'events' and len(parts) == 3 and parts[2] == 'thumbnail' and query.get('access_token') == ['watch']:
            return self.thumbnail(parts[1])
        role = self.headers.get('Authorization', '').removeprefix('Bearer ')
        if role not in ['admin', 'operator', 'viewer']:
            return self.fail('unauthorized', 401)
        if role != 'admin' and kind in ['settings', 'system', 'update', 'users', 'tokens', 'changes', 'detectors', 'detection', 'alert-rules']:
            return self.fail('forbidden', 403)
        if role == 'viewer' and (path.endswith('/activate') or (method == 'DELETE' and kind == 'events')):
            return self.fail('forbidden', 403)
        if method == 'GET' and kind == 'cameras' and len(parts) == 4:
            if parts[2] in ('live', 'recording') and parts[3] == 'stream':
                with self.server.count_lock:
                    self.server.activity['streams'] += 1
                try:
                    serve = self.live_stream if parts[2] == 'live' else self.recording_stream
                    return serve(parts[1], query)
                finally:
                    with self.server.count_lock:
                        self.server.activity['streams'] -= 1
            if parts[2] == 'recording' and parts[3] == 'strip':
                return self.recording_strip(parts[1], query)
        if path == 'me':
            return self.reply(item('users', role))
        if path in ('me/notifications', 'me/presence') or path.startswith('me/mutes/'):
            if getattr(self.server, 'legacy', False):
                return self.fail()
            prefs = preferences.setdefault(role, dict(quiet_when_home=False, night=None, mutes=[],
                                                      phone_state='unknown', somebody_home=None))
            if path == 'me/notifications':
                if method == 'PATCH':
                    prefs.update({k: v for k, v in body.items() if k in ('night', 'quiet_when_home')})
                prefs['mutes'] = [m for m in prefs['mutes'] if date(m['until']).timestamp() > time.time()]
                return self.reply(dict(prefs, home=state['settings']['home']))
            if path == 'me/presence':
                prefs['phone_state'] = body['state'] if method == 'PUT' else 'unknown'
                prefs['somebody_home'] = {'home': True, 'away': False}.get(prefs['phone_state'])
                if method == 'DELETE':
                    return self.reply(status=204)
                return self.reply(dict(state=body['state'], at=body['at'], seen_at=iso()))
            camera = parts[2]
            if not any(c['id'] == camera for c in cameras):
                return self.fail()
            prefs['mutes'] = [m for m in prefs['mutes'] if m['camera_id'] != camera]
            if method == 'DELETE':
                return self.reply(status=204)
            mute = dict(camera_id=camera, until=iso(body['minutes'] * 60))
            prefs['mutes'].append(mute)
            return self.reply(mute)
        if path == 'media-token':
            return self.reply(dict(token='watch', expires_at=iso(43200)))
        if path in ['logout', 'me/password', 'me/push']:
            return self.reply(status=204)
        if path == 'stream':
            return self.stream()
        if path == 'pairing-codes':
            code = uuid4().hex
            invites[code] = item('users', body['user_id'])['role']
            return self.reply(dict(code=code, link=f'jiris://pair?host=localhost&code={code}', expires_at=iso(604800)), 201)
        if path.endswith('/whep'):
            return self.fail('use_hls', 406)
        if kind == 'events' and path.endswith('/thumbnail'):
            with self.server.count_lock:
                self.server.activity['pictures'] += 1
                if parts[1] in ('0', '1', '2'):
                    self.server.activity['firstThree'] += 1
            return self.thumbnail(parts[1])
        if kind == 'cameras' and path.endswith('/snapshot'):
            camera = parts[1]
            return self.reply((self.folder(camera) / 'still.jpg').read_bytes(), mime='image/jpeg')
        if path == 'timeline':
            start, end = query['from'][0], query['to'][0]
            recorded = [{'from': start, 'to': end}]
            if self.server.gap != (0, 0):
                low = max(date(start).timestamp(), time.time() - self.server.retention)
                high = min(date(end).timestamp(), time.time())
                gap_start, gap_end = self.server.gap
                recorded = [{'from': datetime.fromtimestamp(a, timezone.utc).isoformat(),
                             'to': datetime.fromtimestamp(b, timezone.utc).isoformat()}
                            for a, b in [(low, min(high, gap_start)), (max(low, gap_end), high)] if a < b]
            return self.reply([dict(camera_id=c, recorded=recorded, events=[
                {'id': e['id'], 'label': e['label'], 'from': e['started_at'], 'to': e['ended_at']}
                for e in events if e['camera_id'] == c and date(start) <= date(e['started_at']) <= date(end)])
                for c in query['camera']])
        if path == 'events':
            with self.server.count_lock:
                self.server.activity['pages'] += 1
            rows = events
            for key, field in [('camera', 'camera_id'), ('label', 'label'), ('starred', 'starred'), ('reviewed', 'reviewed')]:
                if key in query:
                    rows = [e for e in rows if str(e[field]).lower() in query[key]]
            if 'zone' in query:
                rows = [e for e in rows if query['zone'][0] in e['zones']]
            return self.reply(dict(events=rows))
        if path.endswith('/file'):
            return self.reply((self.folder(item('exports', parts[1])['camera_id']) / 'clip.mp4').read_bytes(), mime='video/mp4')
        if path == 'cameras/discover':
            return self.reply([dict(address='camera.example.com', model='Sample 6', maker='Example')])
        if path == 'cameras/probe':
            return self.reply(dict(model='Sample 6', streams=[dict(url='rtsp://camera.example.com/main', suggested='main')]))
        if path == 'cameras/order':
            cameras.sort(key=lambda camera: body.index(camera['id']))
            changed()
            return self.reply(status=204)
        if path.endswith('/activate'):
            for profile in state['profiles']:
                profile['active'] = profile['id'] == parts[1]
            changed()
            return self.reply(status=204)
        if path.endswith('/test'):
            return self.reply([dict(action=a['kind'], ok=True) for a in item(kind, parts[1])['actions']])
        if path == 'changes':
            return self.reply(dict(changes=state['changes']))
        if path.endswith('/undo'):
            item(kind, parts[1])['can_undo'] = False
            changed()
            return self.reply(status=204)
        if path == 'update' and method == 'POST':
            if body['action'] != 'check':
                state[kind]['version'] = '0.1.1' if body['action'] == 'install' else '0.1.0'
            changed()
            return self.reply(status=202)
        if method == 'GET' and kind in state:
            if kind == 'settings' and getattr(self.server, 'legacy', False):
                return self.reply({k: v for k, v in state[kind].items() if k != 'display'})
            return self.reply(state[kind] if len(parts) == 1 else item(kind, parts[1]))
        if method == 'POST' and kind == 'users' and path.endswith('/sign-out'):
            user = item('users', parts[1])
            state['tokens'] = [t for t in state['tokens'] if t['user_id'] != user['id'] or t['id'] == role]
            state['changes'].insert(0, dict(id=uuid4().hex, by=role, by_agent=False, operation='signOutUser',
                                            target_id=user['id'], at=iso(0), can_undo=False))
            changed()
            return self.reply(status=204)
        if method == 'POST' and kind in state:
            if kind == 'tokens':
                if not body.get('password'):
                    return self.fail('password_needed', 422)
                if body['password'] != 'demo':
                    return self.fail('wrong_login', 401)
                body.update(user_id=role, agent=True, created_at=iso(0))
            body['id'] = uuid4().hex
            if kind == 'cameras':
                body['status'] = dict(state='online')
            if kind == 'exports':
                body.update(state='ready', user_id=role, timelapse=1, created_at=iso(0))
            body.pop('password', None)
            state[kind].append(body)
            changed()
            if kind == 'tokens':
                return self.reply(dict(id=body['id'], token=uuid4().hex), 201)
            return self.reply(body, 202 if kind == 'exports' else 201)
        if method == 'PATCH':
            target = state[kind] if len(parts) == 1 else item(kind, parts[1])
            body.pop('password', None)
            if kind == 'settings':
                for section in ('email', 'mqtt', 'remote'):
                    if body.get(section):
                        body[section].pop('password', None)
                        body[section].pop('tunnel_token', None)
            target.update(body)
            changed()
            return self.reply(target)
        if method == 'DELETE':
            state[kind].remove(item(kind, parts[1]))
            changed()
            return self.reply(status=204)
        self.fail()

    def folder(self, camera):
        return self.server.media / self.media_key(camera)

    def handle_one_request(self):
        try:
            super().handle_one_request()
        except (BrokenPipeError, ConnectionResetError, OSError):
            self.close_connection = True

    def do_GET(self):
        try:
            self.dispatch()
        except (BrokenPipeError, ConnectionResetError, OSError):
            pass
        except (KeyError, StopIteration, IndexError, ValueError):
            self.fail()

    do_POST = do_PATCH = do_PUT = do_DELETE = do_GET


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--timeline', action='store_true', help='Three cameras, two days, 26 events per day and a gap')
    parser.add_argument('--media', type=Path)
    parser.add_argument('--tiles', type=int, default=5)
    parser.add_argument('--port', type=int, default=8799)
    parser.add_argument('--delay', type=float, default=0.0, help='Added per-request latency in ms (e.g. 60)')
    parser.add_argument('--rate', type=float, default=0.0, help='Downlink limit in Mbit/s (e.g. 8)')
    args = parser.parse_args()
    if args.timeline:
        args.tiles = 3
    del cameras[args.tiles:]
    for index in range(len(cameras), args.tiles):
        camera = dict(cameras[index % 4], id=str(index), name=f'View {index+1}')
        cameras.append(camera)
    with tempfile.TemporaryDirectory() as temp:
        server = ThreadingHTTPServer(('localhost', args.port), Handler)
        server.count_lock = Lock()
        server.main_requests = {}
        server.activity = dict(streams=0, pictures=0, firstThree=0, pages=0)
        server.gap = review_day() if args.timeline else (0, 0)
        server.retention = 172_800 if args.timeline else 86_400
        server.media = args.media or Path(temp)
        server.media.mkdir(exist_ok=True, parents=True)
        server.delay_s = max(0.0, args.delay / 1000.0)
        server.limiter = RateLimiter(args.rate)
        pictures.build(server.media)
        server.loops = load_loops(server.media)
        print(f'Mock ready on localhost:{args.port}', flush=True)
        server.serve_forever()
