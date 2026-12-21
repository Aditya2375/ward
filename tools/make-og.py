#!/usr/bin/env python3
"""Draw site/og.png from the same recorded numbers the page uses."""
import json
import os
import sys

from PIL import Image, ImageDraw, ImageFont

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DATA = os.path.join(ROOT, "site", "data.js")
OUT = os.path.join(ROOT, "site", "og.png")

SERIF = "/usr/share/fonts/truetype/dejavu/DejaVuSerif.ttf"
SERIF_IT = "/usr/share/fonts/truetype/dejavu/DejaVuSerif-Italic.ttf"
MONO = "/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf"


def load():
    with open(DATA, encoding="utf-8") as f:
        raw = f.read()
    return json.loads(raw[raw.index("{"):raw.rindex(";")])


def main():
    d = load()
    w, h = 1200, 630
    paper, ink, muted, accent, rule = "#f4f1e9", "#15171b", "#6d6b61", "#b23a1f", "#d7d0c1"
    img = Image.new("RGB", (w, h), paper)
    draw = ImageDraw.Draw(img)

    def font(path, size):
        return ImageFont.truetype(path, size)

    pad = 72
    draw.line([(pad, 64), (w - pad, 64)], fill=rule, width=2)
    draw.text((pad, 34), "WARD " + d["version"], font=font(MONO, 18), fill=ink)
    draw.text((pad, 88), "A CONTAINER RUNTIME FROM SCRATCH", font=font(MONO, 17), fill=accent)

    big, big_it = font(SERIF, 74), font(SERIF_IT, 74)
    draw.text((pad, 150), "A container is", font=big, fill=ink)
    draw.text((pad, 240), "five flags", font=big_it, fill=accent)
    x = pad + draw.textlength("five flags", font=big_it) + 24
    draw.text((x, 240), "and one syscall.", font=big, fill=ink)

    facts = "%s ms median wall time   ·   %d recorded steps   ·   %d namespaces   ·   0 capabilities left" % (
        d["timing"]["wall_ms"]["median"], d["counts"]["steps"], d["counts"]["namespaces"])
    draw.text((pad, 372), "clone(2) · pivot_root(2) · cgroup v2 · capset(2)", font=font(MONO, 19), fill=muted)
    size = 19
    while draw.textlength(facts, font=font(MONO, size)) > (w - 2 * pad) and size > 12:
        size -= 1
    draw.text((pad, 410), facts, font=font(MONO, size), fill=ink)

    draw.line([(pad, 508), (w - pad, 508)], fill=rule, width=2)
    draw.text((pad, 534), "github.com/Aditya2375/ward", font=font(MONO, 20), fill=ink)
    tail = "kernel %s · %s" % (d["kernel"], d["arch"])
    draw.text((w - pad - draw.textlength(tail, font=font(MONO, 18)), 536), tail, font=font(MONO, 18), fill=muted)

    img.save(OUT, "PNG", optimize=True)
    print("wrote", os.path.relpath(OUT, ROOT))


if __name__ == "__main__":
    main()
