"""gif.py <framesdir> <out.gif> : join the tour's frames into one GIF with a single palette built from every frame."""
import sys, glob, os
from PIL import Image

frames_dir, out = sys.argv[1], sys.argv[2]
paths = sorted(glob.glob(os.path.join(frames_dir, "*.png")))
frames = [Image.open(p).convert("RGB") for p in paths]
durations = [int(os.path.basename(p).split("-")[1].split(".")[0]) for p in paths]
w, h = frames[0].size
# One palette for all frames: a strip of every frame, scaled down, quantised once.
strip = Image.new("RGB", (w // 4 * len(frames), h // 4))
for i, f in enumerate(frames):
    strip.paste(f.resize((w // 4, h // 4)), (i * (w // 4), 0))
palette = strip.quantize(colors=255, method=Image.Quantize.MEDIANCUT, dither=Image.Dither.NONE)
quantised = [f.quantize(palette=palette, dither=Image.Dither.NONE) for f in frames]
quantised[0].save(out, save_all=True, append_images=quantised[1:], duration=durations, loop=0, optimize=False, disposal=1)
print(len(frames), "frames", (w, h), os.path.getsize(out), "bytes")
