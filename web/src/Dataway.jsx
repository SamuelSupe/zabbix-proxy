import React, {useEffect, useState} from 'react';
import {api, sameValue} from './api';
import {Button, Field, Notice, TokenField} from './ui';
import {diagnostic, msg} from './i18n.js';

function Destination({name, enabled, onToggle, hint, children}) {
  return <fieldset className="form-section">
    <legend>{name}</legend>
    <label className="checkbox"><input type="checkbox" checked={enabled} onChange={e=>onToggle(e.target.checked)}/>{msg("启用")} {name}</label>
    <p className="muted-text"><small>{msg(hint)}</small></p>
    {enabled && children}
  </fieldset>;
}

export default function Dataway({workspace,busy,onSave,onDirtyChange,onUnauthorized}) {
  const [initial] = useState(()=>{
    const saved = workspace.draft.document.dataway || {};
    return {url:'', token_file:'', batch:500, disabled:false,...saved,
      prometheus:{enabled:false,url:'',token_file:'',...saved.prometheus},
      zabbix_server:{enabled:false,address:'',...saved.zabbix_server}};
  });
  const [value,setValue]=useState(initial);
  const [token,setToken]=useState(''), [promToken,setPromToken]=useState('');
  const [testing,setTesting]=useState(false),[results,setResults]=useState(null),[error,setError]=useState('');
  const dirty=!sameValue(initial,value)||!!token||!!promToken;
  useEffect(()=>onDirtyChange(dirty),[dirty,onDirtyChange]);
  useEffect(()=>{setResults(null);setError('');},[value.url,value.token_file,token]);
  const patch=fields=>setValue(old=>({...old,...fields}));
  const target=(key,fields)=>setValue(old=>({...old,[key]:{...old[key],...fields}}));
  async function test() {
    setError('');setResults(null);setTesting(true);
    try {
      const {url,token_file,batch}=value;
      setResults(await api('dataway-test','POST',{expected:workspace.draft.revision,dataway:{url,token_file,batch},content:token}));
    } catch(e) { if(e.status===401)onUnauthorized?.();setError(e.message); }
    finally {setTesting(false);}
  }
  function submit(event){
    event.preventDefault();
    const retarget=value.url!==initial.url || value.token_file!==initial.token_file || !!token ||
      (!!initial.prometheus.url && value.prometheus.url!==initial.prometheus.url) ||
      value.prometheus.token_file!==initial.prometheus.token_file || !!promToken ||
      (!!initial.zabbix_server.address && value.zabbix_server.address!==initial.zabbix_server.address);
    onSave(value,token,promToken,retarget);
  }
  return <form className="editor dataway-editor" onSubmit={submit}>
    <fieldset disabled={busy||testing} className="editor-body target-list">
      <Destination name="Dataway" enabled={!value.disabled} onToggle={v=>patch({disabled:!v})}
        hint="转发指标、监控规则定义、规则事件、日志和对象数据。规则定义以对象形式上报。">
        <div className="form-grid">
          <Field label={msg("Dataway 地址")}><input type="url" required placeholder="https://dataway.example.com" value={value.url} onChange={e=>patch({url:e.target.value})}/></Field>
          <TokenField token={token} onTokenChange={setToken} file={value.token_file} onFileChange={token_file=>patch({token_file})}/>
          <Field label={msg("每批最大条数")}><input type="number" min="1" required value={value.batch} onChange={e=>patch({batch:Number(e.target.value)})}/></Field>
        </div>
        <Button type="button" onClick={test}>{testing?msg("正在测试…"):msg("发送 Dataway 测试数据")}</Button>
        {error&&<Notice error>{error}</Notice>}
        {results&&<ul>{results.map(r=><li key={r.category}>{r.category} · {r.accepted?msg("已接收"):diagnostic(r.error)||msg("未确认接收")}</li>)}</ul>}
      </Destination>
      <Destination name="Prometheus" enabled={value.prometheus.enabled} onToggle={enabled=>target('prometheus',{enabled})}
        hint="仅转发数值指标，保留标签，使用 Prometheus Remote Write。">
        <div className="form-grid">
          <Field label={msg("Remote Write 写入地址")}><input type="url" required placeholder="https://prometheus.example.com/api/v1/write" value={value.prometheus.url} onChange={e=>target('prometheus',{url:e.target.value})}/></Field>
          <TokenField optional label={msg("Bearer Token（可选）")} token={promToken} onTokenChange={setPromToken} file={value.prometheus.token_file} onFileChange={token_file=>target('prometheus',{token_file})}/>
        </div>
      </Destination>
      <Destination name="Zabbix Server" enabled={value.zabbix_server.enabled} onToggle={enabled=>target('zabbix_server',{enabled})}
        hint="仅转发数值指标，使用 Zabbix Sender。接收端需为对应主机配置同名 Trapper 检查项。">
        <Field label={msg("Zabbix Server 地址与端口")} hint={msg("原样发送主机、item key、数值和时间戳。HTTP Stream 只有 itemid 时，需要同步来源 Server 的检查项以取得原始 key。")}>
          <input required placeholder="zabbix.example.com:10051" value={value.zabbix_server.address} onChange={e=>target('zabbix_server',{address:e.target.value})}/>
        </Field>
      </Destination>
    </fieldset>
    <footer className="editor-footer"><small>{!value.disabled||value.prometheus.enabled||value.zabbix_server.enabled?msg("同一条指标会发送到每个已启用的目标。"):msg("全部关闭后，新数据停止转发。")}</small>
      <Button type="submit" primary disabled={!dirty||busy||testing}>{busy?msg("正在保存…"):msg("保存并生效")}</Button></footer>
  </form>;
}
