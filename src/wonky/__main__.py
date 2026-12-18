import io
import pathlib
import sys

import click
from PIL import Image
from playwright.sync_api import sync_playwright


@click.command()
@click.argument("url")
@click.argument("out_path", type=click.Path(file_okay=False))
def main(url: str, out_path: pathlib.Path) -> None:

    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        context = browser.new_context(viewport={"width": 1280, "height": 720})
        page = context.new_page()

        try:
            page.goto(url, wait_until="networkidle", timeout=20_000)
            raw_png = page.screenshot(type="png", full_page=False)
            img = Image.open(io.BytesIO(raw_png)).convert("RGB")
            buf = io.BytesIO()
            img.save(buf, format="WEBP", quality=75, method=4)
            out_path.write_bytes(buf.getvalue())
        except Exception as exc:
            print(f"Warning: capture incomplete for {url}: {exc}", file=sys.stderr)
        finally:
            browser.close()


if __name__ == "__main__":
    main()
