import useFeedback from './useFeedback.js';
import {msg} from './i18n.js';
import React, {useState} from 'react';
import {api} from './api';
import {Button, Field} from './ui';

const fields = [
  {key: 'agent', label: 'Agent TCP 监听地址'},
  {key: 'admin', label: '控制台与 Prometheus 监听地址'},
  {key: 'stream', label: 'HTTP Stream 监听地址（留空关闭）'},
  {key: 'agent_workers', label: 'Agent 处理并发数', max: 1024},
  {key: 'http_workers', label: '每个 HTTP 服务的请求并发数', max: 256},
];

export default function ProxyOperations({model, settings, onChange, saving, dirty, onUnauthorized}) {
  const [busy, setBusy] = useState(false);
  const [feedback, setFeedback] = useFeedback();

  async function uploadLogs() {
    setBusy(true);
    try {
      const result = await api('upload-logs', 'POST', {});
      setFeedback(() => msg('已将最近 {0} 条进程日志加入 Dataway 日志投递队列。', result.queued));
    } catch (error) {
      if (error.status === 401) onUnauthorized?.();
      setFeedback(error.message);
    } finally {
      setBusy(false);
    }
  }

  return <section className="editor">
    <div className="section-title"><h2>{msg('监听端口与 Proxy 自监控')}</h2></div>
    {settings && <fieldset disabled={busy || saving} className="form-section">
        <div className="form-grid">
          {fields.map(({key, label, max}) => <Field key={key} label={msg(label)}>
            <input disabled={!model?.standalone && key.startsWith('agent')}
              type={max ? 'number' : 'text'} required={key !== 'stream'}
              min={max ? 1 : undefined} max={max} value={settings[key] ?? ''}
              onChange={event => onChange(key, max ? (event.target.value === '' ? '' : Number(event.target.value)) : event.target.value)}/>
          </Field>)}
          {settings.stream_token && <Field label="Zabbix Connector Bearer Token">
            <input type="password" readOnly value={settings.stream_token} onFocus={event => event.target.select()}/>
          </Field>}
        </div>
        <p>{msg('Connector 选择数值型 Item values，路径为 /v1/history。端口和并发设置在 Proxy 重启后生效。')}</p>
        <label><input type="checkbox" checked={Boolean(settings.report)}
          onChange={event => onChange('report', event.target.checked)}/> {msg('每分钟将 Proxy 自监控指标发送到已启用的 Dataway 和 Prometheus')}</label>
        {model?.standalone && <label><input type="checkbox" checked={Boolean(settings.report_logs)}
          onChange={event => onChange('report_logs', event.target.checked)}/> {msg('持续上报新增 Proxy 日志（每分钟）')}</label>}
        <div className="form-actions">
          {model?.standalone && <Button type="button" onClick={uploadLogs}>{msg('上传最近日志到观测云')}</Button>}
        </div>
      </fieldset>}
    {model?.restart_required && <div className="actions">{msg('监听配置等待重启生效。')}{model.standalone&&<Button type="button" disabled={busy || saving || dirty} onClick={async()=>{
      if(!window.confirm(msg('重启应用并启用已保存的监听设置？')))return;
      setBusy(true);
      try{await api('restart-listeners','POST',{});setFeedback('重启请求已接受，请使用生效的管理地址重新打开控制台。')}
      catch(error){if(error.status===401)onUnauthorized?.();setFeedback(error.message)}
      finally{setBusy(false)}
    }}>{msg('重启应用')}</Button>}</div>}
    <p role="status">{feedback}</p>
  </section>;
}
