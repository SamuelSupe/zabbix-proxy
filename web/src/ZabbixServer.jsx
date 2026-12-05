import useFeedback from './useFeedback.js';
import {currentLanguage, msg} from './i18n.js';
import React,{useEffect,useState} from 'react';
import {api,sameValue} from './api';
import {Button,Field,Notice,TokenField} from './ui';

export default function ZabbixServer({workspace,status,busy,onSave,onRefresh,onReview,onDirtyChange,onUnauthorized}){
 const [initial]=useState(()=>{const src=workspace.draft.document.zabbix_api||{};return {enabled:Boolean(workspace.draft.document.zabbix_api),url:src.url||'',token_file:src.token_file||'',hosts:Array.isArray(src.hosts)?src.hosts:[],interval:src.interval||'60s',sync_correlations:Boolean(src.sync_correlations)};});
 const [value,setValue]=useState(initial),[token,setToken]=useState(''),[hostsText,setHostsText]=useState(initial.hosts.join('\n'));
 const [query,setQuery]=useState(''),[testing,setTesting]=useState(false),[result,setResult]=useState(null),[error,setError]=useFeedback();
 const dirty=!sameValue(initial,value)||(value.enabled&&token!=='');
 const configuration=status?.configuration||workspace.configuration,active=configuration.zabbix_api;
 useEffect(()=>onDirtyChange(dirty),[dirty,onDirtyChange]);
 useEffect(()=>{setResult(null);setError('');},[value.url,value.token_file,token]);
 function update(key,next){setValue(current=>({...current,[key]:next}));}
 function select(host,checked){const next=checked?[...new Set([...value.hosts,host])]:value.hosts.filter(name=>name!==host);update('hosts',next);setHostsText(next.join('\n'));}
 async function test(){
  setTesting(true);setError('');
  try{const {enabled,...settings}=value;setResult(await api('zabbix-test','POST',{expected:workspace.draft.revision,zabbix:settings,content:token,query}));}
  catch(err){if(err.status===401)onUnauthorized?.();setError(err.message);setResult(null);}finally{setTesting(false);}
 }
 async function submit(event){
  event.preventDefault();setError('');
  if(value.enabled&&!value.hosts.length){setError("请选择至少一个要同步的主机。");return;}
  const settings=value.enabled?{url:value.url,token_file:value.token_file,hosts:[...new Set(value.hosts)].sort(),interval:value.interval,sync_correlations:Boolean(value.sync_correlations)}:null;
  await onSave(settings,value.enabled?token:'');
 }
 const date=value=>value?new Date(value).toLocaleString(currentLanguage()):msg("尚无记录");
 return <>
  {active&&<section className="dataway-current source-current"><div className="section-title"><div><strong>{configuration.last_error?msg("同步异常"):msg("同步已启用")}</strong><span className="muted-text">{msg(" · {0} 个主机 · {1}", (active.hosts||[]).length, active.url)}</span></div><Button type="button" disabled={busy||testing||dirty||workspace.draft.saved} title={dirty||workspace.draft.saved?msg("先处理当前更改，再同步"):undefined} onClick={onRefresh}>{msg("同步最新配置")}</Button></div>
   <details><summary>{msg("同步状态")}</summary><dl><dt>{msg("同步方式")}</dt><dd>{configuration.mode==='manual'?msg("检测到变更后，由你确认应用"):msg("通过检查的变更自动应用")}</dd><dt>{msg("最近检查")}</dt><dd>{date(configuration.last_validated)}</dd><dt>{msg("最近生效")}</dt><dd>{date(configuration.last_success)}</dd></dl></details>
  </section>}
  <form className="editor dataway-editor" onSubmit={submit} onInvalidCapture={event=>event.target.closest('details')?.setAttribute('open','')}>
   <div className="editor-body"><fieldset className="form-section" disabled={busy||testing}><legend>{msg("连接 Zabbix Server")}</legend>
    <label className="checkbox"><input type="checkbox" checked={value.enabled} onChange={e=>update('enabled',e.target.checked)}/>{msg("从 Zabbix Server 同步配置")}</label>
    {!value.enabled&&<p className="muted-text sync-intro">{msg("启用后，选择要同步的主机；主机关联的模板会一并读取。")}</p>}
    {value.enabled&&<><div className="form-grid sync-connection">
     <Field label={msg("Server 地址")}><input type="url" required placeholder="https://zabbix.example.com/zabbix" value={value.url} onChange={e=>update('url',e.target.value)}/></Field>
     <TokenField token={token} onTokenChange={setToken} file={value.token_file} onFileChange={next=>update('token_file',next)}/>
    </div><details className="settings-more"><summary>{msg("更多设置")}</summary><div className="form-grid"><Field label={msg("同步周期")} hint={msg("例如 60s、5m，至少 1s。")}><input required value={value.interval} onChange={e=>update('interval',e.target.value)}/></Field></div><label className="checkbox"><input type="checkbox" checked={Boolean(value.sync_correlations)} onChange={e=>update('sync_correlations',e.target.checked)}/>{msg("同步全局事件关联规则")}</label><p className="muted-text">{msg("需具有关联规则读取权限；规则仅处理网关管理范围内的问题。未勾选时仍可使用本地关联规则。")}</p><p className="muted-text">{msg("支持 6.0、7.0、7.4。可填写前端基础地址或完整 API 地址；本地显式配置优先。")}</p></details></>}
   </fieldset>
   {value.enabled&&<section className="dataway-test"><div className="section-title"><h3>{msg("同步主机 ")}<small>{msg("已选 {0} 个", value.hosts.length)}</small></h3></div>
    <div className="host-selection" aria-label={msg("已选主机")}>{value.hosts.length?value.hosts.map(host=><span className="host-chip" key={host}><span>{host}</span><button type="button" aria-label={msg("取消同步 {0}", host)} disabled={busy||testing} onClick={()=>select(host,false)}>×</button></span>):<span className="muted-text">{msg("连接后勾选要同步的主机。")}</span>}</div>
    <div className="host-search"><input aria-label={msg("搜索 Server 主机")} type="search" value={query} onChange={e=>setQuery(e.target.value)} onKeyDown={e=>{if(e.key==='Enter'){e.preventDefault();if(!busy&&!testing&&value.url&&(token||value.token_file))void test();}}} placeholder={msg("按主机名称搜索")}/><Button type="button" disabled={busy||testing||!value.url||(!token&&!value.token_file)} onClick={test}>{testing?msg("正在读取…"):result?msg("搜索"):msg("连接并读取主机")}</Button></div>
    {result&&<><p className="muted-text" role="status">{msg("Zabbix {0} · 找到 {1} 个主机{2}", result.version, result.hosts.length, result.truncated?msg("（最多显示 200 个，请缩小搜索范围）"):'')}</p><div className="table-scroll host-options"><table><thead><tr><th>{msg("同步")}</th><th>{msg("主机名称")}</th><th>{msg("显示名称")}</th><th>{msg("状态")}</th></tr></thead><tbody>{result.hosts.map(host=><tr key={host.hostid}><td><input type="checkbox" aria-label={msg("同步主机 {0}", host.host)} checked={value.hosts.includes(host.host)} disabled={busy||testing} onChange={e=>select(host.host,e.target.checked)}/></td><td className="mono">{host.host}</td><td>{host.name||'—'}</td><td>{host.status==='0'?msg("已启用"):msg("已禁用")}</td></tr>)}{!result.hosts.length&&<tr><td colSpan="4">{msg("没有匹配的主机，请调整搜索或检查 Token 权限。")}</td></tr>}</tbody></table></div></>}
    <details className="settings-more"><summary>{msg("手动填写主机名称")}</summary><Field label={msg("主机技术名称")} hint={msg("每行一个。搜索不会清空已选主机。")}><textarea rows={4} value={hostsText} disabled={busy||testing} onChange={e=>{setHostsText(e.target.value);update('hosts',[...new Set(e.target.value.split('\n').map(name=>name.trim()).filter(Boolean))]);}}/></Field></details>
   </section>}
   {!value.enabled&&initial.enabled&&<Notice>{msg("确认应用后停止同步；仅来自该 Server 的配置可能被移除，下一步会列出影响。")}</Notice>}
   {error&&<Notice error>{error}</Notice>}</div>
   <footer className="editor-footer"><span>{dirty?msg("下一步将检查配置并显示影响，确认后才生效。"):workspace.draft.saved?msg("有已保存的更改等待应用。"):msg("配置未修改。")}</span><div className="actions">{dirty&&<Button type="button" disabled={busy||testing} onClick={()=>{setValue(initial);setHostsText(initial.hosts.join('\n'));setToken('');setResult(null);setError('');}}>{msg("撤销修改")}</Button>}{!dirty&&workspace.draft.saved?<Button primary type="button" onClick={onReview} disabled={busy||testing}>{msg("查看更改")}</Button>:<Button primary type="submit" disabled={busy||testing||!dirty}>{busy?msg("正在检查…"):msg("保存并查看更改")}</Button>}</div></footer>
  </form>
 </>;
}
