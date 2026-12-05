"""Regenerate the Togather membership-app QR assets: sharp, labelled, with a
proper quiet zone, in one version per reply language.

For each language it writes three images: Android only, iPhone only, and one
combined image with both platforms (sent when the guest wants both, so
WhatsApp shows one labelled picture instead of two unlabelled ones):

    togather_google_play_qr_<lang>.png
    togather_app_store_qr_<lang>.png
    togather_app_qr_both_<lang>.png       <lang> = zh | en | ms

plus the unsuffixed Chinese+English versions as a language-neutral fallback.
The system prompt maps the guest's active language to the suffix.

Encodes exactly the app links the knowledge base (MEMBERSHIP.md) uses. If the
store links ever change, update PLAY / APPLE, re-run, and update MEMBERSHIP.md.

    pip install "qrcode[pil]"
    python3 make_qr_assets.py ../togather-distance/assets

The font is macOS's Hiragino Sans GB (Latin + CJK); on another OS point
HIRAGINO at any CJK-capable .ttc/.ttf.
"""
import sys

import qrcode
from PIL import Image, ImageDraw, ImageFont

PLAY = "https://play.google.com/store/apps/details?id=com.weecreation.shop.togathermy"
APPLE = "https://apps.apple.com/us/app/togather-%E8%AE%B2%E9%A5%AE%E8%AE%B2%E9%A3%9F/id6747652323"

# suffix -> wording printed on the images
TEXT = {
    "_zh": {"title": "Togather 讲饮讲食 · 会员 App",
            "android": ("安卓 Android", "Google Play"), "iphone": ("苹果 iPhone", "App Store"),
            "footer": "扫码下载"},
    "_en": {"title": "Togather Membership App",
            "android": ("Android", "Google Play"), "iphone": ("iPhone", "App Store"),
            "footer": "Scan to download"},
    "_ms": {"title": "Aplikasi Ahli Togather",
            "android": ("Android", "Google Play"), "iphone": ("iPhone", "App Store"),
            "footer": "Imbas untuk muat turun"},
    # Language-neutral fallback (kept for older prompts / the openclaw workspace).
    "": {"title": "Togather 讲饮讲食 · 会员 App / Membership App",
         "android": ("Android", "Google Play"), "iphone": ("iPhone", "App Store"),
         "footer": "扫码下载 · Scan to download"},
}

HIRAGINO = "/System/Library/Fonts/Hiragino Sans GB.ttc"  # covers Latin + CJK
BOLD = ImageFont.truetype(HIRAGINO, 46, index=1)
TITLE = ImageFont.truetype(HIRAGINO, 40, index=1)
SUB = ImageFont.truetype(HIRAGINO, 32, index=0)
HINT = ImageFont.truetype(HIRAGINO, 28, index=0)
INK, GREY = (17, 17, 17), (110, 110, 110)


def qr_image(url, size):
    q = qrcode.QRCode(error_correction=qrcode.constants.ERROR_CORRECT_Q, box_size=10, border=4)
    q.add_data(url)
    q.make(fit=True)
    img = q.make_image(fill_color="black", back_color="white").convert("RGB")
    # Integer box size keeps modules crisp; NEAREST avoids blurred edges.
    return img.resize((size, size), Image.NEAREST)


def centered(draw, text, font, cx, y, fill, max_width=None):
    # Shrink the font until the line fits, so no label is ever clipped.
    while max_width and draw.textlength(text, font=font) > max_width and font.size > 12:
        font = font.font_variant(size=font.size - 1)
    w = draw.textlength(text, font=font)
    draw.text((cx - w / 2, y), text, font=font, fill=fill)


def single(url, label, t, path):
    W, H = 640, 860
    img = Image.new("RGB", (W, H), "white")
    d = ImageDraw.Draw(img)
    centered(d, label[0], BOLD, W / 2, 40, INK, max_width=W - 60)
    centered(d, label[1], SUB, W / 2, 104, GREY)
    img.paste(qr_image(url, 560), ((W - 560) // 2, 160))
    centered(d, t["title"], HINT, W / 2, 744, GREY, max_width=W - 60)
    centered(d, t["footer"], HINT, W / 2, 790, GREY, max_width=W - 60)
    img.save(path, optimize=True)


def both(t, path):
    W, H = 1280, 880
    img = Image.new("RGB", (W, H), "white")
    d = ImageDraw.Draw(img)
    centered(d, t["title"], TITLE, W / 2, 36, INK, max_width=W - 80)
    for i, (url, label) in enumerate([(PLAY, t["android"]), (APPLE, t["iphone"])]):
        cx = W / 4 + i * W / 2
        centered(d, label[0], BOLD, cx, 126, INK, max_width=W / 2 - 60)
        centered(d, label[1], SUB, cx, 188, GREY)
        img.paste(qr_image(url, 540), (int(cx - 270), 250))
    d.line([(W / 2, 140), (W / 2, 790)], fill=(225, 225, 225), width=2)
    centered(d, t["footer"], HINT, W / 2, 812, GREY, max_width=W - 80)
    img.save(path, optimize=True)


def main(out):
    for suffix, t in TEXT.items():
        single(PLAY, t["android"], t, f"{out}/togather_google_play_qr{suffix}.png")
        single(APPLE, t["iphone"], t, f"{out}/togather_app_store_qr{suffix}.png")
        both(t, f"{out}/togather_app_qr_both{suffix}.png")
    print("written to", out)


if __name__ == "__main__":
    main(sys.argv[1])
