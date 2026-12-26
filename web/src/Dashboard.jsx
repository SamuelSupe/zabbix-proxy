import useFeedback from './useFeedback.js';
import {currentLanguage, msg} from './i18n.js';
import React, { useEffect, useState } from 'react';
import { api } from './api';
const metric = (key) => (s) => s.values[key] ?? null;
const rate = (key) => (s, p) =>
  p && s.time > p.time && s.values[key] >= p.values[key]
    ? ((s.values[key] - p.values[key]) * 1000) / (s.time - p.time)
    : null;
const ratio = (part, total) => (s) =>
  s.values[total] > 0 ? 100 * (1 - s.values[part] / s.values[total]) : null;
function cpu(s, p) {
  const keys = Object.keys(s.values).filter((k) => /^host_cpu_.*_ticks_total$/.test(k));
  if (!p || !keys.length) return null;
  const delta = (k) => s.values[k] - p.values[k];
  const total = keys.reduce((a, k) => a + delta(k), 0);
  return total > 0
    ? 100 * (1 - (delta('host_cpu_idle_ticks_total') + delta('host_cpu_iowait_ticks_total')) / total)
    : null;
}
const charts = [
  ['Stream 接收', '点/s', rate('stream_values_accepted_total'), '#2773b7'],
  ['并发拒绝', '次/s', rate('stream_requests_rejected_total'), '#a85e20'],
  ['正在处理的 Stream 请求', '个', metric('stream_requests_active'), '#526cb2'],
  ['主机 CPU 使用率', '%', cpu, '#007e76'],
  ['主机内存使用率', '%', ratio('host_memory_available_bytes', 'host_memory_total_bytes'), '#596bc0'],
  ['状态盘使用率', '%', ratio('state_disk_available_bytes', 'state_disk_total_bytes'), '#945c99'],
];
const format = (n) => (Number.isFinite(n) ? n.toLocaleString(undefined, { maximumFractionDigits: 2 }) : '—');
const destinations = [
  {key: 'dataway', name: 'Dataway', color: '#00796f'},
  {key: 'prometheus', name: 'Prometheus', color: '#aa4c1a', dash: '7 3'},
  {key: 'zabbix_server', name: 'Zabbix Server', color: '#4956a8', dash: '2 3'},
];
const deliveryCharts = [
  {label: '投递错误', unit: '次/s', key: name => name + '_delivery_errors_total', counter: true},
  {label: '待投递', unit: '点', key: name => 'outbox_' + name},
  {label: '成功转发', unit: '点/s', key: name => name + '_forwarded_points_total', counter: true},
  {label: '失败队列', unit: '点', key: name => 'failed_' + name},
];

function Trend({label, samples, series}) {
  const max = Math.max(1, ...series.flatMap(s => s.values.filter(Number.isFinite)));
  const first = samples[0]?.time ?? 0;
  const span = Math.max(1, (samples.at(-1)?.time ?? first) - first);
  const x = i => 2 + 296 * (samples[i].time - first) / span;
  const y = value => 62 - 54 * value / max;
  return <svg viewBox="0 0 300 68" preserveAspectRatio="none" role="img" aria-label={msg('{0}趋势', label)}>
    <path d="M0 62H300 M0 35H300 M0 8H300" stroke="#e1e7eb" fill="none" />
    {series.map(({name, color, dash, values}) => {
      const path = values.map((n, i) => {
        if (!Number.isFinite(n)) return '';
        const command = Number.isFinite(values[i - 1]) ? 'L' : 'M';
        return command + x(i).toFixed(1) + ' ' + y(n).toFixed(1);
      }).join(' ');
      const last = values.at(-1);
      return <g key={name}><title>{name}</title>
        <path d={path} stroke={color} strokeDasharray={dash} strokeWidth="2.5" vectorEffect="non-scaling-stroke" fill="none"/>
        {Number.isFinite(last) && <circle cx={x(values.length - 1)} cy={y(last)} r="2" fill={color}/>}
      </g>;
    })}
  </svg>;
}

function Chart({spec: [label, unit, read, color], samples}) {
  const values = samples.map((s, i) => read(s, samples[i - 1]));
  return <article className="metric-card">
    <h3>{msg(label)}</h3>
    <strong>{format(values.at(-1))}</strong> <small>{msg(unit)}</small>
    <Trend label={msg(label)} samples={samples} series={[{name: msg(label), values, color}]}/>
  </article>;
}

