# zabbix-proxy 文档站 / Documentation site

[English](https://samuelsupe.github.io/zabbix-proxy/) · [简体中文](https://samuelsupe.github.io/zabbix-proxy/zh-cn/) · [日本語](https://samuelsupe.github.io/zabbix-proxy/ja/)

首页默认英文，简体中文位于 `/zh-cn/`，日文位于 `/ja/`。三种语言使用同一组页面路径，切换语言后保留当前页面。全文搜索使用构建时生成的 Pagefind 索引。

English is the root locale, with Simplified Chinese under `/zh-cn/` and Japanese under `/ja/`. Previous English URLs under `/en/` redirect to the same topic. Pages share route names across locales, so the language picker keeps readers on the same topic. The production build includes a Pagefind full-text search index.

日本語版は `/ja/` から開けます。言語メニューを切り替えると同じトピックを表示します。

## 构建与预览 / Build and preview

在 Linux 中运行。macOS 用户先进入 OrbStack。需要 Node.js 24 LTS（或 22.23.4 以上的 22.x）、npm 和 Python 3.10+。以下命令从仓库根目录执行。

Run on Linux. On macOS, enter OrbStack first. Use Node.js 24 LTS (or Node.js 22.23.4 or later in the 22.x line), npm, and Python 3.10+. Run from the repository root.

```sh
npm --prefix docs-site ci
npm --prefix docs-site run build
npm --prefix docs-site run check
npm --prefix docs-site run preview -- --host 0.0.0.0 --port 4321
```

浏览器打开 [English](http://localhost:4321/)、[中文](http://localhost:4321/zh-cn/) 或 [日本語](http://localhost:4321/ja/)。用 `npm --prefix docs-site run dev` 编辑并预览页面。测试全文搜索时使用生产构建的预览。

Open [English](http://localhost:4321/), [Chinese](http://localhost:4321/zh-cn/) or [Japanese](http://localhost:4321/ja/) in a browser. Run `npm --prefix docs-site run dev` for live editing. Use the production preview to try full-text search.

## 静态托管 / Static hosting

GitHub Pages 从 `gh-pages` 分支根目录提供站点。发布时在 OrbStack 或 Linux 中按下方配置构建和检查，将 `docs-site/dist/` 的内容发布到该分支，并在分支根目录保留一个空的 `.nojekyll` 文件。

GitHub Pages serves the root of the `gh-pages` branch. Build and check with the settings below on Linux or OrbStack, then publish the contents of `docs-site/dist/` to that branch with an empty `.nojekyll` file at its root.

部署 `docs-site/dist/` 到支持目录索引的静态服务器。发布在子路径时，在构建、检查和预览时保持同一 `DOCS_BASE_PATH`。可选的 `DOCS_SITE_URL` 为实际站点 origin，用于生成规范地址和站点地图。

Publish `docs-site/dist/` on a static web server with directory indexes. If publishing under a subpath, set the same `DOCS_BASE_PATH` during build, checks, and preview. The optional `DOCS_SITE_URL` is the production origin used for canonical URLs and the sitemap.

```sh
export DOCS_SITE_URL=https://samuelsupe.github.io
export DOCS_BASE_PATH=/zabbix-proxy/
npm --prefix docs-site run build
npm --prefix docs-site run check
```

## 更新文档 / Edit the guides

英文位于 `src/content/docs/`，中文和日文分别位于其 `zh-cn/`、`ja/` 子目录。新增或改名时同步更新相同路径的三个版本，并在 `astro.config.mjs` 中更新导航。原始验证报告位于仓库 `docs/`，站内的验证页引用其证据与复测方式。

English content lives in `src/content/docs/`, with Chinese and Japanese counterparts in `zh-cn/` and `ja/`. Add or rename all three versions together and update the sidebar in `astro.config.mjs`. Original qualification reports live in the repository's `docs/` directory. The validation guide indexes the evidence and reproduction commands.
