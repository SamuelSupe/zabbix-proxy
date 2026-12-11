import {msg} from './i18n.js';
import React,{useEffect,useRef,useState} from 'react';
import {parseCommaList,sameValue} from './api.js';
export function Icon({name,size=18}){
 const paths={dashboard:"M3 3h8v8H3z M14 3h7v5h-7z M3 14h8v7H3z M14 11h7v10h-7z",zabbix:'M3 4h18v6H3z M3 14h18v6H3z M7 7h.01 M7 17h.01 M15 7h3 M15 17h3',snmp:'M3 4h18v7H3z M7 7h.01 M11 7h6 M12 11v5 M4 20v-4h16v4 M4 20h.01 M12 20h.01 M20 20h.01',dataway:'M3 6h18v12H3z M7 10h10 M13 7l4 3-4 3 M7 15h5',menu:'M3 6h18 M3 12h18 M3 18h18',collapse:'m14 6-6 6 6 6 M20 6l-6 6 6 6',expand:'m4 6 6 6-6 6 M10 6l6 6-6 6',up:'m6 14 6-6 6 6',down:'m6 10 6 6 6-6',layers:'m12 2 10 5-10 5L2 7z M2 12l10 5 10-5 M2 17l10 5 10-5',settings:'M9 3h6l1 4 4 2v6l-4 2-1 4H9l-1-4-4-2V9l4-2z M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0',hosts:'M4 4h16v6H4z M4 14h16v6H4z M7 7h.01 M7 17h.01',templates:'M7 3h10l4 4v14H3V3h4 M7 3v6h10V3 M7 14h10 M7 17h7',items:'M4 4h16v16H4z M8 12l3 3 5-6',discovery:'M14 6a5 5 0 0 0-6 6L3 17v4h4l5-5a5 5 0 0 0 6-6l-4 2-2-2z',triggers:'M6 17h12l-2-3V9a4 4 0 0 0-8 0v5z M10 20h4',publish:'m3 11 18-8-7 18-3-7z M11 14 21 3',status:'M2 12h5l3-9 4 18 3-9h5',search:'m20 20-5-5 M17 10a7 7 0 1 1-14 0 7 7 0 0 1 14 0',plus:'M12 4v16 M4 12h16',arrow:'M4 12h16 M14 6l6 6-6 6',edit:'m14 4 6 6 M4 20l1-6L16 3l5 5-11 11z',close:'m6 6 12 12 M18 6 6 18',file:'M6 3h8l4 4v14H6z M14 3v5h4 M9 12h6 M9 16h6',logout:'M10 4H4v16h6 M10 12h11 M17 8l4 4-4 4',upload:'M12 16V3 M7 8l5-5 5 5 M4 15v6h16v-6',info:'M12 11v6 M12 7h.01 M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0',chevron:'m9 5 7 7-7 7'};
 return <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d={paths[name]||paths.file}/></svg>;
}
export function Brand(){return <div className="brand" aria-label={msg("Zabbix Proxy 配置控制台")}><span className="wordmark">ZABBIX</span><strong className="brand-proxy">PROXY</strong></div>;}
export function Button({children,primary=false,quiet=false,icon,...props}){return <button className={'button '+(primary?'primary':quiet?'quiet':'')} {...props}>{icon&&<Icon name={icon}/>}<span>{children}</span></button>}
export function Field({label,children,hint}){return <label className="field"><span>{label}</span>{children}{hint&&<small>{hint}</small>}</label>}
export function TokenField({optional=false,label='API Token',token,onTokenChange,file,onFileChange}){
 return <div className="token-field"><Field label={label}><input type="password" autoComplete="off" required={!optional&&!file} maxLength={4096} value={token} placeholder={file?msg("已设置，留空保持不变"):msg("输入 Token")} onChange={e=>onTokenChange(e.target.value)}/></Field><details className="token-file"><summary>{msg("使用 Token 文件")}</summary><Field label={msg("Token 文件路径")} hint={msg("网关上的文件路径，相对路径以主配置目录为准。")}><input value={file} onChange={e=>{onTokenChange('');onFileChange(e.target.value);}}/></Field></details></div>;
}
export function State({enabled=true,children}){return <span className={'state '+(!enabled?'muted':'')}><i/>{children||(enabled?msg("已启用"):msg("已禁用"))}</span>}
export function Notice({children,error=false}){return <div role={error?'alert':'status'} className={'notice '+(error?'error':'')}><Icon name="info"/>{children}</div>}
export function Modal({title,children,onClose,wide=false}){
 const ref=useRef(null);
 useEffect(()=>{const dialog=ref.current;dialog.showModal();return()=>dialog.close();},[]);
 return <dialog ref={ref} className={wide?'wide':''} onCancel={event=>{event.preventDefault();onClose();}}><div className="modal-title"><h2>{title}</h2><button aria-label={msg("关闭")} className="icon-button" onClick={onClose}><Icon name="close"/></button></div>{children}</dialog>;
}
export function JsonView({value}){return <pre className="json-view">{JSON.stringify(value,null,2)}</pre>}
export function CommaListInput({value=[],onChange,...props}){
 const [text,setText]=useState(()=>(value||[]).join(', '));
 useEffect(()=>{
  setText(current=>sameValue(parseCommaList(current),value||[])?current:(value||[]).join(', '));
 },[value]);
 return <input {...props} value={text} onChange={e=>{const next=e.target.value;setText(next);onChange(parseCommaList(next));}} onBlur={()=>setText(parseCommaList(text).join(', '))}/>;
}
