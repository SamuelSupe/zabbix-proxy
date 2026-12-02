"""Verify translated routes and local links in the production build."""

import json
import os
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urljoin, urlsplit


class Page(HTMLParser):
    def __init__(self, path):
        super().__init__()
        self.lang = ""
        self.ids = set()
        self.links = set()
        self.copy_labels = set()
        self.feed(path.read_text(encoding="utf-8"))

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if tag == "html":
            self.lang = attrs.get("lang")
        if "id" in attrs:
            self.ids.add(attrs["id"])
        if tag in {"a", "link"} and attrs.get("href"):
            self.links.add(attrs["href"])
        if tag == "option" and attrs.get("value", "").startswith("/"):
            self.links.add(attrs["value"])
        if tag in {"script", "img"} and attrs.get("src"):
            self.links.add(attrs["src"])
        if tag == "button" and "data-code" in attrs:
            self.copy_labels.add(attrs.get("title"))


def output_file(route):
    path = Path("dist", route)
    return path / "index.html" if path.is_dir() else path


def main():
    os.chdir(Path(__file__).resolve().parent)
    source = Path("src/content/docs")
    base = "/" + os.environ.get("DOCS_BASE_PATH", "").strip("/")
    base = base.rstrip("/") + "/"
    chinese = {path.stem for path in source.glob("*.md*")}
    english = {path.stem for path in (source / "en").glob("*.md*")}
    if not chinese or chinese != english:
        raise SystemExit(f"Missing translations: {sorted(chinese ^ english)}")

    pages = {}
    pairs = []
    errors = []
    for slug in sorted(chinese):
        suffix = "" if slug == "index" else slug + "/"
        pair = (base + suffix, base + "en/" + suffix)
        pairs.append(pair)
        for route, lang in zip(pair, ("zh-CN", "en"), strict=True):
            path = output_file(route.removeprefix(base))
            if not path.is_file():
                errors.append(f"Missing generated page: {route}")
                continue
            pages[route] = Page(path)
            if pages[route].lang != lang:
                errors.append(f"{route}: expected {lang}, got {pages[route].lang}")

    for route, page in pages.items():
        expected_copy_label = {"zh-CN": "复制到剪贴板", "en": "Copy to clipboard"}.get(page.lang)
        if page.copy_labels and page.copy_labels != {expected_copy_label}:
            errors.append(f"{route}: code copy labels are not localized")
        for link in sorted(page.links):
            parsed = urlsplit(urljoin(route, link))
            if parsed.scheme or parsed.netloc:
                continue
            target = unquote(parsed.path)
            if not target.startswith(base):
                errors.append(f"{route}: link escapes the site base: {link}")
                continue
            path = output_file(target.removeprefix(base))
            if not path.is_file():
                errors.append(f"{route}: broken link {link}")
            elif parsed.fragment and path.suffix == ".html":
                target_page = pages.get(target) or Page(path)
                if unquote(parsed.fragment) not in target_page.ids:
                    errors.append(f"{route}: missing anchor {link}")

    for chinese_route, english_route in pairs:
        for route, counterpart in ((chinese_route, english_route), (english_route, chinese_route)):
            if route in pages and not any(
                urlsplit(urljoin(route, link)).path == counterpart
                for link in pages[route].links
            ):
                errors.append(f"{route}: missing language link to {counterpart}")

    index = Path("dist/pagefind/pagefind-entry.json")
    if index.is_file():
        languages = json.loads(index.read_text())["languages"]
        for lang in ("en", "zh-cn"):
            if languages.get(lang, {}).get("page_count") != len(chinese):
                errors.append(f"Incomplete search index: {lang}")
    else:
        errors.append("Missing production search index")
    if not Path("dist/404.html").is_file():
        errors.append("Missing static error page")
    if errors:
        raise SystemExit("\n".join(errors))
    print(f"Verified {len(pages)} generated pages, language links, local links, and search output.")


if __name__ == "__main__":
    main()
