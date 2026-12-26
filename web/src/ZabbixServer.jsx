import useFeedback from './useFeedback.js';
import {currentLanguage, diagnostic, msg} from './i18n.js';
import React,{useEffect,useRef,useState} from 'react';
import {api,buildForwardPayload,hasAgent,initialForwardConfig,sameValue,submitForwardConfig} from './api';
import {Button,Field,Notice,TokenField} from './ui';

export default function ZabbixServer({workspace,status,busy,onSave,onRefresh,onReview,onDirtyChange,onUnauthorized}){
 const [initial]=useState(()=>{const doc=workspace.draft?.document||{};const src=doc.zabbix_api||{};return {enabled:Boolean(doc.zabbix_api),url:src.url||'',token_file:src.token_file||'',hosts:Array.isArray(src.hosts)?src.hosts:[],interval:src.interval||'60s',sync_correlations:Boolean(src.sync_correlations)};});
 const [initialFwd]=useState(()=>initialForwardConfig(workspace.draft?.document));
 const [value,setValue]=useState(initial),[token,setToken]=useState(''),[hostsText,setHostsText]=useState(initial.hosts.join('\n'));
 const [forward,setForward]=useState(initialFwd),[forwardHostsText,setForwardHostsText]=useState(initialFwd.hosts.join('\n'));
 const [query,setQuery]=useState(''),[testing,setTesting]=useState(false),[result,setResult]=useState(null),[error,setError]=useFeedback();
 const [probing,setProbing]=useState(false),[probeResult,setProbeResult]=useState(null),[probeError,setProbeError]=useFeedback();
 const forwardRef=useRef(null);
 const probeHosts=forward.hosts.length?forward.hosts:(workspace.effective?.hosts||[]).filter(h=>h.enabled!==false&&hasAgent(h)).map(h=>h.host);
 const [probeHost,setProbeHost]=useState(()=>probeHosts[0]||'');
 const effectiveProbeHost=probeHosts.includes(probeHost)?probeHost:(probeHosts[0]||'');
 const apiDirty=!sameValue(initial,value)||(value.enabled&&token!=='');
 const forwardDirty=!sameValue(initialFwd,forward);
 const dirty=apiDirty||forwardDirty;
 const configuration=status?.configuration||workspace.configuration,active=configuration.zabbix_api,activeForward=status?.zabbix_forward||configuration.zabbix_forward;
 const heartbeatEnabled=activeForward?.forward_heartbeat!==false&&configuration.zabbix_forward?.forward_heartbeat!==false;
 useEffect(()=>onDirtyChange(dirty),[dirty,onDirtyChange]);
 useEffect(()=>{setResult(null);setError('');},[value.url,value.token_file,token]);
 useEffect(()=>{setProbeResult(null);setProbeError('');},[forward.address,forward.tls_mode,forward.psk_identity,forward.psk_file,forward.timeout,effectiveProbeHost]);
 function update(key,next){setValue(current=>({...current,[key]:next}));}
 function updateForward(key,next){setForward(current=>({...current,[key]:next}));}
 function select(host,checked){const next=checked?[...new Set([...value.hosts,host])]:value.hosts.filter(name=>name!==host);update('hosts',next);setHostsText(next.join('\n'));}
 async function test(){
  setTesting(true);setError('');
  try{const {enabled,...settings}=value;setResult(await api('zabbix-test','POST',{expected:workspace.draft.revision,zabbix:settings,content:token,query}));}
  catch(err){if(err.status===401)onUnauthorized?.();setError(err.message);setResult(null);}finally{setTesting(false);}
 }
 async function testForward(){
  if(forwardRef.current){
   for(const el of forwardRef.current.querySelectorAll('input,select,textarea')){
    if(!el.checkValidity()){el.closest('details')?.setAttribute('open','');el.reportValidity();return;}
   }
  }
  setProbing(true);setProbeError('');setProbeResult(null);
  try{
   const body={expected:workspace.draft.revision,zabbix_forward:buildForwardPayload(forward)};
   if(forward.tls_mode==='host'&&effectiveProbeHost)body.host=effectiveProbeHost;
   setProbeResult(await api('zabbix-forward-test','POST',body));
  }
  catch(err){if(err.status===401)onUnauthorized?.();setProbeError(err.message);setProbeResult(null);}finally{setProbing(false);}
 }
 async function submit(event){
  event.preventDefault();setError('');setProbeError('');
  if(apiDirty&&value.enabled&&!value.hosts.length){setError("请选择至少一个要同步的主机。");return;}
  if(forward.enabled&&!forward.address.trim()){setError("请填写双写目标 Zabbix Server 地址（host:port）。");return;}
  const settings=value.enabled?{url:value.url,token_file:value.token_file,hosts:[...new Set(value.hosts)].sort(),interval:value.interval,sync_correlations:Boolean(value.sync_correlations)}:null;
  const fwd=submitForwardConfig(forward,initialFwd);
  await onSave(settings,value.enabled?token:'',{updateZabbix:apiDirty,updateForward:forwardDirty,forward:fwd});
 }
 const date=value=>value?new Date(value).toLocaleString(currentLanguage()):msg("尚无记录");
 const working=busy||testing||probing;
 return <>
  {active&&<section className="dataway-current source-current"><div className="section-title"><div><strong>{configuration.last_error?msg("同步异常"):msg("同步已启用")}</strong><span className="muted-text">{msg(" · {0} 个主机 · {1}", (active.hosts||[]).length, active.url)}</span></div><Button type="button" disabled={working||dirty||workspace.draft.saved} title={dirty||workspace.draft.saved?msg("先处理当前更改，再同步"):undefined} onClick={onRefresh}>{msg("同步最新配置")}</Button></div>
   <details><summary>{msg("同步状态")}</summary><dl><dt>{msg("同步方式")}</dt><dd>{configuration.mode==='manual'?msg("检测到变更后，由你确认应用"):msg("通过检查的变更自动应用")}</dd><dt>{msg("最近检查")}</dt><dd>{date(configuration.last_validated)}</dd><dt>{msg("最近生效")}</dt><dd>{date(configuration.last_success)}</dd></dl></details>
  </section>}
  {activeForward?.enabled&&<section className="dataway-current source-current"><div className="section-title"><div><strong>{activeForward.last_error?msg("双写异常"):msg("双写已启用")}</strong><span className="muted-text">{msg(" · {0} · 已转发 {1} · 排队 {2} · 丢弃 {3}", activeForward.address, activeForward.sent||0, activeForward.queued||0, activeForward.dropped||0)}</span></div></div>
   <details><summary>{msg("双写状态")}</summary><dl><dt>{msg("传输模式")}</dt><dd>{{unencrypted:msg("明文"),host:msg("跟随主机"),psk:'TLS-PSK',cert:msg("证书")}[activeForward.tls_mode]||activeForward.tls_mode||msg("明文")}</dd><dt>{msg("已转发 / 服务端拒绝")}</dt><dd>{msg("{0} / {1}", activeForward.sent||0, activeForward.rejected||0)}</dd><dt>{msg("丢弃 / 失败 / 错误")}</dt><dd>{msg("{0} / {1} / {2}", activeForward.dropped||0, activeForward.failed||0, activeForward.errors||0)}</dd><dt>{msg("心跳转发")}</dt><dd>{!heartbeatEnabled?msg("停用"):activeForward.heartbeat_unsupported?msg("目标 Server 不支持心跳，已自动停用"):msg("已发送 {0} 次", activeForward.heartbeats_sent||0)}</dd><dt>{msg("最近成功")}</dt><dd>{date(activeForward.last_success)}</dd></dl>{activeForward.last_error&&<Notice error>{diagnostic(activeForward.last_error)}</Notice>}</details>
  </section>}
  <form className="editor dataway-editor" onSubmit={submit} onInvalidCapture={event=>event.target.closest('details')?.setAttribute('open','')}>
   <div className="editor-body">
    <fieldset className="form-section" disabled={working}><legend>{msg("连接 Zabbix Server")}</legend>
     <label className="checkbox"><input type="checkbox" checked={value.enabled} onChange={e=>update('enabled',e.target.checked)}/>{msg("从 Zabbix Server 同步配置")}</label>
     {!value.enabled&&<p className="muted-text sync-intro">{msg("启用后，选择要同步的主机；主机关联的模板会一并读取。")}</p>}
     {value.enabled&&<><div className="form-grid sync-connection">
      <Field label={msg("Server 地址")}><input type="url" required placeholder="https://zabbix.example.com/zabbix" value={value.url} onChange={e=>update('url',e.target.value)}/></Field>
      <TokenField token={token} onTokenChange={setToken} file={value.token_file} onFileChange={next=>update('token_file',next)}/>
     </div><details className="settings-more"><summary>{msg("更多设置")}</summary><div className="form-grid"><Field label={msg("同步周期")} hint={msg("例如 60s、5m，至少 1s。")}><input required value={value.interval} onChange={e=>update('interval',e.target.value)}/></Field></div><label className="checkbox"><input type="checkbox" checked={Boolean(value.sync_correlations)} onChange={e=>update('sync_correlations',e.target.checked)}/>{msg("同步全局事件关联规则")}</label><p className="muted-text">{msg("需具有关联规则读取权限；规则仅处理网关管理范围内的问题。未勾选时仍可使用本地关联规则。")}</p><p className="muted-text">{msg("支持 6.0、7.0、7.4。可填写前端基础地址或完整 API 地址；本地显式配置优先。")}</p></details></>}
    </fieldset>
    {value.enabled&&<section className="dataway-test"><div className="section-title"><h3>{msg("同步主机 ")}<small>{msg("已选 {0} 个", value.hosts.length)}</small></h3></div>
     <div className="host-selection" aria-label={msg("已选主机")}>{value.hosts.length?value.hosts.map(host=><span className="host-chip" key={host}><span>{host}</span><button type="button" aria-label={msg("取消同步 {0}", host)} disabled={working} onClick={()=>select(host,false)}>×</button></span>):<span className="muted-text">{msg("连接后勾选要同步的主机。")}</span>}</div>
     <div className="host-search"><input aria-label={msg("搜索 Server 主机")} type="search" value={query} onChange={e=>setQuery(e.target.value)} onKeyDown={e=>{if(e.key==='Enter'){e.preventDefault();if(!working&&value.url&&(token||value.token_file))void test();}}} placeholder={msg("按主机名称搜索")}/><Button type="button" disabled={working||!value.url||(!token&&!value.token_file)} onClick={test}>{testing?msg("正在读取…"):result?msg("搜索"):msg("连接并读取主机")}</Button></div>
     {result&&<><p className="muted-text" role="status">{msg("Zabbix {0} · 找到 {1} 个主机{2}", result.version, result.hosts.length, result.truncated?msg("（最多显示 200 个，请缩小搜索范围）"):'')}</p><div className="table-scroll host-options"><table><thead><tr><th>{msg("同步")}</th><th>{msg("主机名称")}</th><th>{msg("显示名称")}</th><th>{msg("状态")}</th></tr></thead><tbody>{result.hosts.map(host=><tr key={host.hostid}><td><input type="checkbox" aria-label={msg("同步主机 {0}", host.host)} checked={value.hosts.includes(host.host)} disabled={working} onChange={e=>select(host.host,e.target.checked)}/></td><td className="mono">{host.host}</td><td>{host.name||'—'}</td><td>{host.status==='0'?msg("已启用"):msg("已禁用")}</td></tr>)}{!result.hosts.length&&<tr><td colSpan="4">{msg("没有匹配的主机，请调整搜索或检查 Token 权限。")}</td></tr>}</tbody></table></div></>}
     <details className="settings-more"><summary>{msg("手动填写主机名称")}</summary><Field label={msg("主机技术名称")} hint={msg("每行一个。搜索不会清空已选主机。")}><textarea rows={4} value={hostsText} disabled={working} onChange={e=>{setHostsText(e.target.value);update('hosts',[...new Set(e.target.value.split('\n').map(name=>name.trim()).filter(Boolean))]);}}/></Field></details>
    </section>}
    <fieldset ref={forwardRef} className="form-section" disabled={working}><legend>{msg("双写回 Zabbix Server（试运行）")}</legend>
     <label className="checkbox"><input type="checkbox" checked={forward.enabled} onChange={e=>updateForward('enabled',e.target.checked)}/>{msg("启用双写回 Zabbix Server")}</label>
     <p className="muted-text sync-intro">{msg("试运行阶段可将已确认的 Active Agent 数据与心跳异步转发回原 Zabbix Server，无需改造原 Server 主机归属；独立内存队列，异常时不影响 DataWay 主链路和采集响应。")}</p>
     {forward.enabled&&<>
      <div className="host-search">
       <input aria-label={msg("双写目标地址")} required placeholder="192.168.1.10:10051" value={forward.address} onChange={e=>updateForward('address',e.target.value)}/>
       <Button type="button" disabled={working||!forward.address.trim()} onClick={testForward}>{probing?msg("正在测试…"):msg("测试连通性")}</Button>
      </div>
      {probeResult&&<p className="muted-text" role="status">{msg("已连通 {0}（{1} ms，协议响应：{2}）", probeResult.address, probeResult.latency_ms, probeResult.response)}</p>}
      {probeError&&<Notice error>{probeError}</Notice>}
      <details className="settings-more"><summary>{msg("更多设置")}</summary>
       <div className="form-grid">
        <Field label={msg("传输安全模式")}><select value={forward.tls_mode} onChange={e=>updateForward('tls_mode',e.target.value)}><option value="unencrypted">{msg("明文")}</option><option value="host">{msg("跟随主机 TLS 配置")}</option><option value="psk">TLS-PSK</option><option value="cert">{msg("证书（使用全局 TLS）")}</option></select></Field>
        {forward.tls_mode==='host'&&probeHosts.length>0&&<Field label={msg("探测测试主机")}><select value={effectiveProbeHost} onChange={e=>setProbeHost(e.target.value)}>{probeHosts.map(h=><option key={h} value={h}>{h}</option>)}</select></Field>}
        <Field label={msg("连接超时")} hint={msg("1s–60s，默认 5s。")}><input required value={forward.timeout} onChange={e=>updateForward('timeout',e.target.value)}/></Field>
        <Field label={msg("内存队列上限")} hint={msg("100–1000000，满队淘汰最旧。")}><input type="number" required min="100" max="1000000" step="1" value={forward.max_queue} onChange={e=>updateForward('max_queue',e.target.value===''?'':Number(e.target.value))}/></Field>
        <Field label={msg("每批最大条数")} hint={msg("1–10000，默认 250。")}><input type="number" required min="1" max="10000" step="1" value={forward.batch} onChange={e=>updateForward('batch',e.target.value===''?'':Number(e.target.value))}/></Field>
        <Field label={msg("并发工作线程")} hint={msg("1–64，默认 4。")}><input type="number" required min="1" max="64" step="1" value={forward.workers} onChange={e=>updateForward('workers',e.target.value===''?'':Number(e.target.value))}/></Field>
        {forward.tls_mode==='psk'&&<>
         <Field label={msg("PSK 标识")}><input required value={forward.psk_identity} onChange={e=>updateForward('psk_identity',e.target.value)}/></Field>
         <Field label={msg("PSK 凭据文件")} hint={msg("须引用服务端已有配置文件中的路径。")}><input required value={forward.psk_file} onChange={e=>updateForward('psk_file',e.target.value)}/></Field>
        </>}
       </div>
       <label className="checkbox"><input type="checkbox" checked={Boolean(forward.forward_heartbeat)} onChange={e=>updateForward('forward_heartbeat',e.target.checked)}/>{msg("转发 Active Agent 心跳")}</label>
       <Field label={msg("仅双写指定主机（可选）")} hint={msg("每行一个技术名称；留空表示转发全部 Active Agent 主机。")}><textarea rows={3} value={forwardHostsText} disabled={working} onChange={e=>{setForwardHostsText(e.target.value);updateForward('hosts',[...new Set(e.target.value.split('\n').map(name=>name.trim()).filter(Boolean))]);}}/></Field>
      </details>
     </>}
    </fieldset>
    {!value.enabled&&initial.enabled&&<Notice>{msg("确认应用后停止同步；仅来自该 Server 的配置可能被移除，下一步会列出影响。")}</Notice>}
    {!forward.enabled&&initialFwd.enabled&&<Notice>{msg("确认应用后关闭双写并清空内存转发队列，不影响 DataWay 投递。")}</Notice>}
    {error&&<Notice error>{error}</Notice>}
   </div>
   <footer className="editor-footer"><span>{dirty?msg("下一步将检查配置并显示影响，确认后才生效。"):workspace.draft.saved?msg("有已保存的更改等待应用。"):msg("配置未修改。")}</span><div className="actions">{dirty&&<Button type="button" disabled={working} onClick={()=>{setValue(initial);setHostsText(initial.hosts.join('\n'));setToken('');setResult(null);setForward(initialFwd);setForwardHostsText(initialFwd.hosts.join('\n'));setProbeResult(null);setProbeError('');setError('');}}>{msg("撤销修改")}</Button>}{!dirty&&workspace.draft.saved?<Button primary type="button" onClick={onReview} disabled={working}>{msg("查看更改")}</Button>:<Button primary type="submit" disabled={working||!dirty}>{busy?msg("正在检查…"):msg("保存并查看更改")}</Button>}</div></footer>
  </form>
 </>;
}
