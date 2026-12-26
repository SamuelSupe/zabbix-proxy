import useFeedback from './useFeedback.js';
import {currentLanguage, msg} from './i18n.js';
import React, { useEffect, useMemo, useRef, useState } from 'react';
import { parse } from 'yaml';
import { api } from './api';
import { Button, Field } from './ui';
import { ValueForm, fieldLabel } from './ResourceForm';
import legacyCatalog from '../../templates/catalog.json';
import baseline from '../../templates/compat/5/linux.yaml?raw';

const compatPath = 'templates/os/linux/linux.yaml';
const compatibility = { paths: [compatPath], branch: 'Agent 5.x 兼容模板', state: '内置副本' };
function matches(path, query) {
  const name = path.toLowerCase();
  return query
    .toLowerCase()
    .trim()
    .split(/\s+/)
    .every((word) => {
      let pos = 0;
      for (const ch of word) {
        pos = name.indexOf(ch, pos);
        if (pos < 0) return false;
        pos++;
      }
      return true;
    });
}
function Preview({ document, raw }) {
  const [tab, setTab] = useState('概览'),
    [showYaml, setShowYaml] = useState(false),
    [index, setIndex] = useState(0);
  const root = document.zabbix_export || document,
    templates = root.templates || [],
    template = templates[index] || {};
  const sections = {
    概览: {
      ...Object.fromEntries(
        Object.entries(root).filter(([k, v]) => k !== 'templates' && (!v || typeof v !== 'object')),
      ),
      ...Object.fromEntries(Object.entries(template).filter(([, v]) => !v || typeof v !== 'object')),
    },
  };
  for (const [k, v] of Object.entries(root))
    if (k !== 'templates' && v && typeof v === 'object') sections[msg('导出 · {0}', fieldLabel(k))] = v;
  for (const [k, v] of Object.entries(template)) if (v && typeof v === 'object') sections[fieldLabel(k)] = v;
  const current = Object.hasOwn(sections, tab) ? tab : '概览';
  return (
    <section className="template-preview">
      <div className="section-title">
        <h3>{msg('模板预览')}</h3>
        <Button type="button" onClick={() => setShowYaml((x) => !x)}>
          {msg(showYaml ? '查看表单' : '查看 YAML')}
        </Button>
      </div>
      {showYaml ? (
        <pre className="yaml-preview">{raw}</pre>
      ) : (
        <>
          {templates.length > 1 && (
            <Field label={msg('模板定义')}>
              <select
                value={index}
                onChange={(e) => {
                  setIndex(+e.target.value);
                  setTab('概览');
                }}
              >
                {templates.map((v, i) => (
                  <option key={i} value={i}>
                    {v.name || v.template}
                  </option>
                ))}
              </select>
            </Field>
          )}
          <div className="preview-tabs" role="tablist">
            {Object.keys(sections).map((k) => (
              <button
                type="button"
                role="tab"
                aria-selected={current === k}
                key={k}
                onClick={() => setTab(k)}
              >
                {k === '概览' ? msg(k) : k}
              </button>
            ))}
          </div>
          <div role="tabpanel">
            <ValueForm key={current + index} label={current} value={sections[current]} readOnly />
          </div>
        </>
      )}
    </section>
  );
}
export default function TemplateCatalog({ onLoad, onError, onUnauthorized }) {
  const [catalog, setCatalog] = useState({}),
    [version, setVersion] = useState('7'),
    [folder, setFolder] = useState('templates/'),
    [query, setQuery] = useState(''),
    [selected, setSelected] = useState(''),
    [preview, setPreview] = useState(null),
    [error, setError] = useFeedback(),
    [loading, setLoading] = useState(false);
  const request = useRef(null);
  useEffect(() => {
    const ctrl = new AbortController();
    let timer;
    async function poll() {
      try {
        setCatalog((await api('market', 'GET', undefined, { signal: ctrl.signal })) || {});
        setError('');
      } catch (e) {
        if (ctrl.signal.aborted) return;
        if (e.status === 401) {
          onUnauthorized?.();
          return;
        }
        setError(e.message);
      }
      if (!ctrl.signal.aborted) timer = setTimeout(poll, 15000);
    }
    poll();
    return () => {
      ctrl.abort();
      clearTimeout(timer);
      request.current?.abort();
    };
  }, []);
  const info = version === '5' ? compatibility : catalog[version];
  const entries = useMemo(() => {
    const dirs = new Set(),
      files = [];
    for (const path of info?.paths || []) {
      if (!path.startsWith(folder) || !matches(path, query)) continue;
      const rest = path.slice(folder.length),
        slash = rest.indexOf('/');
      if (query.trim() || slash < 0) files.push(path);
      else dirs.add(folder + rest.slice(0, slash + 1));
    }
    return { dirs: [...dirs].sort(), files };
  }, [info, folder, query]);
  function reset() {
    request.current?.abort();
    setSelected('');
    setPreview(null);
    setLoading(false);
    onLoad('');
    onError('');
  }
  async function choose(path) {
    reset();
    const ctrl = new AbortController();
    request.current = ctrl;
    setLoading(true);
    setSelected(path);
    try {
      const raw =
        version === '5'
          ? baseline
          : (
              await api('market-file?' + new URLSearchParams({ version, path }), 'GET', undefined, {
                signal: ctrl.signal,
              })
            ).content;
      const document = parse(raw, { maxAliasCount: 100 });
      if (!document || typeof document !== 'object') throw Error(msg('无法解析为模板表单'));
      if (!ctrl.signal.aborted) {
        const legacy = legacyCatalog.find(entry =>
          entry.agentMajor === version && (version === '5' || entry.github?.endsWith('/' + path)));
        const alias = legacy ? legacy.name + ' (Agent ' + version + '.x)' : '';
        setPreview({ raw, document, alias });
        if (document.zabbix_export) onLoad(legacy ? raw.replaceAll(legacy.name,alias) : raw);
        else onError('该文件是模板目录中的附属配置，仅供查看。');
      }
    } catch (e) {
      if (!ctrl.signal.aborted) {
        if (e.status === 401) onUnauthorized?.();
        onError(e.message);
      }
    } finally {
      if (!ctrl.signal.aborted) setLoading(false);
    }
  }
  return (
    <div className="market">
      <div className="market-filters">
        <Field label={msg('模板版本')}>
          <select
            value={version}
            onChange={(e) => {
              reset();
              setVersion(e.target.value);
              setFolder('templates/');
              setQuery('');
            }}
          >
            {[
              ['current', '上游主分支'],
              ['7', '7.0'],
              ['6', '6.0'],
              ['5', '5.x 兼容'],
            ].map(([v, label]) => (
              <option value={v} key={v}>
                {msg(label)}
              </option>
            ))}
          </select>
        </Field>
        <Field label={msg('搜索当前目录及子目录')}>
          <input
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder={msg('模板名称或路径')}
          />
        </Field>
      </div>
      <nav className="market-path" aria-label={msg('模板目录')}>
        {folder
          .split('/')
          .filter(Boolean)
          .map((p, i, parts) => (
            <button
              type="button"
              key={i}
              onClick={() => {
                reset();
                setFolder(parts.slice(0, i + 1).join('/') + '/');
              }}
            >
              {p} /
            </button>
          ))}
      </nav>
      <div className="market-files">
        {entries.dirs.map((d) => (
          <button
            type="button"
            key={d}
            onClick={() => {
              reset();
              setFolder(d);
            }}
          >
            ▸ {d.slice(folder.length)}
          </button>
        ))}
        {entries.files.map((p) => (
          <button type="button" key={p} aria-pressed={selected === p} onClick={() => choose(p)}>
            {p.slice(folder.length)}
          </button>
        ))}
        {!entries.dirs.length && !entries.files.length && (
          <small>{msg(info ? '没有匹配的模板' : '正在读取目录…')}</small>
        )}
      </div>
      <p className="market-sync" role="status">
        {error ||
          [
            msg(info?.state),
            msg(info?.branch),
            info?.revision?.slice(0, 9),
            info && msg('{0} 份文件', (info.paths || []).length),
            info?.checked &&
              !info.checked.startsWith('0001') &&
              msg('最近检查 {0}', new Date(info.checked).toLocaleString(currentLanguage())),
            info?.error,
          ]
            .filter(Boolean)
            .join(' · ')}
      </p>
      {loading && <p>{msg('正在解析模板…')}</p>}
      {preview?.alias && <p>{msg('导入名称：{0}', preview.alias)}</p>}
      {preview && <Preview key={selected} {...preview} />}
    </div>
  );
}
