#!/usr/bin/env python3
"""Rasterises the egzo mark from hub/web/design/logo/egzo-mark-dark.svg into the PWA icons.

No image library is needed: the mark is four simple shapes, drawn with 4x supersampling and written as PNG.
Run from hub/web: python3 scripts/generate-icons.py
"""

import math
import struct
import zlib
from pathlib import Path

OUT = Path(__file__).resolve().parent.parent / "public" / "icons"

# Mark colours, from design/tokens.css (dark theme).
BG = (0, 0, 0)
LINE1 = (0x6B, 0x6B, 0x6B)
LINE2 = (0xB3, 0xB3, 0xB3)
FRONT = (0xFF, 0x95, 0x00)
PROMPT = (0x00, 0x00, 0x00)

# The mark in a 32-unit viewBox: layered containers behind an orange prompt block.
SEGMENTS = [
    ((12, 6), (12, 2), 2.0, LINE1),
    ((12, 2), (30, 2), 2.0, LINE1),
    ((30, 2), (30, 20), 2.0, LINE1),
    ((30, 20), (26, 20), 2.0, LINE1),
    ((7, 11), (7, 7), 2.0, LINE2),
    ((7, 7), (25, 7), 2.0, LINE2),
    ((25, 7), (25, 25), 2.0, LINE2),
    ((25, 25), (21, 25), 2.0, LINE2),
]
RECT = (1.0, 11.0, 20.0, 20.0, 1.5, FRONT)
PROMPT_SEGMENTS = [
    ((6, 16.5), (10, 20.5), 2.5, PROMPT),
    ((10, 20.5), (6, 24.5), 2.5, PROMPT),
    ((12, 25.5), (17, 25.5), 2.5, PROMPT),
]


def point_in_rounded_rect(x, y, rx, ry, w, h, r):
    if x < rx or y < ry or x > rx + w or y > ry + h:
        return False
    # clamp to inner rect
    cx = min(max(x, rx + r), rx + w - r)
    cy = min(max(y, ry + r), ry + h - r)
    return (x - cx) ** 2 + (y - cy) ** 2 <= r * r


def point_on_segment(x, y, p1, p2, width):
    x1, y1 = p1
    x2, y2 = p2
    dx, dy = x2 - x1, y2 - y1
    length = math.hypot(dx, dy)
    if length == 0:
        return math.hypot(x - x1, y - y1) <= width / 2
    ux, uy = dx / length, dy / length
    px, py = x - x1, y - y1
    along = px * ux + py * uy
    across = abs(px * -uy + py * ux)
    # square caps extend by half the stroke width
    return across <= width / 2 and -width / 2 <= along <= length + width / 2


def colour_at(x, y, scale, offset):
    """The mark colour at a point of the 32-unit mark, already placed in pixel space."""
    mx = (x - offset) / scale
    my = (y - offset) / scale
    c = BG
    for p1, p2, w, col in SEGMENTS:
        if point_on_segment(mx, my, p1, p2, w):
            c = col
    x0, y0, w, h, r, col = RECT
    if point_in_rounded_rect(mx, my, x0, y0, w, h, r):
        c = col
    for p1, p2, w, col in PROMPT_SEGMENTS:
        if point_on_segment(mx, my, p1, p2, w):
            c = col
    return c


def render(size, mark_scale):
    """Renders a size x size icon with the mark centred on a black square."""
    # the 32-unit mark occupies roughly x 0..30, y 1..31; centre it in the square
    drawn = 32 * mark_scale
    offset = (size - drawn) / 2
    ss = 4
    rows = []
    for py in range(size):
        row = bytearray()
        for px in range(size):
            r = g = b = 0
            for sy in range(ss):
                for sx in range(ss):
                    x = px + (sx + 0.5) / ss
                    y = py + (sy + 0.5) / ss
                    cr, cg, cb = colour_at(x, y, mark_scale, offset)
                    r += cr
                    g += cg
                    b += cb
            n = ss * ss
            row += bytes((round(r / n), round(g / n), round(b / n), 255))
        rows.append(bytes(row))
    return rows


def write_png(path, size, rows):
    def chunk(tag, data):
        return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)

    raw = b"".join(b"\x00" + row for row in rows)
    png = b"\x89PNG\r\n\x1a\n"
    png += chunk(b"IHDR", struct.pack(">IIBBBBB", size, size, 8, 6, 0, 0, 0))
    png += chunk(b"IDAT", zlib.compress(raw, 9))
    png += chunk(b"IEND", b"")
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(png)
    print(f"wrote {path} ({len(png)} bytes)")


def main():
    # Regular icons: mark at 80% of the square. Maskable: the whole mark fits inside the 80% circular safe zone (56% of the square).
    write_png(OUT / "icon-192.png", 192, render(192, 192 * 0.80 / 32))
    write_png(OUT / "icon-512.png", 512, render(512, 512 * 0.80 / 32))
    write_png(OUT / "icon-maskable-512.png", 512, render(512, 512 * 0.56 / 32))
    write_png(OUT / "apple-touch-icon.png", 180, render(180, 180 * 0.76 / 32))


if __name__ == "__main__":
    main()
