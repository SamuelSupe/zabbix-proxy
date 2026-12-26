import useFeedback from './useFeedback.js';
import {msg} from './i18n.js';
import React, { useEffect, useState } from 'react';
import { api, sameValue } from './api';
import ProxyOperations from './ProxyOperations';
import { Button, Field } from './ui';

const defaults = { 文本: '', 数字: 0, 开关: false, 对象: {}, 列表: [] };
const groups = [
  [
    '监听与运行',
    {
      listen: '127.0.0.1:10051',
      admin: '127.0.0.1:10052',
      workers: 16,
      max_pending: 1000000,
      max_frame: 16777216,
      state_dir: 'var/state',
      reload_mode: 'manual',
      timezone: 'UTC',
      semantics_version: '',
    },
  ],
  [
    '连接与认证',
    { console: {}, zabbix_api: {}, zabbix_forward: {}, tls: {}, snmp_traps: {}, vault: {}, secret_macros: {} },
  ],
  [
    '采集与发现',
    {
      hosts: [],
      templates: [],
      imports: [],
      agent_availability: {},
      snmp_availability: {},
      host_objects: {},
      snmp_objects: {},
    },
  ],
  ['规则与变量', { correlations: [], macros: {}, regular_expressions: {} }],
];
const labels = {
  listen: 'Agent 监听地址',
  admin: '管理监听地址',
  workers: '工作并发数',
  max_pending: '队列容量',
  max_frame: '最大帧字节数',
  state_dir: '状态目录',
  reload_mode: '配置加载模式',
  timezone: '时区',
  console: '控制台',
  zabbix_forward: 'Zabbix Server 双写',
  hosts: '主机',
  templates: '模板',
  imports: '导入来源',
  macros: '宏',
  items: '检查项',
  discovery_rules: '发现规则',
  triggers: '触发器',
  description: '说明',
  name: '名称',
  version: '版本',
  template_groups: '模板组',
  dashboards: '仪表板',
  valuemaps: '值映射',
};
export const fieldLabel = (key) => Object.hasOwn(labels, key) ? msg(labels[key]) : key;
function AddValue({ array, onAdd, keys }) {
  const [name, setName] = useState(''),
    [type, setType] = useState('文本');
  return (
    <div className="add-field">
      {!array && (
        <input
          placeholder={msg('字段名')}
          aria-label={msg('新字段名')}
          value={name}
          onChange={(e) => setName(e.target.value)}
        />
      )}
      <select aria-label={msg('字段类型')} value={type} onChange={(e) => setType(e.target.value)}>
        {Object.keys(defaults).map((t) => (
          <option key={t} value={t}>{msg(t)}</option>
        ))}
      </select>
      <Button
        type="button"
        disabled={!array && (!name.trim() || keys.includes(name.trim()))}
        onClick={() => {
          onAdd(name.trim(), structuredClone(defaults[type]));
          setName('');
        }}
      >
        {msg(array ? '添加条目' : '添加字段')}
      </Button>
    </div>
  );
}
function Fold({ title, children }) {
  const [open, setOpen] = useState(false);
  return (
    <details onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>{title}</summary>
      {open && children}
    </details>
  );
}
export function ValueForm({ value, label, onChange, readOnly = false }) {
  const [limit, setLimit] = useState(25);
  const array = Array.isArray(value);
  if (value !== null && typeof value === 'object') {
    const keys = Object.keys(value);
    function set(key, val) {
      const next = array ? [...value] : { ...value };
      Object.defineProperty(next, key, { value: val, enumerable: true, writable: true, configurable: true });
      onChange(next);
    }
    function remove(key) {
      const next = array ? [...value] : { ...value };
      if (array) next.splice(Number(key), 1);
      else delete next[key];
      onChange(next);
    }
    return (
      <div className="resource-nested">
        {keys.slice(0, limit).map((key) => {
          const entry = value[key],
            title = array
              ? entry?.name || entry?.host || entry?.key || entry?.template || msg('条目 {0}', Number(key) + 1)
              : fieldLabel(key);
          const nested = entry !== null && typeof entry === 'object';
          return (
            <div key={key} className="resource-row">
              {nested ? (
                <Fold title={title + ' · ' + Object.keys(entry).length}>
                  <ValueForm
                    value={entry}
                    label={String(title)}
                    readOnly={readOnly}
                    onChange={(v) => set(key, v)}
                  />
                </Fold>
              ) : (
                <ValueForm
                  value={entry}
                  label={String(title)}
                  readOnly={readOnly}
                  onChange={(v) => set(key, v)}
                />
              )}
              {!readOnly && (
                <button
                  type="button"
                  className="text-button remove-field"
                  aria-label={msg('移除 {0}', title)}
                  onClick={() => remove(key)}
                >
                  {msg('移除')}
                </button>
              )}
            </div>
          );
        })}
        {keys.length > limit && (
          <Button type="button" onClick={() => setLimit((n) => n + 25)}>
            {msg('显示更多（余 {0}）', keys.length - limit)}
          </Button>
        )}
        {!readOnly && (
          <AddValue
            array={array}
            keys={keys}
            onAdd={(k, v) => (array ? onChange([...value, v]) : set(k, v))}
          />
        )}
        {readOnly && !keys.length && <small>{msg('空')}</small>}
      </div>
    );
  }
  if (typeof value === 'boolean')
    return (
      <label className="checkbox">
        <input
          disabled={readOnly}
          type="checkbox"
          checked={value}
          onChange={(e) => onChange(e.target.checked)}
        />
        {label}
      </label>
    );
  const number = typeof value === 'number';
  return (
    <Field label={label}>
      {typeof value === 'string' && value.includes('\n') ? (
        <textarea rows={3} readOnly={readOnly} value={value} onChange={(e) => onChange(e.target.value)} />
      ) : (
        <input
          type={number ? 'number' : 'text'}
          step={number ? 'any' : undefined}
          readOnly={readOnly}
          value={value ?? ''}
          onChange={(e) => onChange(number ? Number(e.target.value) : e.target.value)}
        />
      )}
    </Field>
  );
}
export default function ResourceForm({ document, onSave, onDirty, busy, action, onUnauthorized }) {
  const initialDoc = document && typeof document === 'object' && !Array.isArray(document) ? document : {};
  const [value, update] = useState(initialDoc);
  const [listeners, setListeners] = useState(null);
  const [settings, setSettings] = useState(null);
  const [listenerError, setListenerError] = useFeedback();

  useEffect(() => {
    const controller = new AbortController();
    api('listeners', 'GET', undefined, {signal: controller.signal})
      .then(model => {
        if (!controller.signal.aborted) {
          setListeners(model);
          setSettings(model.settings);
        }
      })
      .catch(error => {
        if (controller.signal.aborted) return;
        if (error.status === 401) {
          onUnauthorized?.();
          return;
        }
        setListenerError(error.message);
      });
    return () => controller.abort();
  }, []);

  const resourcesChanged = !sameValue(value, initialDoc);
  const listenersChanged = listeners !== null && !sameValue(settings, listeners.settings);
  const dirty = resourcesChanged || listenersChanged;
  useEffect(() => { onDirty(dirty); }, [dirty, onDirty]);

  function submit(event) {
    event.preventDefault();
    if (busy || !dirty) return;
    const message = resourcesChanged ? '草稿已保存，请确认应用以写入 YAML。' : '监听与自监控设置已保存。';
    action(async () => {
      if (listenersChanged) {
        const saved = await api('listeners', 'PUT', settings);
        setListeners(saved);
        setSettings(saved.settings);
      }
      if (resourcesChanged) {
        try {
          await onSave(value);
        } catch (error) {
          if (listenersChanged) error.message = msg('监听与自监控设置已保存。资源配置：{0}', error.message);
          throw error;
        }
      }
    }, message);
  }
  const known = new Set(groups.flatMap(([, fields]) => Object.keys(fields)));
  const extra = Object.fromEntries(Object.entries(value).filter(([key]) => !known.has(key) && key !== 'dataway'));
  return (
    <form className="source-form" onSubmit={submit}>
      <ProxyOperations model={listeners} settings={settings} saving={busy} dirty={dirty} onUnauthorized={onUnauthorized}
        onChange={(key, next) => setSettings(current => ({...current, [key]: next}))}/>
      {listenerError && <p role="alert">{listenerError}</p>}
      <div className="section-title">
        <h2>{msg('资源配置')}</h2>
        <Button primary type="submit" disabled={busy || !dirty}>
          {msg('保存并检查更改')}
        </Button>
      </div>
      {[...groups, ['其他配置', extra]].map(([title, fields]) => {
        const present = Object.keys(fields).filter((k) => Object.hasOwn(value, k)),
          missing = Object.keys(fields).filter(
            (k) => !Object.hasOwn(value, k) && !['vault', 'secret_macros'].includes(k),
          );
        return (
          <fieldset key={title} disabled={busy}>
            <legend>{msg(title)}</legend>
            {present.map((k) => (
              <div key={k} className="config-entry">
                <ValueForm
                  label={fieldLabel(k)}
                  value={value[k]}
                  readOnly={['vault', 'secret_macros', 'tls'].includes(k)}
                  onChange={(v) => update({ ...value, [k]: v })}
                />
                {typeof value[k] === 'object' && (
                  <small className="config-key">
                    {fieldLabel(k)} · {k}
                  </small>
                )}
                {!['vault', 'secret_macros', 'tls'].includes(k) && (
                  <button
                    type="button"
                    className="text-button"
                    onClick={() => {
                      const next = { ...value };
                      delete next[k];
                      update(next);
                    }}
                  >
                    {msg('移除 {0}', fieldLabel(k))}
                  </button>
                )}
              </div>
            ))}
            {missing.length > 0 && (
              <select
                aria-label={msg('添加{0}字段', msg(title))}
                value=""
                onChange={(e) =>
                  update({ ...value, [e.target.value]: structuredClone(fields[e.target.value]) })
                }
              >
                <option value="">{msg('添加配置项…')}</option>
                {missing.map((k) => (
                  <option key={k} value={k}>
                    {fieldLabel(k)}
                  </option>
                ))}
              </select>
            )}
            {title === '其他配置' && (
              <AddValue keys={Object.keys(value)} onAdd={(k, v) => update({ ...value, [k]: v })} />
            )}
          </fieldset>
        );
      })}
    </form>
  );
}
