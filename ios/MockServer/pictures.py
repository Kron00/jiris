"""Small invented landscapes. No camera input, network or image dependencies."""
import math
from pathlib import Path
import random
import struct
import subprocess

WIDTH, HEIGHT = 640, 360


# The fixtures draw a single subject only in the corresponding event JPEG.
# Coordinates are pixel edges of the subject in that particular image.
SUBJECTS = {'person': (388, 135, 82, 186), 'car': (129, 175, 265, 120),
            'dog': (246, 203, 155, 100), 'cat': (246, 203, 155, 100)}


def picture(index, subject=None):
    rng = random.Random(index)
    pixels = bytearray(WIDTH * HEIGHT * 3)

    def stripe(x, y, length, color):
        if not 0 <= y < HEIGHT:
            return
        start, stop = max(0, int(x)), min(WIDTH, int(x + length))
        if stop > start:
            offset = (WIDTH * y + start) * 3
            pixels[offset:offset + 3 * (stop - start)] = bytes(color) * (stop - start)

    def block(x, y, w, h, color):
        for row in range(y, y + h):
            stripe(x, row, w, color)

    def peak(x, y, w, h, color):
        for row in range(h):
            radius = row * w / h
            stripe(x - radius, y + row, radius * 2, color)

    sky = [(27, 55, 89), (53, 77, 104), (38, 90, 102), (34, 46, 78), (25, 76, 95)][index]
    horizon = [(255, 170, 111), (239, 195, 148), (243, 224, 168), (215, 139, 131), (246, 185, 122)][index]
    for y in range(HEIGHT):
        fraction = min(1, y / 237)
        stripe(0, y, WIDTH, [int(a + (b - a) * fraction) for a, b in zip(sky, horizon)])
    sun = rng.randrange(130, 520)
    for y in range(-24, 25):
        r = math.sqrt(24**2 - y**2)
        stripe(sun - r, y + 104, 2*r, (255, 246, 200))
    for i, shade in enumerate([(95, 111, 128), (62, 87, 108), (28, 61, 76)]):
        for x in range(-80, 780, 90):
            y = rng.randrange(90, 160) + 35 * i
            peak(x, y, rng.randrange(190, 310), 330 - y, shade)
    block(0, 250, WIDTH, 110, (48, 81, 79))
    for y in range(110):
        stripe(260 - y * 0.8, 250 + y, 60 + 1.65*y, (125, 132, 119))
    x = [183, 337, 246, 116, 305][index]
    block(x, 174, 158, 84, (114, 76, 62))
    peak(x + 79, 119, 96, 62, (31, 44, 53))
    for ox in (19, 106):
        block(x + ox, 197, 31, 31, (251, 197, 108))
        block(x + ox + 14, 197, 3, 31, (58, 52, 49))
        block(x + ox, 210, 31, 3, (58, 52, 49))
    block(x + 65, 199, 26, 59, (55, 49, 46))
    for _ in range(23):
        cx = rng.choice([rng.randrange(0, 150), rng.randrange(490, 640)])
        h = rng.randrange(60, 246)
        bottom = rng.randrange(260, 350)
        block(cx - 4, bottom - 52, 8, 52, (29, 40, 44))
        shade = rng.choice([(17, 48, 51), (31, 68, 62), (13, 41, 52)])
        for i in range(3):
            peak(cx, bottom - h + i*h//5, h//6 + 5*i, h//2, shade)
    def ellipse(x, y, rx, ry, color):
        for row in range(-ry, ry + 1):
            half = rx * math.sqrt(1 - (row/ry)**2)
            stripe(x - half, y + row, 2*half, color)

    if subject == 'person':
        boots, denim, jacket = (17, 26, 38), (40, 58, 92), (249, 193, 68)
        ellipse(428, 319, 50, 5, (23, 49, 52))
        block(405, 241, 19, 69, denim)
        block(433, 241, 19, 69, denim)
        block(398, 308, 26, 10, boots)
        block(433, 308, 25, 10, boots)
        ellipse(428, 198, 31, 20, jacket)
        block(399, 196, 59, 54, jacket)
        block(392, 196, 11, 49, (215, 141, 40))
        block(454, 196, 11, 49, (215, 141, 40))
        ellipse(397, 247, 6, 7, boots)
        ellipse(459, 247, 6, 7, boots)
        block(426, 188, 3, 62, (147, 91, 39))
        ellipse(428, 164, 17, 21, (169, 103, 70))
        ellipse(428, 155, 19, 17, boots)
        block(406, 154, 44, 8, (43, 58, 79))
        block(408, 180, 40, 11, (34, 53, 76))
    elif subject == 'car':
        blue, ink = (113, 179, 216), (19, 34, 46)
        ellipse(261, 286, 137, 10, (25, 46, 49))
        for row in range(53):
            stripe(204 - row*.78, 178 + row, 103 + row*1.9, blue)
            if row > 6:
                stripe(210 - row*.78, 178 + row, 91 + row*1.9, ink)
        block(247, 181, 7, 51, blue)
        block(134, 227, 254, 44, blue)
        block(134, 263, 254, 12, ink)
        block(134, 236, 21, 12, (229, 82, 54))
        block(363, 236, 25, 12, (252, 236, 175))
        for x in (187, 332):
            ellipse(x, 267, 26, 26, ink)
            ellipse(x, 267, 13, 13, (172, 184, 197))
    elif subject in ('dog', 'cat'):
        fur = (227, 146, 61) if subject == 'cat' else (191, 121, 84)
        ink = (50, 34, 32)
        ellipse(321, 299, 69, 5, (25, 46, 49))
        for x in (283, 301, 339, 351):
            block(x, 264, 8, 36, fur)
        ellipse(321, 260, 47, 21, fur)
        for n in range(33):
            ellipse(280 - n, 260 - n, 4, 4, fur)
        if subject == 'cat':
            peak(352, 204, 11, 27, fur)
            peak(377, 204, 11, 27, fur)
        ellipse(364, 238, 24, 22, fur)
        if subject == 'dog':
            ellipse(348, 238, 9, 23, ink)
            ellipse(383, 247, 15, 9, fur)
        ellipse(375, 234, 3, 3, ink)
        ellipse(395 if subject == 'dog' else 384, 244, 5, 4, ink)
    return b'P6\n640 360\n255\n' + pixels


def build(directory):
    for index in range(5):
        folder = Path(directory, str(index))
        folder.mkdir(exist_ok=True)

        def ffmpeg(*args):
            subprocess.run(['ffmpeg', '-y', '-loglevel', 'error', *args], cwd=folder, check=True)

        for subject in SUBJECTS:
            if not (folder / (subject + '.jpg')).exists():
                (folder / 'subject.ppm').write_bytes(picture(index, subject))
                ffmpeg('-i', 'subject.ppm', '-q:v', '2', '-frames:v', '1', subject + '.jpg')
        if not (folder / 'scene.ppm').exists():
            (folder / 'scene.ppm').write_bytes(picture(index))
        if not (folder / 'still.jpg').exists():
            ffmpeg('-i', 'scene.ppm', '-frames:v', '1', 'still.jpg')
        if not (folder / 'clip.mp4').exists():
            # A lit window moves across the foreground at 15 frames per second.
            ffmpeg('-loop', '1', '-framerate', '15', '-i', 'scene.ppm',
                   '-f', 'lavfi', '-i', 'color=c=0xffcc77:s=22x10:r=15',
                   '-filter_complex', 'overlay=x=mod(t*55\\,665)-23:y=278+6*sin(t*4)',
                   '-t', '12', '-pix_fmt', 'yuv420p', '-c:v', 'libx264', '-threads', '2',
                   '-preset', 'veryfast', '-g', '30', '-sc_threshold', '0', 'clip.mp4')
            ffmpeg('-i', 'clip.mp4', '-c', 'copy', '-hls_segment_type', 'fmp4',
                   '-hls_time', '2', '-hls_list_size', '0', 'video.m3u8')
        tone = f'sine=f={330 + index * 55}:r=48000:d=12'
        if not (folder / 'sub.mp4').exists():
            ffmpeg('-loop', '1', '-framerate', '15', '-i', 'scene.ppm',
                   '-f', 'lavfi', '-i', 'color=c=0xffcc77:s=22x10:r=15',
                   '-f', 'lavfi', '-i', tone,
                   '-filter_complex', '[0:v][1:v]overlay=x=mod(t*55\\,665)-23:y=278+6*sin(t*4)[v]',
                   '-map', '[v]', '-map', '2:a', '-t', '12', '-pix_fmt', 'yuv420p',
                   '-c:v', 'libx264', '-threads', '2', '-preset', 'veryfast',
                   '-bf', '0', '-g', '30', '-sc_threshold', '0',
                   '-c:a', 'aac', '-b:a', '48k', 'sub.mp4')
        if not (folder / 'main.mp4').exists():
            ffmpeg('-loop', '1', '-framerate', '15', '-i', 'scene.ppm',
                   '-f', 'lavfi', '-i', 'color=c=0xffcc77:s=22x10:r=15',
                   '-f', 'lavfi', '-i', tone,
                   '-filter_complex',
                   '[0:v][1:v]overlay=x=mod(t*55\\,665)-23:y=278+6*sin(t*4),scale=1280:720[v]',
                   '-map', '[v]', '-map', '2:a', '-t', '12', '-pix_fmt', 'yuv420p',
                   '-c:v', 'libx265', '-preset', 'ultrafast',
                   '-x265-params', 'bframes=0:keyint=30:min-keyint=30:scenecut=0:log-level=error',
                   '-tag:v', 'hvc1', '-c:a', 'aac', '-b:a', '48k', 'main.mp4')
        if not (folder / 'strip0.jpg').exists():
            ffmpeg('-i', 'sub.mp4', '-vf', 'fps=0.5,scale=480:-1', '-q:v', '6',
                   '-start_number', '0', 'strip%d.jpg')


def _boxes(buf, start, end):
    pos = start
    while pos + 8 <= end:
        size, kind = struct.unpack('>I4s', buf[pos:pos + 8])
        hdr = 8
        if size == 1:
            size = struct.unpack('>Q', buf[pos + 8:pos + 16])[0]
            hdr = 16
        elif size == 0:
            size = end - pos
        if size < hdr or pos + size > end:
            break
        yield kind, pos + hdr, pos + size
        pos += size


def _find(buf, start, end, target):
    for kind, s, e in _boxes(buf, start, end):
        if kind == target:
            return s, e
    return None


def _read_descr_len(buf, pos):
    val = 0
    for _ in range(4):
        b = buf[pos]
        pos += 1
        val = (val << 7) | (b & 0x7f)
        if not (b & 0x80):
            break
    return val, pos


def parse_mp4(path):
    """Extract elementary AVCC/HVCC video and AAC audio tracks from an MP4 file."""
    buf = Path(path).read_bytes()
    moov = _find(buf, 0, len(buf), b'moov')
    tracks = {}
    for kind, s, e in _boxes(buf, *moov):
        if kind != b'trak':
            continue
        mdia = _find(buf, s, e, b'mdia')
        mdhd = _find(buf, *mdia, b'mdhd')
        ver = buf[mdhd[0]]
        ts_off = mdhd[0] + (20 if ver == 1 else 12)
        timescale = struct.unpack('>I', buf[ts_off:ts_off + 4])[0]
        hdlr = _find(buf, *mdia, b'hdlr')
        htype = buf[hdlr[0] + 8:hdlr[0] + 12]
        minf = _find(buf, *mdia, b'minf')
        stbl = _find(buf, *minf, b'stbl')
        stsd = _find(buf, *stbl, b'stsd')
        entry_kind, es, ee = next(_boxes(buf, stsd[0] + 8, stsd[1]))
        config = None
        if htype == b'vide':
            if entry_kind == b'avc1':
                avcc = _find(buf, es + 78, ee, b'avcC')
                p = avcc[0] + 5
                num_sps = buf[p] & 0x1f
                p += 1
                sets = []
                for _ in range(num_sps):
                    length = struct.unpack('>H', buf[p:p + 2])[0]
                    p += 2
                    sets.append(buf[p:p + length])
                    p += length
                num_pps = buf[p]
                p += 1
                for _ in range(num_pps):
                    length = struct.unpack('>H', buf[p:p + 2])[0]
                    p += 2
                    sets.append(buf[p:p + length])
                    p += length
                config = b'avc1' + b''.join(struct.pack('>H', len(x)) + x for x in sets)
            elif entry_kind in (b'hvc1', b'hev1'):
                hvcc = _find(buf, es + 78, ee, b'hvcC')
                p = hvcc[0] + 22
                num_arrays = buf[p]
                p += 1
                sets = []
                for _ in range(num_arrays):
                    nal_type = buf[p] & 0x3f
                    p += 1
                    num_nalus = struct.unpack('>H', buf[p:p + 2])[0]
                    p += 2
                    for _ in range(num_nalus):
                        length = struct.unpack('>H', buf[p:p + 2])[0]
                        p += 2
                        if nal_type in (32, 33, 34):
                            sets.append(buf[p:p + length])
                        p += length
                config = b'hvc1' + b''.join(struct.pack('>H', len(x)) + x for x in sets)
        elif htype == b'soun' and entry_kind == b'mp4a':
            esds = _find(buf, es + 28, ee, b'esds')
            p, limit = esds[0] + 4, esds[1]
            asc = b''
            while p < limit:
                tag = buf[p]
                p += 1
                sz, p = _read_descr_len(buf, p)
                if tag == 0x03:
                    flags = buf[p + 2]
                    p += 3
                    if flags & 0x80:
                        p += 2
                    if flags & 0x40:
                        p += 1 + buf[p]
                    if flags & 0x20:
                        p += 2
                elif tag == 0x04:
                    p += 13
                elif tag == 0x05:
                    asc = buf[p:p + sz]
                    break
                else:
                    p += sz
            config = b'aac ' + asc
        stsz = _find(buf, *stbl, b'stsz')
        fixed_sz, count = struct.unpack('>II', buf[stsz[0] + 4:stsz[0] + 12])
        sizes = ([fixed_sz] * count if fixed_sz
                 else list(struct.unpack(f'>{count}I', buf[stsz[0] + 12:stsz[0] + 12 + 4 * count])))
        stts = _find(buf, *stbl, b'stts')
        n_stts = struct.unpack('>I', buf[stts[0] + 4:stts[0] + 8])[0]
        durs = []
        p = stts[0] + 8
        for _ in range(n_stts):
            cnt, delta = struct.unpack('>II', buf[p:p + 8])
            p += 8
            durs.extend([delta] * cnt)
        stss = _find(buf, *stbl, b'stss')
        sync = set()
        if stss:
            n_stss = struct.unpack('>I', buf[stss[0] + 4:stss[0] + 8])[0]
            sync = set(struct.unpack(f'>{n_stss}I', buf[stss[0] + 8:stss[0] + 8 + 4 * n_stss]))
        stco = _find(buf, *stbl, b'stco')
        if stco:
            n_co = struct.unpack('>I', buf[stco[0] + 4:stco[0] + 8])[0]
            chunks = list(struct.unpack(f'>{n_co}I', buf[stco[0] + 8:stco[0] + 8 + 4 * n_co]))
        else:
            co64 = _find(buf, *stbl, b'co64')
            n_co = struct.unpack('>I', buf[co64[0] + 4:co64[0] + 8])[0]
            chunks = list(struct.unpack(f'>{n_co}Q', buf[co64[0] + 8:co64[0] + 8 + 8 * n_co]))
        stsc = _find(buf, *stbl, b'stsc')
        n_sc = struct.unpack('>I', buf[stsc[0] + 4:stsc[0] + 8])[0]
        sc_entries = [struct.unpack('>III', buf[stsc[0] + 8 + 12 * i:stsc[0] + 20 + 12 * i])
                      for i in range(n_sc)]
        samples = []
        sidx = 0
        t = 0
        for ci, off in enumerate(chunks, start=1):
            spc = sc_entries[0][1]
            for first_c, cnt_c, _ in sc_entries:
                if first_c <= ci:
                    spc = cnt_c
                else:
                    break
            cur = off
            for _ in range(spc):
                if sidx >= len(sizes):
                    break
                sz = sizes[sidx]
                us = t * 1_000_000 // timescale
                samples.append((us, (sidx + 1 in sync) if stss else True, buf[cur:cur + sz]))
                cur += sz
                t += durs[sidx]
                sidx += 1
        tracks[htype.decode()] = (config, t * 1_000_000 // timescale, samples)
    return tracks
