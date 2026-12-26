import {msg} from './i18n.js';
import React,{useEffect,useState} from 'react';
import {agentAuthSummary,modes,transports,titles,scopedPages,ownerPage} from './api';
import {Button,Icon,State} from './ui';
import ResourceDetails from './ResourceDetails';

export default function Lists({page,rows,total,workspace,selected,onSelect,onEdit,onNavigate,onSources,search,setSearch,statusFilter,setStatusFilter,sourceFilter,setSourceFilter,hostScope,templateScope,onScopeChange}){
 const [more,setMore]=useState(sourceFilter!=='all'),[pageIndex,setPageIndex]=useState(0),[pageSize,setPageSize]=useState(25);
 const scoped=scopedPages.includes(page),host=['hosts','snmp'].includes(page),snmp=page==='snmp',template=page==='templates',trigger=page==='triggers';
 useEffect(()=>setPageIndex(0),[page,search,statusFilter,sourceFilter,hostScope,templateScope,pageSize]);
 useEffect(()=>{const index=rows.findIndex(row=>row.key===selected);if(index>=0)setPageIndex(Math.floor(index/pageSize));},[selected,rows,pageSize]);
 const last=Math.max(0,Math.ceil(rows.length/pageSize)-1),current=Math.min(pageIndex,last),start=current*pageSize;
 const visible=rows.slice(start,start+pageSize),row=visible.find(v=>v.key===selected);
 const active=search||statusFilter!=='all'||sourceFilter!=='all'||hostScope||templateScope;
 function clear(){setSearch('');setStatusFilter('all');setSourceFilter('all');onScopeChange('');}
 function linked(event,target,options){event.stopPropagation();onNavigate(target,options);}
 return <>
  <section className="filter-panel"><div className="table-toolbar">
   {scoped&&<label className="filter-status-label">{msg("配置范围")}<select aria-label={msg("配置范围")} value={templateScope?'template:'+templateScope:hostScope?'host:'+hostScope:''} onChange={e=>onScopeChange(e.target.value)}><option value="">{msg("全部主机")}</option>{templateScope&&!(workspace.effective?.templates||[]).some(t=>t.name===templateScope)&&<option value={'template:'+templateScope}>{msg("{0}（模板不存在）", templateScope)}</option>}{hostScope&&!(workspace.effective?.hosts||[]).some(h=>h.host===hostScope)&&<option value={'host:'+hostScope}>{msg("{0}（主机不存在）", hostScope)}</option>}<optgroup label={msg("主机")}>{(workspace.effective?.hosts||[]).map(h=><option value={'host:'+h.host} key={h.host}>{h.host}</option>)}</optgroup><optgroup label={msg("模板")}>{(workspace.effective?.templates||[]).map(t=><option value={'template:'+t.name} key={t.name}>{msg("{0}（模板）", t.name)}</option>)}</optgroup></select></label>}
   <div className="search"><Icon name="search" size={15}/><input type="search" aria-label={msg("搜索{0}", msg(titles[page]))} placeholder={snmp?msg("搜索设备或标签"):host?msg("搜索主机或标签"):template?msg("搜索模板名称"):msg("搜索 Key、名称或标签")} value={search} onChange={e=>setSearch(e.target.value)}/></div>
   {!template&&<label className="filter-status-label">{msg("配置状态")}<select aria-label={msg("筛选状态")} value={statusFilter} onChange={e=>setStatusFilter(e.target.value)}><option value="all">{msg("全部")}</option><option value="enabled">{msg("已启用")}</option><option value="disabled">{msg("已禁用")}</option></select></label>}
   <Button quiet onClick={()=>setMore(v=>!v)} aria-expanded={more}>{msg("更多筛选")}<Icon name={more?'up':'down'} size={12}/></Button>
   {active&&<Button quiet onClick={clear}>{msg("清除筛选")}</Button>}
  </div>{more&&<div className="table-toolbar extra-filters"><label className="filter-status-label">{msg("配置来源")}<select aria-label={msg("筛选来源")} value={sourceFilter} onChange={e=>setSourceFilter(e.target.value)}><option value="all">{msg("全部来源")}</option><option value="local">{msg("包含本地定义")}</option><option value="inherited">{msg("仅继承 / 导入")}</option></select></label></div>}</section>
  <div className="list-caption"><span>{templateScope?<><strong>{templateScope}</strong>{msg(" · 本模板直接定义的{0} · ", msg(titles[page]))}</>:hostScope?<><strong>{hostScope}</strong> · </>:null}{msg("共 ")}<strong>{rows.length}</strong>{msg(" 项")}{rows.length!==total&&<>{msg("，筛选前 {0} 项", total)}</>}</span></div>
  <div className="table-scroll"><table className={'object-table '+(template?'template-table':'')}><thead><tr><th>{snmp?msg("设备名称"):host?msg("主机名称"):template?msg("模板名称"):trigger?msg("触发器 ID"):msg("检查项 Key")}</th>{scoped&&<th>{msg("名称")}</th>}<th>{snmp?msg("SNMP 接口"):host?msg("采集连接"):template?msg("继承模板"):msg("所属对象")}</th><th>{host?msg("模板"):template?msg("检查项"):trigger?msg("严重程度"):msg("采集方式")}</th><th>{host?msg("检查项"):template?msg("触发器"):trigger?msg("依赖"):msg("周期")}</th><th>{msg("来源")}</th>{!template&&<th>{msg("配置状态")}</th>}<th>{msg("操作")}</th></tr></thead><tbody>
   {visible.map(entry=>{const v=entry.value;return <tr key={entry.key} className={row?.key===entry.key?'selected':''} onClick={()=>onSelect(entry.key)}>
    <td><button className="row-name" aria-pressed={row?.key===entry.key} onClick={()=>onSelect(entry.key)}>{host?v.host:template?v.name:trigger?v.id||v.name:v.key}</button>{host&&<small>{Object.entries(v.tags||{}).map(([k,value])=>k+': '+value).join(' · ')}</small>}</td>
    {scoped&&<td>{v.name||'—'}</td>}
    <td>{host?(snmp?(v.snmp_interfaces||[]).map(s=>s.address+' · v'+s.version+(s.version==='3'?' '+(s.security_level||'noAuthNoPriv'):'')).join(msg("；")):(v.agent_interfaces?.length?v.agent_interfaces.map(a=>a.id+' · '+a.address+(a.main?msg("（主）"):'')).join(msg("；")):(v.address||msg("主动连接")))+' · '+agentAuthSummary(v)):template?(v.templates||[]).join(', ')||'—':<button className="text-button" onClick={event=>linked(event,entry.template?'templates':ownerPage(workspace,entry.host),{selected:entry.template||entry.host})}>{entry.template||entry.host}{entry.template?msg("（模板）"):''}</button>}</td>
    <td>{host?(v.templates||[]).map(t=><button key={t} className="text-button table-template" onClick={event=>linked(event,'templates',{selected:t})}>{t}</button>):template?<button className="text-button" aria-label={msg("查看 {0} 的检查项", v.name)} onClick={event=>linked(event,'items',{template:v.name})}>{(v.items||[]).filter(it=>!it.discovery&&!it.host_object_item).length}</button>:trigger?v.severity??0:msg(modes[v.mode])||msg("主动")}</td>
    <td>{host?<button className="text-button" aria-label={msg("查看 {0} 的检查项", v.host)} onClick={event=>linked(event,'items',{host:v.host})}>{(v.items||[]).filter(it=>!it.discovery&&!it.host_object_item).length}</button>:template?<button className="text-button" aria-label={msg("查看 {0} 的触发器", v.name)} onClick={event=>linked(event,'triggers',{template:v.name})}>{v.triggers?.length||0}</button>:trigger?v.dependencies?.length||0:v.mode==='dependent'?'—':v.mode==='snmptrap'?msg("事件驱动"):v.delay||'60s'}</td>
    <td><span className="source-label">{entry.local?msg("本地定义"):msg("继承 / 导入")}</span></td>
    {!template&&<td><State enabled={v.enabled!==false&&!entry.disabledByHost}>{entry.disabledByHost?msg("主机已禁用"):undefined}</State></td>}
    <td><button className="text-button" aria-label={msg("编辑 {0}", v.host||v.name||v.key||v.id)} onClick={event=>{event.stopPropagation();onEdit(entry);}}>{msg("编辑")}</button></td>
   </tr>;})}
   {!rows.length&&<tr><td colSpan={scoped?8:template?6:7}><div className="empty">{active?msg("当前范围没有匹配的{0}", msg(titles[page])):msg("还没有{0}", snmp?msg("SNMP 设备"):msg(titles[page]))}<p>{search||statusFilter!=='all'||sourceFilter!=='all'?msg("调整筛选条件后重试。"):snmp?msg("点击右上角新建设备，或导入已有配置。"):msg("点击右上角新建，或从主机页面导入已有配置。")}</p>{active&&<Button onClick={clear}>{msg("清除筛选")}</Button>}</div></td></tr>}
  </tbody></table></div>
  {rows.length>25&&<div className="table-pagination"><span>{start+1}–{Math.min(start+pageSize,rows.length)} / {rows.length}</span><div><label>{msg("每页 ")}<select aria-label={msg("每页条数")} value={pageSize} onChange={e=>setPageSize(Number(e.target.value))}>{[25,50,100].map(size=><option key={size} value={size}>{size}</option>)}</select></label><Button data-dir="prev" aria-label={msg("上一页")} disabled={!current} onClick={()=>setPageIndex(current-1)}><Icon name="chevron" size={12}/></Button><span>{current+1} / {last+1}</span><Button aria-label={msg("下一页")} disabled={current===last} onClick={()=>setPageIndex(current+1)}><Icon name="chevron" size={12}/></Button></div></div>}
  {row&&<ResourceDetails key={page+'|'+row.key} page={page} row={row} workspace={workspace} onEdit={onEdit} onNavigate={onNavigate} onSources={onSources}/>}
 </>;
}
