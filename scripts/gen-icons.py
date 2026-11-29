#!/usr/bin/env python3
"""Draws the Sallyport icons (a white arched gate on a round badge) without
any imaging library and writes the Windows .ico files. Run from the repo root."""
import struct, zlib, math

def shape(x, y):
    """x, y in [0,1]; returns (in_badge, in_gate)."""
    cx, cy = x - 0.5, y - 0.5
    badge = cx * cx + cy * cy <= 0.47 ** 2
    # gate: arch of radius 0.17 centred at (0.5, 0.45), straight sides down to 0.74
    gx, gy, r = x - 0.5, y - 0.45, 0.17
    gate = (abs(gx) <= r and 0.45 <= y <= 0.74) or (gx * gx + gy * gy <= r * r and y <= 0.45)
    # opening inside the gate
    ox, oy, ri = x - 0.5, y - 0.47, 0.085
    hole = (abs(ox) <= ri and 0.47 <= y <= 0.74) or (ox * ox + oy * oy <= ri * ri and y <= 0.47)
    return badge, gate and not hole

def render(size, rgb):
    ss = 4
    rows = []
    for py in range(size):
        row = bytearray([0])
        for px in range(size):
            b = g = 0
            for sy in range(ss):
                for sx in range(ss):
                    ib, ig = shape((px + (sx + .5) / ss) / size, (py + (sy + .5) / ss) / size)
                    b += ib
                    g += ib and ig
            n = ss * ss
            a = b / n
            w = g / b if b else 0
            col = [round(c * (1 - w) + 255 * w) for c in rgb]
            row += bytes(col + [round(a * 255)])
        rows.append(bytes(row))
    raw = b"".join(rows)
    def chunk(t, d):
        return struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xffffffff)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", size, size, 8, 6, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b""))

def ico(path, rgb, sizes):
    pngs = [render(s, rgb) for s in sizes]
    out = struct.pack("<HHH", 0, 1, len(sizes))
    off = 6 + 16 * len(sizes)
    for s, p in zip(sizes, pngs):
        out += struct.pack("<BBBBHHII", s % 256, s % 256, 0, 0, 1, 32, len(p), off)
        off += len(p)
    open(path, "wb").write(out + b"".join(pngs))

BLUE, GRAY = (0x2F, 0x7D, 0xF6), (0x8E, 0x8E, 0x93)
ico("clients/windows/icons/on.ico", BLUE, [16, 20, 24, 32, 48])
ico("clients/windows/icons/off.ico", GRAY, [16, 20, 24, 32, 48])
ico("clients/windows/icons/app.ico", BLUE, [16, 32, 48, 256])
open("clients/windows/icons/preview.png", "wb").write(render(128, BLUE))
