#!/usr/bin/env python3
"""Rasterises the logo's drawings in design/logo into the installed app's icons (public/icons) and assets/logo/egzo-mark-transparent.png.

A browser draws them, so it needs Playwright: the image of the browser tests has it (make hub-e2e builds it). From the repository:
  docker run --rm -u $(id -u):$(id -g) -v $PWD:/r -w /r/hub/web egzo-hub-e2e python3 scripts/generate-icons.py
"""

from pathlib import Path

from playwright.sync_api import sync_playwright

WEB = Path(__file__).resolve().parent.parent
LOGO = WEB / "design" / "logo"
ICONS = WEB / "public" / "icons"
TARGETS = [
    ("egzo-app-icon.svg", ICONS / "apple-touch-icon.png", 180),
    ("egzo-app-icon.svg", ICONS / "icon-192.png", 192),
    ("egzo-app-icon.svg", ICONS / "icon-512.png", 512),
    ("egzo-app-icon-maskable.svg", ICONS / "icon-maskable-512.png", 512),
    ("egzo-mark-dark.svg", WEB.parent.parent / "assets" / "logo" / "egzo-mark-transparent.png", 512),
]


def main():
    with sync_playwright() as p:
        browser = p.chromium.launch()
        for source, target, size in TARGETS:
            page = browser.new_page(viewport={"width": size, "height": size})
            svg = (LOGO / source).read_text()
            page.set_content(f"<style>body{{margin:0}}svg{{display:block;width:{size}px;height:{size}px}}</style>{svg}")
            page.screenshot(path=target, omit_background=True)
            page.close()
            print(f"wrote {target}")
        browser.close()


if __name__ == "__main__":
    main()
