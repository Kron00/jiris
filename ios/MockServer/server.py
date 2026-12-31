"""Loopback-only recorder fixture. Run with Python 3.10+ and ffmpeg on PATH."""
import argparse
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import math
from pathlib import Path
import tempfile
from threading import Condition
import time
from urllib.parse import parse_qs, urlsplit
from uuid import uuid4

import pictures


def iso(offset=0):
    return datetime.fromtimestamp(time.time() + offset, timezone.utc).isoformat()


def date(text):
    return datetime.fromisoformat(text.replace('Z', '+00:00'))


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
               has_recording=True, starred=i == 1, reviewed=i > 2, zones=['Path'])
          for i, label in enumerate(event_labels)]
users = [dict(id=role, username=role, role=role, camera_ids=None) for role in ('admin', 'operator', 'viewer')]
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
    'settings': dict(name='Cedar', timezone='UTC', storage=dict(keep_free_percent=5),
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


class Handler(BaseHTTPRequestHandler):
    # Keep credentials and signed URLs out of logs.
    def log_message(self, *_):
        pass

    def reply(self, body=None, status=200, mime='application/json', box=None):
        data = body if isinstance(body, bytes) else json.dumps(body).encode() if body is not None else b''
        self.send_response(status)
        self.send_header('Content-Type', mime)
        self.send_header('Content-Length', str(len(data)))
        self.send_header('Cache-Control', 'no-store')
        if box:
            self.send_header('Jiris-Box', box)
        self.end_headers()
        self.wfile.write(data)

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
        self.end_headers()
        current = revision
        while True:
            with condition:
                condition.wait_for(lambda: current != revision, timeout=5)
            message = b': ping\n\n' if current == revision else b'event: settings.changed\ndata: {}\n\n'
            current = revision
            self.wfile.write(message)
            self.wfile.flush()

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
        url = urlsplit(self.path)
        path = url.path.removeprefix('/api/v1/').strip('/')
        parts = path.split('/')
        kind = parts[0]
        query = parse_qs(url.query)
        length = int(self.headers.get('Content-Length', '0'))
        body = json.loads(self.rfile.read(length)) if length and self.headers.get_content_type() == 'application/json' else {}
        method = self.command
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
            if query.get('access_token') != ['watch']:
                return self.fail('unauthorized', 401)
            if parts[3] == 'index.m3u8':
                return self.playlist(parts[2] == 'live', query)
            if parts[3] == 'init.mp4' or parts[3] in [f'video{i}.m4s' for i in range(6)]:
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
        if path == 'me':
            return self.reply(item('users', role))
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
            return self.thumbnail(parts[1])
        if kind == 'cameras' and path.endswith('/snapshot'):
            camera = parts[1]
            return self.reply((self.folder(camera) / 'still.jpg').read_bytes(), mime='image/jpeg')
        if path == 'timeline':
            start, end = query['from'][0], query['to'][0]
            return self.reply([dict(camera_id=c, recorded=[{'from': start, 'to': end}], events=[
                {'id': e['id'], 'label': e['label'], 'from': e['started_at'], 'to': e['ended_at']}
                for e in events if e['camera_id'] == c and date(start) <= date(e['started_at']) <= date(end)])
                for c in query['camera']])
        if path == 'events':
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
        return self.server.media / (camera if camera in ('0', '1', '2', '3', '4') else '0')

    def do_GET(self):
        try:
            self.dispatch()
        except (BrokenPipeError, ConnectionResetError):
            pass
        except (KeyError, StopIteration, IndexError, ValueError):
            self.fail()

    do_POST = do_PATCH = do_PUT = do_DELETE = do_GET


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--media', type=Path)
    parser.add_argument('--tiles', type=int, default=5)
    args = parser.parse_args()
    del cameras[args.tiles:]
    for index in range(len(cameras), args.tiles):
        camera = dict(cameras[index % 4], id=str(index), name=f'View {index+1}')
        cameras.append(camera)
    with tempfile.TemporaryDirectory() as temp:
        server = ThreadingHTTPServer(('localhost', 8799), Handler)
        server.media = args.media or Path(temp)
        server.media.mkdir(exist_ok=True, parents=True)
        pictures.build(server.media)
        print('Mock ready on localhost:8799', flush=True)
        server.serve_forever()
