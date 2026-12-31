"""Small invented landscapes. No camera input, network or image dependencies."""
import math
from pathlib import Path
import random
import subprocess

WIDTH, HEIGHT = 640, 360


def picture(index):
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
    return b'P6\n640 360\n255\n' + pixels


def build(directory):
    for index in range(5):
        folder = Path(directory, str(index))
        folder.mkdir(exist_ok=True)
        if (folder / 'clip.mp4').exists():
            continue
        (folder / 'scene.ppm').write_bytes(picture(index))

        def ffmpeg(*args):
            subprocess.run(['ffmpeg', '-y', '-loglevel', 'error', *args], cwd=folder, check=True)

        ffmpeg('-i', 'scene.ppm', '-frames:v', '1', 'still.jpg')
        # A lit window moves across the foreground at 15 frames per second.
        ffmpeg('-loop', '1', '-framerate', '15', '-i', 'scene.ppm',
               '-f', 'lavfi', '-i', 'color=c=0xffcc77:s=22x10:r=15',
               '-filter_complex', 'overlay=x=mod(t*55\\,665)-23:y=278+6*sin(t*4)',
               '-t', '12', '-pix_fmt', 'yuv420p', '-c:v', 'libx264', '-threads', '2',
               '-preset', 'veryfast', '-g', '30', '-sc_threshold', '0', 'clip.mp4')
        ffmpeg('-i', 'clip.mp4', '-c', 'copy', '-hls_segment_type', 'fmp4', '-hls_time', '2', '-hls_list_size', '0', 'video.m3u8')

