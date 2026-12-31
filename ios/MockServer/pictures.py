"""Small invented landscapes. No camera input, network or image dependencies."""
import math
from pathlib import Path
import random
import subprocess

WIDTH, HEIGHT = 640, 360


# The fixtures draw a single subject only in the corresponding event JPEG.
# Coordinates are pixel edges of the subject in that particular image.
SUBJECTS = {'person': (388, 135, 82, 186), 'car': (129, 175, 265, 120)}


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
    return b'P6\n640 360\n255\n' + pixels


def build(directory):
    for index in range(5):
        folder = Path(directory, str(index))
        folder.mkdir(exist_ok=True)

        def ffmpeg(*args):
            subprocess.run(['ffmpeg', '-y', '-loglevel', 'error', *args], cwd=folder, check=True)

        subject = {0: 'person', 2: 'car'}.get(index)
        if subject:
            (folder / 'subject.ppm').write_bytes(picture(index, subject))
            ffmpeg('-i', 'subject.ppm', '-q:v', '2', '-frames:v', '1', subject + '.jpg')
        if (folder / 'clip.mp4').exists():
            continue
        (folder / 'scene.ppm').write_bytes(picture(index))
        ffmpeg('-i', 'scene.ppm', '-frames:v', '1', 'still.jpg')
        # A lit window moves across the foreground at 15 frames per second.
        ffmpeg('-loop', '1', '-framerate', '15', '-i', 'scene.ppm',
               '-f', 'lavfi', '-i', 'color=c=0xffcc77:s=22x10:r=15',
               '-filter_complex', 'overlay=x=mod(t*55\\,665)-23:y=278+6*sin(t*4)',
               '-t', '12', '-pix_fmt', 'yuv420p', '-c:v', 'libx264', '-threads', '2',
               '-preset', 'veryfast', '-g', '30', '-sc_threshold', '0', 'clip.mp4')
        ffmpeg('-i', 'clip.mp4', '-c', 'copy', '-hls_segment_type', 'fmp4', '-hls_time', '2', '-hls_list_size', '0', 'video.m3u8')
