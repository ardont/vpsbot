"""Decode a bounded album from stdin. Write PDF bytes or a JSON list of texts."""
import base64
import io
import json
import os
import subprocess
import sys
from PIL import Image, ImageOps

Image.MAX_IMAGE_PIXELS = 20_000_000
request = json.load(sys.stdin)
images, texts = [], []
if not 1 <= len(request["Photos"]) <= 12:
    raise ValueError("invalid album")
for encoded in request["Photos"]:
    data = base64.b64decode(encoded, validate=True)
    with Image.open(io.BytesIO(data), formats=["JPEG", "PNG", "WEBP"]) as src:
        if src.width * src.height > Image.MAX_IMAGE_PIXELS:
            raise ValueError("too many pixels")
        src.thumbnail((2200, 2200))
        page = ImageOps.exif_transpose(src).convert("RGBA")
        photo = Image.new("RGB", page.size, "white")
        photo.paste(page, mask=page.getchannel("A"))
        if request["Kind"] == "pdf":
            images.append(photo)
        elif request["Kind"] == "ocr":
            buf = io.BytesIO()
            photo.save(buf, "PNG")
            env = dict(os.environ, OMP_THREAD_LIMIT="2")
            models = "/workspace/.karita-jobs/tessdata"
            if os.path.isdir(models):
                env["TESSDATA_PREFIX"] = models
            result = subprocess.run(
                ["/usr/bin/tesseract", "stdin", "stdout", "-l", "rus+eng", "--oem", "1"],
                env=env, input=buf.getvalue(), stdout=subprocess.PIPE, check=True, timeout=15)
            texts.append(result.stdout.decode("utf-8").strip()[:12000])
        else:
            raise ValueError("invalid operation")
        page.close()

if images:
    output = io.BytesIO()
    images[0].save(output, "PDF", save_all=True, append_images=images[1:],
                   resolution=150, quality=90)
    sys.stdout.buffer.write(output.getvalue())
else:
    json.dump(texts, sys.stdout, ensure_ascii=False)
