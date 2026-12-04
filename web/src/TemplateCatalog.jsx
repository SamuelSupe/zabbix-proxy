import useFeedback from './useFeedback.js';
import {diagnostic, msg} from './i18n.js';
import React,{useRef,useState,useEffect,useId} from 'react';
import catalog from '../../templates/catalog.json';
import {Field} from './ui';
const files=import.meta.glob('../../templates/{official,compat}/**/*.yaml',{query:'?raw',import:'default'});
const cache=new Map();
const opts={credentials:'omit',referrerPolicy:'no-referrer'};
async function templates(rev,signal){
 if(cache.has(rev))return cache.get(rev);
 const root='https://api.github.com/repos/zabbix/zabbix/git/trees/';
 async function tree(path){const r=await fetch(root+path,{...opts,signal});if(!r.ok)throw Error(String(r.status));const data=await r.json();if(data.truncated)throw Error("目录不完整");return data.tree}
 const folder=(await tree(rev)).find(x=>x.type==='tree'&&x.path==='templates');
 if(!folder)throw Error("未找到模板目录");
 const rows=(await tree(folder.sha+'?recursive=1')).filter(x=>x.type==='blob'&&/\/template_[^/]+\.yaml$/.test(x.path)&&x.size<=4*1024*1024).map(x=>({name:x.path.replace(/\/template_[^/]+\.yaml$/,''),github:'https://raw.githubusercontent.com/zabbix/zabbix/'+rev+'/templates/'+x.path}));
 cache.set(rev,rows);return rows
}
// Probe the same API and raw-content origins the market actually uses.
export function useMarketAvailable(enabled){
 const [available,setAvailable]=useState(false);
 useEffect(()=>{
  setAvailable(false);if(!enabled)return;
  let controller;
  async function check(){
   controller?.abort();const current=new AbortController();controller=current;
   const signal=AbortSignal.any([current.signal,AbortSignal.timeout(8000)]);
   const github=catalog.find(e=>e.github&&e.agentMajor==='7').github;
   try{
    const responses=await Promise.all([
     fetch('https://api.github.com/repos/zabbix/zabbix/git/trees/'+github.split('/')[5],{...opts,signal,method:'HEAD',cache:'no-store'}),
     fetch(github,{...opts,signal,method:'HEAD',cache:'no-store'})
    ]);
    if(!current.signal.aborted)setAvailable(responses.every(r=>r.ok));
   }catch{if(!current.signal.aborted)setAvailable(false)}
  }
  function offline(){controller?.abort();setAvailable(false)}
  check();window.addEventListener('online',check);window.addEventListener('offline',offline);
  return ()=>{controller?.abort();window.removeEventListener('online',check);window.removeEventListener('offline',offline)}
 },[enabled]);
 return enabled&&available
}
export default function TemplateCatalog({onLoad,onError}){
 const [major,setMajor]=useState('7'),[query,setQuery]=useState(''),[remote,setRemote]=useState([]),[notice,setNotice]=useFeedback(),[selected,setSelected]=useState(''),[progress,setProgress]=useFeedback();
 const active=useRef(null), listId=useId();
 const [open,setOpen]=useState(false),[cursor,setCursor]=useState(-1);
 useEffect(()=>{if(open&&cursor>=0)document.getElementById(listId+'-'+cursor)?.scrollIntoView({block:'nearest'})},[open,cursor,listId]);
 useEffect(()=>()=>active.current?.abort(),[]);
 const local=catalog.filter(e=>e.agentMajor===major);
 const rev=local.find(e=>e.github)?.github.split('/')[5];
 useEffect(()=>{
  const ctrl=new AbortController();setRemote([]);
  if(!rev){setNotice("此版本提供内置基础模板");return}
  setNotice("正在读取 GitHub 官方目录…");
  templates(rev,AbortSignal.any([ctrl.signal,AbortSignal.timeout(12000)])).then(rows=>{
   if(!ctrl.signal.aborted){setRemote(rows);setNotice("GitHub 官方目录已加载")}
  }).catch(()=>{if(!ctrl.signal.aborted)setNotice("GitHub 目录不可用，可继续使用内置模板")});
  return ()=>ctrl.abort()
 },[rev]);
 const known=new Set(local.map(e=>e.github));
 const rows=[...local,...remote.filter(e=>!known.has(e.github))].filter(e=>(selected?'':query).toLowerCase().trim().split(/\s+/).every(word=>(e.name+' '+(e.github||e.path)).toLowerCase().includes(word)));
 function reset(){active.current?.abort();setSelected('');setProgress('');onLoad('');onError('')}
 async function choose(id){
  reset();setSelected(id);const entry=rows.find(e=>(e.github||e.path)===id);if(!entry)return;setQuery(entry.name);setOpen(false);setCursor(-1);
  const ctrl=new AbortController();active.current=ctrl;setProgress("正在读取模板…");
  try{
   let content,source='GitHub';
   if(entry.github)try{
    const res=await fetch(entry.github,{...opts,signal:AbortSignal.any([ctrl.signal,AbortSignal.timeout(12000)])});
    if(!res.ok)throw Error('HTTP '+res.status);content=await res.text();
   }catch(e){if(ctrl.signal.aborted||!entry.path)throw e}
   if(!content){source="内置副本";content=await files['../../templates/'+entry.path]()}
   if(!ctrl.signal.aborted){
    const name=entry.path?entry.name:null;
    onLoad(name?content.replaceAll(name,name+' (Agent '+major+'.x)'):content);
    setProgress(()=>msg("已从{0}读取，请核对后导入", msg(source)))
   }
  }catch(e){if(!ctrl.signal.aborted){setProgress('');onError(()=>msg("读取失败：{0}", diagnostic(e.message)))}}
 }
 return <fieldset><legend>{msg("按 Agent 版本选择模板")}</legend>
 <Field label={msg("Agent 大版本")}><select value={major} onChange={e=>{reset();setRemote([]);setMajor(e.target.value);setQuery('');setOpen(false);setCursor(-1)}}>{['5','6','7'].map(v=><option key={v}>{v}</option>)}</select></Field>
 <div className="field template-picker">
 <label htmlFor={listId+'-input'}>{msg("模板")}</label>
 <input id={listId+'-input'} role="combobox" autoComplete="off" aria-autocomplete="list" aria-expanded={open} aria-controls={listId}
 aria-activedescendant={open&&rows[cursor]?listId+'-'+cursor:undefined} placeholder={msg("选择或搜索模板")} value={query}
 onFocus={e=>{setOpen(true);e.target.select()}} onClick={()=>setOpen(true)} onBlur={()=>setOpen(false)}
 onChange={e=>{reset();setQuery(e.target.value);setOpen(true);setCursor(-1)}}
 onKeyDown={e=>{
  if(e.nativeEvent.isComposing)return;
  if(e.key==='Escape'&&open){e.preventDefault();e.stopPropagation();setOpen(false)}
  if(e.key==='ArrowDown'||e.key==='ArrowUp'){e.preventDefault();setOpen(true);setCursor(i=>rows.length?(i<0?(e.key==='ArrowDown'?0:rows.length-1):(i+(e.key==='ArrowDown'?1:-1)+rows.length)%rows.length):-1)}
  if(e.key==='Enter'&&open){e.preventDefault();const row=rows[cursor<0?0:cursor];if(row)choose(row.github||row.path)}
 }}/>
 {open&&<div className="template-options" id={listId} role="listbox" aria-label={msg("模板")}>
 {rows.map((row,i)=><div key={row.github||row.path} id={listId+'-'+i} role="option" aria-selected={selected===(row.github||row.path)} className={cursor===i?'highlight':''}
 onMouseDown={e=>e.preventDefault()} onClick={()=>choose(row.github||row.path)}>{row.name}{row.path?msg(" · 内置"):''}</div>)}
 {!rows.length&&<small>{msg("没有匹配的模板")}</small>}</div>}
 </div>
 <p role="status">{progress||notice}</p></fieldset>
}
