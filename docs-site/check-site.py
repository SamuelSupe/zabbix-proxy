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
        self.languages = set()
        self.redirect = None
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
            self.languages.add(attrs["value"])
        if tag == "meta" and attrs.get("http-equiv", "").lower() == "refresh":
            self.redirect = attrs.get("content", "").partition("url=")[2]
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
    locales = {"": "en", "ja/": "ja", "zh-cn/": "zh-CN"}
    topics = {path.stem for path in source.glob("*.md*")}
    if not topics:
        raise SystemExit("Missing English documentation")
    for prefix in locales:
        translated = {path.stem for path in (source / prefix).glob("*.md*")}
        if translated != topics:
            raise SystemExit(f"{prefix}: unmatched topics: {sorted(translated ^ topics)}")

    pages = {}
    errors = []
    for topic in sorted(topics):
        suffix = "" if topic == "index" else topic + "/"
        routes = {base + prefix + suffix for prefix in locales}
        legacy = output_file("en/" + suffix)
        if not legacy.is_file() or Page(legacy).redirect != base + suffix:
            errors.append(f"Incorrect legacy redirect for en/{suffix}")
        for prefix, lang in locales.items():
            route = base + prefix + suffix
            path = output_file(prefix + suffix)
            if not path.is_file():
                errors.append(f"Missing generated page: {route}")
                continue
            page = pages[route] = Page(path)
            if page.lang != lang:
                errors.append(f"{route}: expected {lang}, got {page.lang}")
            if page.languages != routes:
                errors.append(f"{route}: unexpected language choices {page.languages}")
    for route, page in pages.items():
        expected_copy_label = {"zh-CN": "复制到剪贴板", "en": "Copy to clipboard", "ja": "クリップボードにコピー"}.get(page.lang)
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

    index = Path("dist/pagefind/pagefind-entry.json")
    if index.is_file():
        languages = json.loads(index.read_text())["languages"]
        for lang in (code.lower() for code in locales.values()):
            if languages.get(lang, {}).get("page_count") != len(topics):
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