function DeliveryChart({spec, samples}) {
  const latest = samples.at(-1)?.values || {};
  const series = destinations.map(target => {
    const key = spec.key(target.key);
    const read = spec.counter ? rate(key) : metric(key);
    return {...target, total: latest[key], values: samples.map((s, i) => read(s, samples[i - 1]))};
  });
  return <article className="metric-card delivery-card">
    <header><h3>{msg(spec.label)}</h3><small>{msg(spec.unit)}</small></header>
    <Trend label={msg(spec.label)} samples={samples} series={series}/>
    <ul>{series.map(target => <li key={target.key}>
      <span className="channel-key"><svg width="20" height="6" aria-hidden="true"><path d="M0 3h20" stroke={target.color} strokeWidth="3" strokeDasharray={target.dash}/></svg>{target.name}
        {latest[target.key + '_delivery_enabled'] === 0 && <small>{msg('已停用')}</small>}
      </span>
      <span className="channel-values"><b>{format(target.values.at(-1))}</b>
        {spec.counter && <small>{msg('累计 {0}', format(target.total))}</small>}
      </span>
    </li>)}</ul>
  </article>;
}
export default function Dashboard({onUnauthorized}) {
  const [samples, setSamples] = useState([]),
    [error, setError] = useFeedback(),
    [minutes, setMinutes] = useState(15),
    [filter, setFilter] = useState(''),
    [detail, setDetail] = useState('');
  useEffect(() => {
    const ctrl = new AbortController();
    let timer;
    async function poll() {
      try {
        const data = await api('dashboard', 'GET', undefined, { signal: ctrl.signal });
        if (!ctrl.signal.aborted) {
          setSamples(Array.isArray(data) ? data : []);
          setError('');
        }
      } catch (e) {
        if (ctrl.signal.aborted) return;
        if (e.status === 401) {
          onUnauthorized?.();
          return;
        }
        setError(e.message);
      }
      if (!ctrl.signal.aborted) timer = setTimeout(poll, 5000);
    }
    poll();
    return () => {
      ctrl.abort();
      clearTimeout(timer);
    };
  }, []);
  const list = Array.isArray(samples) ? samples : [],
    last = list.at(-1),
    values = last?.values || {},
    shown = last ? list.filter((s) => last.time - s.time <= minutes * 60000) : [];
  return (
    <section className="dashboard">
      <div className="section-title">
        <span>{error || (!last ? msg('等待采样') : msg('最近采样 {0}', new Date(last.time).toLocaleTimeString(currentLanguage())))}</span>
        <select aria-label={msg('时间范围')} value={minutes} onChange={(e) => setMinutes(+e.target.value)}>
          {[1, 5, 15].map((m) => (
            <option key={m} value={m}>
              {msg('最近 {0} 分钟', m)}
            </option>
          ))}
        </select>
      </div>
      <section><h2>{msg('投递健康')}</h2><div className="metric-grid delivery-grid">
        {deliveryCharts.map(spec => <DeliveryChart key={spec.label} spec={spec} samples={shown}/>)}
      </div></section>
      {['接收负载', '主机资源'].map((title, i) => (
        <section key={title}>
          <h2>{msg(title)}</h2>
          <div className="metric-grid">
            {charts.slice(i * 3, i * 3 + 3).map((spec) => (
              <Chart key={spec[0]} spec={spec} samples={shown} />
            ))}
          </div>
        </section>
      ))}
      <h2>{msg('全部指标')}</h2>
      {detail && (
        <div className="metric-detail">
          <Chart
            spec={[
              detail,
              detail.endsWith('_total') ? '每秒增量' : '当前值',
              detail.endsWith('_total') ? rate(detail) : metric(detail),
              '#2773b7',
            ]}
            samples={shown}
          />
        </div>
      )}
      <input
        type="search"
        placeholder={msg('筛选指标名')}
        aria-label={msg('筛选指标名')}
        value={filter}
        onChange={(e) => setFilter(e.target.value)}
      />
      <table>
        <thead>
          <tr>
            <th>{msg('Prometheus 指标')}</th>
            <th>{msg('当前值')}</th>
          </tr>
        </thead>
        <tbody>
          {Object.keys(values)
            .sort()
            .filter((k) => ('zabbix_proxy_' + k).includes(filter))
            .map((k) => (
              <tr key={k}>
                <td>
                  <button className="text-button mono" type="button" onClick={() => setDetail(k)}>
                    zabbix_proxy_{k}
                  </button>
                </td>
                <td>{format(values[k])}</td>
              </tr>
            ))}
        </tbody>
      </table>
    </section>
  );
}
