"""Create deterministic local test inputs with reserved example hosts only."""
import argparse
import json
from pathlib import Path

from PIL import Image, ImageDraw, ImageFont

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("directory", type=Path)
parser.add_argument("--font", default="/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf")
args = parser.parse_args()
args.directory.mkdir(parents=True, exist_ok=True)
manifest = []
cases = [
    ("https://api.example.com/v1", ["api.example.com"]),
    ("192.0.2.47", ["192.0.2.47"]),
    ("demo.example.net:8443", ["demo.example.net"]),
    ("HOST=service.example.org", ["service.example.org"]),
    ("docs.example.com  198.51.100.5", ["docs.example.com", "198.51.100.5"]),
    ("ll1.test   o0.example.net", ["ll1.test", "o0.example.net"]),
]
for category, size in [("clear", 28), ("small", 11), ("blank", 20)]:
    samples = cases if category != "blank" else [
        ("Connection status   READY", []), ("GET /api/v1/messages", []), ("", []),
    ]
    for i, (line, expected) in enumerate(samples):
        name = f"{category}-{i+1:02}.png"
        canvas = Image.new("RGB", (size*24, size*3), "white")
        draw = ImageDraw.Draw(canvas)
        draw.text((size, size), line, font=ImageFont.truetype(args.font, size), fill="#181818")
        canvas.save(args.directory / name)
        manifest.append(dict(file=name, group=category, expected=expected))
(args.directory / "manifest.json").write_text(json.dumps(manifest, indent=2)+"\n", encoding="utf-8")
