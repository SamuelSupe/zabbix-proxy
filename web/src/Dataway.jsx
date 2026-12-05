import useFeedback from './useFeedback.js';
import {diagnostic, msg} from './i18n.js';
import React,{useEffect,useRef,useState} from 'react';
import {api,sameValue} from './api';
import {Button,Field,Notice,TokenField} from './ui';

export default function Dataway({workspace,status,busy,onSave,onReview,onDirtyChange,onUnauthorized}){
 const [initial]=useState(()=>({url:workspace.draft.document.dataway?.url||'',token_file:workspace.draft.document.dataway?.token_file||'',batch:workspace.draft.document.dataway?.batch||500}));
 const [value,setValue]=useState(initial),[token,setToken]=useState('');
 const [testing,setTesting]=useState(false),[results,setResults]=useState(null),[error,setError]=useFeedback();
 const formRef=useRef(null);
 const dirty=!sameValue(initial,value)||token!=='';
 const active=status?.configuration?.dataway;
 useEffect(()=>onDirtyChange(dirty),[dirty,onDirtyChange]);
 useEffect(()=>{setResults(null);setError('');},[value,token]);
 function update(key,next){setValue(current=>({...current,[key]:next}));}
 async function test(){
  if(formRef.current&&!formRef.current.reportValidity())return;
  setError('');setTesting(true);setResults(null);
  try{setResults(await api('dataway-test','POST',{expected:workspace.draft.revision,dataway:value,content:token}));}
  catch(err){if(err.status===401)onUnauthorized?.();setError(err.message);}finally{setTesting(false);}
 }
 async function submit(event){
  event.preventDefault();setError('');
  if(!dirty)return;
  await onSave(value,token);
 }
 return <>
  {active&&<p className="destination-summary">{msg("当前投递到 ")}<span className="mono">{active.url}</span></p>}
  <form ref={formRef} className="editor dataway-editor" onSubmit={submit} onInvalidCapture={event=>event.target.closest('details')?.setAttribute('open','')}>
   <div className="editor-body"><fieldset className="form-section" disabled={busy||testing}><legend>{msg("连接 DataWay")}</legend><div className="form-grid">
    <Field label={msg("DataWay 地址")}><input type="url" required value={value.url} placeholder="https://dataway.example.com" onChange={event=>update('url',event.target.value)}/></Field>
    <TokenField token={token} onTokenChange={setToken} file={value.token_file} onFileChange={next=>update('token_file',next)}/>
   </div><details className="settings-more"><summary>{msg("更多设置")}</summary><div className="form-grid"><Field label={msg("每批最大条数")}><input type="number" required min="1" step="1" value={value.batch} onChange={event=>update('batch',event.target.value===''?'':Number(event.target.value))}/></Field></div><p className="muted-text">{msg("地址不包含查询参数或写入路径。Token 保存在网关上，不会回显。")}</p></details></fieldset>
   <section className="dataway-test"><div className="section-title"><div><h3>{msg("测试投递")}</h3><p className="muted-text">{msg("分别发送一条指标、日志、事件和对象，检查四个通道。")}</p></div><Button type="button" onClick={test} disabled={busy||testing}>{testing?msg("正在测试…"):msg("发送测试数据")}</Button></div>
    {error&&<Notice error>{error}</Notice>}
    {results&&<><div className="table-scroll"><table><thead><tr><th>{msg("数据")}</th><th>{msg("结果")}</th></tr></thead><tbody>{results.map(result=><tr key={result.category}><td>{({metric:msg("指标"),logging:msg("日志"),keyevent:msg("事件"),object:msg("对象")})[result.category]||result.category}</td><td>{result.accepted?msg("已接收"):diagnostic(result.error)||msg("未确认接收")}{result.status?' · HTTP '+result.status:''}</td></tr>)}</tbody></table></div><p className="muted-text">{msg("DataWay 接收确认不代表数据已在工作空间中可查询。")}</p></>}
   </section></div>
   <footer className="editor-footer"><span>{dirty?msg("下一步将检查配置并显示影响，确认后才生效。"):workspace.draft.saved?msg("有已保存的更改等待应用。"):msg("配置未修改。")}</span><div className="actions">{dirty&&<Button type="button" disabled={busy||testing} onClick={()=>{setValue(initial);setToken('');setResults(null);}}>{msg("撤销修改")}</Button>}{!dirty&&workspace.draft.saved?<Button primary type="button" onClick={onReview} disabled={busy||testing}>{msg("查看更改")}</Button>:<Button primary type="submit" value="save" disabled={busy||testing||!dirty}>{busy?msg("正在检查…"):msg("保存并查看更改")}</Button>}</div></footer>
  </form>
 </>;
}
