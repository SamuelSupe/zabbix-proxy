import useFeedback from './useFeedback.js';
import {currentLanguage, diagnostic, msg, selectLanguage} from './i18n.js';
import LanguagePicker from './LanguagePicker';
import React,{useEffect,useMemo,useRef,useState} from 'react';
import {api,titles,rowsFor,putObject,removeObject,scopedPages,filterRows,ownerPage,triggerIdentity,defaultScopedObject} from './api';
import {Brand,Icon,Button,Modal,Notice,Field} from './ui';
const TemplateCatalog=React.lazy(()=>import('./TemplateCatalog'));
import Dashboard from './Dashboard';
import ResourceForm from './ResourceForm';
import Lists from './Lists';
import Dataway from './Dataway';
import ZabbixServer from './ZabbixServer';
import Correlations from './Correlations';
import Sidebar from './Sidebar';
import Editor from './Editor';
import Publish,{SourceReport} from './Publish';
import useConsoleRoute from './useConsoleRoute';

function Login({onLogin, onLoginError, picker}){
 const [token,setToken]=useState(''),[error,setError]=useFeedback(),[busy,setBusy]=useState(false);
 async function submit(event){
  event.preventDefault();setBusy(true);setError('');
  try{await api('session','POST',{token});setToken('');}
  catch(err){setError(err.message);setBusy(false);return;}
  try{await onLogin();}
  catch(err){if(err.status===401)setError(err.message);else onLoginError(err.message);}
  finally{setBusy(false);}
 }
 return <div className="login-screen"><aside><Brand/></aside><main><form onSubmit={submit}>{picker}
  <h2>{msg("登录配置控制台")}</h2><p>{msg("使用网关配置的管理员令牌。")}</p>
  <Field label={msg("管理员令牌")}><input type="password" autoComplete="current-password" required value={token} onChange={e=>setToken(e.target.value)} placeholder={msg("输入管理员令牌")}/></Field>
  {error&&<Notice error>{error}</Notice>}<Button primary type="submit" disabled={busy}>{busy?msg("正在登录…"):msg("登录控制台")}</Button>
  <small>{msg("令牌仅用于登录，不会保存在浏览器本地存储。")}</small>
 </form></main></div>;
}
export default function App(){
 const [language, setLanguage] = useState(currentLanguage);
 useEffect(() => {
  document.documentElement.lang = language;
  document.title = msg('Zabbix Proxy 配置控制台');
 }, [language]);
 const picker = <LanguagePicker language={language} onChange={next => setLanguage(selectLanguage(next))}/>;
 const [collapsed,setCollapsed]=useState(false),[mobileOpen,setMobileOpen]=useState(false);
 const [auth,setAuth]=useState(null),[workspace,setWorkspace]=useState(null),[status,setStatus]=useState(null),[statusError,setStatusError]=useFeedback(),[releases,setReleases]=useState([]);
 const [search,setSearch]=useState(''),[statusFilter,setStatusFilter]=useState('all'),[sourceFilter,setSourceFilter]=useState('all'),[selected,setSelected]=useState('');
 const [editing,setEditing]=useState(null),[editorDirty,setEditorDirty]=useState(false),[preview,setPreview]=useState(null),[busyCount,setBusyCount]=useState(0);
 const busy=busyCount>0;
 const sessionSeqRef=useRef(0),loadSeqRef=useRef(0),loadAbortRef=useRef(null),previewSeqRef=useRef(0),modalSeqRef=useRef(0);
 const [formVersion,setFormVersion]=useState(0),[loadVersion,setLoadVersion]=useState(0),[reviewSaved,setReviewSaved]=useState(false),[reviewReturn,setReviewReturn]=useState('');
 const [message,setMessage]=useFeedback(),[error,setError]=useFeedback(),[modal,setModal]=useState(null),[text,setText]=useState(''),[modalError,setModalError]=useFeedback(),[confirmation,setConfirmation]=useState(null);
 function clearSession(){
  sessionSeqRef.current++;loadSeqRef.current++;previewSeqRef.current++;modalSeqRef.current++;
  loadAbortRef.current?.abort();loadAbortRef.current=null;
  setConfirmation(current=>{current?.resolve(false);return null;});
  setAuth(false);setWorkspace(null);setStatus(null);setStatusError('');setReleases([]);
  setEditing(null);setEditorDirty(false);setPreview(null);setModal(null);setText('');setModalError('');
  setReviewSaved(false);setReviewReturn('');setMessage('');setError('');
 }
 function ask(message,confirmLabel=msg("放弃修改"),cancelLabel=msg("继续编辑")){if(confirmation)return Promise.resolve(false);return new Promise(resolve=>setConfirmation({message,resolve,confirmLabel,cancelLabel}));}
 function answer(choice){confirmation.resolve(choice);setConfirmation(null);}
 const modalDirty=modal?.kind==='import'&&text!==modal.original;
 const [route,moveRoute]=useConsoleRoute({dirty:editorDirty||modalDirty,confirm:ask,onLeave:(next,previous)=>{
  setFormVersion(version=>version+1);
  setEditing(null);setEditorDirty(false);modalSeqRef.current++;setModal(null);setMobileOpen(false);setSelected(window.history.state?.selected||'');setError('');setMessage('');
  if(next.page!==previous.page){setSearch('');setStatusFilter('all');setSourceFilter('all');}
 }});
 const {page,host:hostScope,template:templateScope}=route;
 useEffect(()=>{if(reviewSaved&&!editorDirty){setReviewSaved(false);void navigate('publish');}},[reviewSaved,editorDirty]);
 useEffect(()=>{if(page==='publish'&&workspace&&!preview)void previewChanges(true);},[page,workspace?.draft.revision,loadVersion]);
 async function navigate(next,options={}){if(await moveRoute(next,options)){if(options.selected)setSelected(options.selected);}}
 function selectRow(key){
  setSelected(key);
  if(['hosts','snmp','templates'].includes(page))window.history.replaceState({...window.history.state,selected:key},'');
 }
 function edit(row){setReviewReturn('');selectRow(row.key);setEditorDirty(false);setEditing(row);setMessage('');setError('');}
 async function leaveEditor(){
  if(editorDirty&&!await ask(msg("表单尚未保存，放弃修改并返回列表？"),msg("放弃并返回")))return;
  setEditing(null);setEditorDirty(false);setError('');
 }
 async function load(){
  loadAbortRef.current?.abort();
  const controller=new AbortController();
  loadAbortRef.current=controller;
  const sessionSeq=sessionSeqRef.current,seq=++loadSeqRef.current;
  previewSeqRef.current++;
  const [rawW,s,history]=await Promise.all([
   api('workspace','GET',undefined,{signal:controller.signal}),
   api('status','GET',undefined,{signal:controller.signal}),
   api('releases','GET',undefined,{signal:controller.signal})
  ]);
  if(sessionSeq!==sessionSeqRef.current||seq!==loadSeqRef.current)return null;
  const w=rawW?.draft&&(!rawW.draft.document||typeof rawW.draft.document!=='object'||Array.isArray(rawW.draft.document))?{...rawW,draft:{...rawW.draft,document:{}}}:rawW;
  setWorkspace(w);setStatus(s);setStatusError('');setReleases(Array.isArray(history)?history:[]);setAuth(true);setPreview(null);setLoadVersion(v=>v+1);
  if(w?.error)setError(w.error);
  return w;
 }
 useEffect(()=>{
  load().catch(err=>{
   if(err?.name==='AbortError')return;
   if(err.status===401)clearSession();
   else{setAuth(true);setError(err.message);}
  });
  return()=>{loadAbortRef.current?.abort();};
 },[]);
 const hasWorkspace=Boolean(workspace);
 useEffect(()=>{
  if(!auth||!hasWorkspace)return;
  let cancelled=false,controller=null,timer=null;
  const sessionSeq=sessionSeqRef.current;
  const poll=async()=>{
   controller=new AbortController();
   try{
    const value=await api('status','GET',undefined,{signal:controller.signal});
    if(!cancelled&&sessionSeq===sessionSeqRef.current){setStatus(value);setStatusError('');}
   }catch(err){
    if(cancelled||err?.name==='AbortError'||sessionSeq!==sessionSeqRef.current)return;
    if(err.status===401){clearSession();return;}
    setStatusError(()=>msg("运行状态刷新失败，当前显示上次读取结果：{0}", diagnostic(err.message)));
   }
   if(!cancelled&&sessionSeq===sessionSeqRef.current)timer=setTimeout(poll,5000);
  };
  timer=setTimeout(poll,5000);
  return()=>{cancelled=true;clearTimeout(timer);controller?.abort();};
 },[auth,hasWorkspace]);
 async function action(fn,success,keepFeedback=false){
  const sessionSeq=sessionSeqRef.current;
  setBusyCount(count=>count+1);if(!keepFeedback){setError('');setMessage('');}
  try{await fn();if(success&&sessionSeq===sessionSeqRef.current)setMessage(success);return true;}
  catch(err){
   if(err?.name==='AbortError')return false;
   if(err.status===401){clearSession();return false;}
   if(sessionSeq===sessionSeqRef.current){
    setError(err.message);
    if(err.preview?.report?.schema_version)setPreview(err.preview);
   }
   return false;
  }
  finally{setBusyCount(count=>Math.max(0,count-1));}
 }
 async function saveDocument(document){await api('workspace','PUT',{expected:workspace.draft.revision,document});return load();}
 async function saveObject(row,value){
  return action(async()=>{
   const next=await saveDocument(putObject(workspace.draft?.document,page,row,value));
   if(!next)return;
   const identity=['hosts','snmp'].includes(page)?'host':page==='templates'?'name':page==='triggers'?'id':'key';
   const target=rowsFor(next,page,templateScope).find(entry=>(page==='triggers'?triggerIdentity(entry.value)===triggerIdentity(value):entry.value[identity]===value[identity])&&(!scopedPages.includes(page)||(entry.host===row.host&&entry.template===row.template)));
   const cleared=[];
   if(target){
    if(!filterRows([target],{source:sourceFilter}).length){setSourceFilter('all');cleared.push("来源");}
    if(!filterRows([target],{state:statusFilter}).length){setStatusFilter('all');cleared.push("状态");}
    if(!filterRows([target],{query:search}).length){setSearch('');cleared.push("搜索");}
    selectRow(target.key);
   }
   setEditing(null);setEditorDirty(false);
   setMessage(()=>msg("已保存，应用更改后生效。{0}", cleared.length?msg("已清除不再匹配的{0}筛选，以显示此对象。", cleared.map(key=>msg(key)).join(msg("、"))):''));
  });
 }
 async function saveDestination(value,content,prometheus_token,retarget){
  if(retarget && !await ask(msg('更换地址或凭据后，该渠道尚未确认的积压数据也会发往新目标。'),msg('保存并生效'),msg('继续编辑')))return;
  const sessionSeq=sessionSeqRef.current;
  return action(async()=>{
   await api('targets','PUT',{expected:workspace.draft.revision,dataway:value,content,prometheus_token,confirm_dataway:retarget});
   if(await load()&&sessionSeq===sessionSeqRef.current){setFormVersion(v=>v+1);setEditorDirty(false);}
  },'转发目标已保存并生效。');
 }
 async function saveZabbix(value,content,options={}){
  const sessionSeq=sessionSeqRef.current;
  return action(async()=>{
   const body={expected:workspace.draft.revision,zabbix:value,content};
   if(typeof options.updateZabbix==='boolean')body.update_zabbix=options.updateZabbix;
   if(options.updateForward){body.update_forward=true;body.zabbix_forward=options.forward;}
   await api('zabbix','PUT',body);
   if(await load()&&sessionSeq===sessionSeqRef.current){setFormVersion(v=>v+1);setEditorDirty(false);setReviewReturn('zabbix');setReviewSaved(true);}
  });
 }
 async function refreshZabbix(){
  const sessionSeq=sessionSeqRef.current;
  return action(async()=>{
   const seq=++previewSeqRef.current;
   const result=await api('zabbix-refresh','POST',{expected:workspace.draft.revision});
   const fresh=await api('status');
   if(sessionSeq===sessionSeqRef.current&&seq===previewSeqRef.current){setStatus(fresh);setPreview(result);await navigate('publish');}
  });
 }
 async function remove(row){
  if(!await ask(msg("移除本地定义后，将恢复模板或导入来源的配置；应用更改后生效。"),msg("移除本地定义"),msg("取消")))return;
  await action(async()=>{await saveDocument(removeObject(workspace.draft?.document,page,row));setEditing(null);setEditorDirty(false);},"已移除本地定义，应用更改后生效。");
 }
 function create(){
  let value={};const host=hostScope||workspace.effective?.hosts?.[0]?.host;
  if(page==='hosts')value={host:'',transport:'unencrypted',allowed_ips:['127.0.0.1/32'],enabled:true,items:[]};
  else if(page==='snmp')value={host:'',enabled:true,snmp_interfaces:[{id:'snmp1',main:true,address:'',version:'2c'}],items:[]};
  else if(page==='templates')value={name:'',items:[],triggers:[]};
  else value=defaultScopedObject(page,workspace,{host:templateScope?'':host,template:templateScope});
  if(templateScope&&!(workspace.effective?.templates||[]).some(t=>t.name===templateScope)){setError("当前模板已不存在，请重新选择配置范围。");return;}
  if(scopedPages.includes(page)&&!templateScope){
   if(!host&&!(workspace.effective?.templates||[]).length){setError("请先创建主机或模板，再添加采集规则。");return;}
   if(!hostScope||!workspace.effective?.hosts?.some(h=>h.host===host)){setModal({kind:'chooseHost'});return;}
  }
  edit({value,template:templateScope||undefined,host:scopedPages.includes(page)&&!templateScope?host:undefined,local:{},isNew:true});
 }
 async function openActive(){
  const sessionSeq=sessionSeqRef.current,seq=++modalSeqRef.current;
  await action(async()=>{
   const report=await api('active');
   if(sessionSeq===sessionSeqRef.current&&seq===modalSeqRef.current)setModal({kind:'active',report});
  });
 }
 function openSources(row){
  const query=row.template|| (['hosts','snmp'].includes(page)?row.value.host:page==='templates'?row.value.name:(row.value.key||row.value.id||row.value.name||'').split('[')[0]);
  setModal({kind:'sources',report:workspace.report,host:row.host||'',query});
 }
 async function previewChanges(keepFeedback=false){
  const sessionSeq=sessionSeqRef.current,seq=++previewSeqRef.current;
  await action(async()=>{
   const next=await api('preview','POST',{expected:workspace.draft.revision});
   if(sessionSeq===sessionSeqRef.current&&seq===previewSeqRef.current)setPreview(next);
  },null,keepFeedback);
 }
 async function publish(confirmDataway=false,restart=false){
  if(restart&&!await ask(msg("写入配置并重启 Proxy？采集将短暂中断。"),msg("重启应用"),msg("取消")))return;
  const sessionSeq=sessionSeqRef.current;
  await action(async()=>{const result=await api('publish','POST',{expected:workspace.draft.revision,plan_hash:preview.plan_hash,confirm_dataway:confirmDataway,restart});if(restart){if(sessionSeq===sessionSeqRef.current){setMessage("已写入 YAML，Proxy 正在重启。");setPreview(null);setTimeout(()=>{if(sessionSeq===sessionSeqRef.current)load().catch(()=>{if(sessionSeq===sessionSeqRef.current)setMessage("请使用生效的管理地址刷新页面。");});},5000);}return;}await load();setReviewReturn('');if(result.error)setError(result.error);},restart?null:"更改已应用。");
 }
 async function discard(){
  if(!await ask(msg("放弃尚未应用的更改？已生效配置不受影响。"),msg("放弃更改"),msg("保留更改")))return;
  await action(async()=>{await api('workspace','DELETE',{expected:workspace.draft.revision});await load();},"已重新载入源配置。");
 }
 async function restore(id){
  if(!await ask(msg("恢复到此变更之前的配置？将先显示差异，确认应用后生效。"),msg("查看恢复更改"),msg("取消")))return;
  await action(async()=>{await api('restore','POST',{expected:workspace.draft.revision,release:id});await load();},"恢复配置已准备好，确认应用后生效。");
 }
 function openText(kind){
  modalSeqRef.current++;
  const content='';
  setText(content);setModalError('');setModal({kind,original:content});
 }
 async function closeModal(){
  if(modalDirty&&!await ask(msg("关闭窗口并放弃尚未保存的内容？")))return;
  modalSeqRef.current++;setModal(null);
 }
 async function submitModal(){
  const sessionSeq=sessionSeqRef.current,seq=modalSeqRef.current,kind=modal.kind;
  setModalError('');setBusyCount(count=>count+1);
  try{
   if(['import','market'].includes(kind)){
    const payload={expected:workspace.draft.revision,content:text};
    const limit=kind==='import'?(2<<20):(8<<20);
    if(new TextEncoder().encode(JSON.stringify(payload)).length>limit)throw new Error(kind==='import'?"导入文件不能超过 2 MiB。":"请求失败");
    await api('import','POST',payload);await load();
    if(sessionSeq===sessionSeqRef.current&&seq===modalSeqRef.current){modalSeqRef.current++;setModal(null);setMessage("配置已导入，应用更改后生效。本地显式字段保持优先。");}
   }
  }catch(err){
   if(err?.name==='AbortError')return;
   if(err.status===401){clearSession();return;}
   if(sessionSeq===sessionSeqRef.current&&seq===modalSeqRef.current)setModalError(err.message);
  }finally{setBusyCount(count=>Math.max(0,count-1));}
 }
 const marketAvailable=page==='templates';
 const allRows=useMemo(()=>workspace&&!['dashboard','publish','dataway','zabbix','correlations'].includes(page)?rowsFor(workspace,page,templateScope):[],[workspace,page,templateScope]);
 const filtered=useMemo(()=>filterRows(allRows,{host:scopedPages.includes(page)?hostScope:'',state:statusFilter,source:sourceFilter,query:search}),[allRows,page,hostScope,statusFilter,sourceFilter,search,language]);
 if(auth===false)return <Login onLogin={load} onLoginError={msg=>{setAuth(true);setError(msg);}} picker={picker}/>;
 if(!workspace)return <div className="loading"><Brand/>{picker}<p>{error||msg("正在读取配置…")}</p><Button disabled={busy} onClick={()=>action(load)}>{busy?msg("正在读取配置…"):msg("重新加载")}</Button></div>;
 const configuration=status?.configuration||workspace.configuration;
 const contextHost=editing?.template||templateScope||editing?.host||hostScope;
 const contextTemplate=Boolean(editing?.template||templateScope);
 const reviewedSame=preview?.no_changes&&preview.active_revision===configuration.active_revision&&!configuration.pending;
 const pending=(workspace.draft.saved&&!reviewedSame)||configuration.pending||workspace.draft.conflict;
 const unsaved=editorDirty||modalDirty;
 const stateLabel=editorDirty?msg("表单未保存"):workspace.draft.conflict?msg("来源文件冲突"):workspace.draft.saved?msg("有未应用的更改"):configuration.pending?msg("有来源更新待应用"):msg("与源配置一致");
 const objectName={hosts:'主机',snmp:'SNMP 设备',templates:'模板',items:'检查项',triggers:'触发器',discovery:'发现规则'}[page];
 const pageTitle=editing?msg((editing.isNew?'新建':'编辑')+objectName):msg(titles[page]);
 return <div className={'app-shell '+(collapsed?'is-collapsed ':'')+(mobileOpen?'is-mobile-open':'')}>
  <button className="nav-backdrop" aria-label={msg("关闭菜单")} onClick={()=>setMobileOpen(false)}/>
  <Sidebar page={page} onNavigate={navigate} collapsed={collapsed} onCollapse={()=>setCollapsed(v=>!v)} onLogout={async()=>{
   if(unsaved&&!await ask(msg("表单尚未保存，放弃修改并退出？"),msg("放弃并退出")))return;
   await action(async()=>{await api('session','DELETE',{});clearSession();});
  }}/>
  <div className="main-shell">
   <header className="topbar"><nav className={'breadcrumb '+(contextHost?'has-host':'')} aria-label={msg("当前位置")}>
    <button className="icon-button mobile-nav-toggle" aria-label={msg("打开菜单")} onClick={()=>setMobileOpen(true)}><Icon name="menu"/></button>
    <span className="breadcrumb-section">{['publish','dataway','zabbix'].includes(page)?msg("管理"):msg("数据采集")}</span>
    {contextHost&&<><span className="breadcrumb-root-divider">/</span><button className="text-button breadcrumb-host" onClick={()=>navigate(contextTemplate?'templates':ownerPage(workspace,contextHost),{selected:contextHost})}>{contextHost}{contextTemplate?msg("（模板）"):''}</button></>}
    <span>/</span>{editing?<button className="breadcrumb-page" aria-label={msg("返回{0}列表", msg(titles[page]))} onClick={()=>navigate(page,{host:hostScope,template:templateScope})}>{msg(titles[page])}</button>:<strong>{msg(titles[page])}</strong>}{editing&&<><span>/</span><strong>{editing.isNew?msg("新建"):msg("编辑")}</strong></>}
   </nav><div className="header-config-state">{picker}{page!=='publish'&&<Button quiet onClick={()=>navigate('publish')} disabled={unsaved} title={unsaved?msg("先保存当前修改"):undefined}>{pending?msg("查看更改"):msg("配置")}</Button>}</div></header>
   <main className="content">
    <div className="page-heading"><h1>{pageTitle}</h1><div className="actions">
     {editing?null:!['dashboard','publish','dataway','zabbix','correlations'].includes(page)?<>{marketAvailable&&<Button onClick={()=>openText('market')}>{msg("模板市场")}</Button>}{['hosts','snmp','templates'].includes(page)&&<Button icon="upload" onClick={()=>openText('import')}>{msg("导入配置")}</Button>}<Button primary icon="plus" onClick={create}>{msg("新建"+objectName)}</Button></>:null}
     {page==='publish'&&<>{reviewReturn&&<Button onClick={()=>navigate(reviewReturn)} disabled={busy}>{msg("返回修改")}</Button>}<Button onClick={()=>previewChanges()} disabled={busy}>{busy?msg("正在检查…"):msg("刷新更改")}</Button></>}

    </div></div>
    {editing&&<div className="page-intro"><p>{editing.value.key||editing.value.name||editing.value.host||msg("填写配置")}</p></div>}
    {(pending&&!unsaved)&&<div className="draft-bar workspace-state" aria-label={msg("配置状态")}><span><i className="dot warning"/>{unsaved?msg("修改尚未保存"):stateLabel}</span>{workspace.draft.conflict&&<span>{msg("源文件已变化，请在“配置”中处理冲突。")}</span>}</div>}
    {configuration.using_last_valid&&configuration.last_error&&page!=='publish'&&<Notice error>{msg("来源配置更新失败，正在使用上次生效配置。")}<button className="text-button" onClick={()=>navigate('publish')}>{msg("查看配置诊断")}</button></Notice>}
    {message&&<Notice>{message}</Notice>}{error&&<Notice error>{error}</Notice>}{statusError&&<Notice error>{statusError}</Notice>}
    {page==='dashboard'?<Dashboard onUnauthorized={clearSession}/>:page==='correlations'?<Correlations key={workspace.draft.revision+'|'+formVersion} workspace={workspace} busy={busy} onSave={document=>action(async()=>{await saveDocument(document);setEditorDirty(false);},"已保存，应用更改后生效。")} onDirtyChange={setEditorDirty} onReview={()=>navigate('publish')} confirm={ask}/>:page==='zabbix'?<ZabbixServer key={workspace.draft.revision+'|'+formVersion} workspace={workspace} status={status} busy={busy} onSave={saveZabbix} onRefresh={refreshZabbix} onReview={()=>navigate('publish')} onDirtyChange={setEditorDirty} onUnauthorized={clearSession}/>:page==='dataway'?<Dataway key={workspace.draft.revision+'|'+formVersion} workspace={workspace} status={status} busy={busy} onSave={saveDestination} onReview={()=>navigate('publish')} onDirtyChange={setEditorDirty} onUnauthorized={clearSession}/>:page==='publish'?<div className="workspace-panel"><ResourceForm key={workspace.draft.revision} document={workspace.draft?.document||{}} busy={busy} onDirty={setEditorDirty} onSave={saveDocument} action={action} onUnauthorized={clearSession}/><Publish workspace={workspace} preview={preview} onPublish={publish} busy={busy} releases={releases} onRestore={restore} onDiscard={discard} activeRevision={configuration.active_revision} status={status} onNavigate={navigate} onActive={openActive} dirty={editorDirty}/></div>:editing?<Editor key={page+'|'+(editing.key||'new')} page={page} row={editing} workspace={workspace} onSave={saveObject} onRemove={remove} onCancel={leaveEditor} onDirtyChange={setEditorDirty} onUnauthorized={clearSession} busy={busy}/>:<Lists key={page} page={page} rows={filtered} total={allRows.length} workspace={workspace} selected={selected} onSelect={selectRow} onEdit={edit} onNavigate={navigate} onSources={openSources} search={search} setSearch={setSearch} statusFilter={statusFilter} setStatusFilter={setStatusFilter} sourceFilter={sourceFilter} setSourceFilter={setSourceFilter} hostScope={hostScope} templateScope={templateScope} onScopeChange={scope=>navigate(page,scope.startsWith('template:')?{template:scope.slice(9)}:{host:scope.startsWith('host:')?scope.slice(5):'',template:''})}/>}
   </main>
  </div>
  {modal&&<Modal title={modal.kind==='active'?msg("生效配置与字段来源"):modal.kind==='sources'?msg("待应用配置的字段来源"):modal.kind==='chooseHost'?msg("选择配置对象"):modal.kind==='market'?msg("模板市场"):msg("导入 Zabbix 配置")} onClose={closeModal} wide={modal.kind!=='chooseHost'}>
   {['active','sources'].includes(modal.kind)?<SourceReport key={modal.kind} report={modal.report} initialHost={modal.host} initialQuery={modal.query}/>:modal.kind==='chooseHost'?<div className="host-picker">{[...(workspace.effective?.hosts||[]).map(h=>({host:h.host,label:msg("主机 · {0}", h.host)})),...(workspace.effective?.templates||[]).map(t=>({template:t.name,label:msg("模板 · {0}", t.name)}))].map(owner=><button key={owner.label} onClick={async()=>{if(await moveRoute(page,{host:owner.host||'',template:owner.template||''})){edit({value:defaultScopedObject(page,workspace,owner),host:owner.host,template:owner.template,local:{},isNew:true});setModal(null);}}}>{owner.label}<Icon name="chevron"/></button>)}</div>:<>
    {modal.kind!=='market'&&<Notice>{msg("粘贴 Zabbix 导出的 YAML、JSON 或 XML，导入到独立来源并保留原始内容。本地显式字段优先。")}</Notice>}
    {modal.kind==='market'&&<React.Suspense fallback={<p>{msg('正在加载模板浏览器…')}</p>}><TemplateCatalog onLoad={setText} onError={setModalError} onUnauthorized={clearSession}/></React.Suspense>}
    {modal.kind==='import'&&<Field label={msg("读取本地文件")}><input type="file" accept=".yaml,.yml,.json,.xml" onChange={async e=>{const file=e.target.files?.[0];e.target.value='';if(!file)return;if(file.size>(2<<20)){setModalError("导入文件不能超过 2 MiB。");return;}const seq=modalSeqRef.current;try{const content=await file.text();if(seq===modalSeqRef.current){setModalError('');setText(content);}}catch{if(seq===modalSeqRef.current)setModalError("读取本地文件失败。");}}}/></Field>}
    {modal.kind!=='market'&&<textarea className="code raw-editor" aria-label={msg("导出配置内容")} value={text} onChange={e=>setText(e.target.value)} spellCheck="false"/>}
    {modalError&&<Notice error>{modalError}</Notice>}<div className="modal-actions"><Button onClick={closeModal} disabled={busy}>{msg("取消")}</Button><Button primary onClick={submitModal} disabled={busy||(!text.trim()&&modal.kind==='market')}>{busy?msg("正在保存…"):msg("导入")}</Button></div>
   </>}
  </Modal>}
  {confirmation&&<Modal title={msg("确认操作")} onClose={()=>answer(false)}><p>{confirmation.message}</p><div className="modal-actions"><Button onClick={()=>answer(false)}>{confirmation.cancelLabel}</Button><Button primary onClick={()=>answer(true)}>{confirmation.confirmLabel}</Button></div></Modal>}
 </div>;
}
