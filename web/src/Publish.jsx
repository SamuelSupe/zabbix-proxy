import {currentLanguage, diagnostic, msg} from './i18n.js';
import React,{useState,useEffect} from 'react';
import {Button,Notice,Icon} from './ui';
const reasonLabels={
 unchanged_rule: "规则未变，保留实例",
 rule_changed: "规则改变，等待重新发现",
 macro_context_changed: "宏上下文改变，等待重新发现",
 prototype_removed: "移除已删除原型的实例，其余保留",
 rule_removed: "发现规则已移除",
 host_removed: "主机已移除"
};
function sourceName(source){return source?.name?.includes('.console-preview-')?msg("待应用配置"):source?.name||msg("内置默认值");}
export function SourceReport({report,initialHost='',initialQuery=''}){
 const [host,setHost]=useState(initialHost),[query,setQuery]=useState(initialQuery);
 const objects=report?.objects||[],hosts=[...new Set(objects.map(o=>o.host).filter(Boolean))];
 const filtered=objects.filter(o=>(!host||o.host===host)&&[o.host,o.name,o.kind,...(o.field_sources||[]).map(f=>f.field)].join(' ').toLowerCase().includes(query.trim().toLowerCase()));
 const active=report?.view==='active';
 return <div className="source-report">
  <Notice>{active?msg("生效版本 v{0}，来源信息来自持久化快照。", report?.active_revision):msg("待应用配置的字段来源；实际生效结果请查看“生效配置”。")}</Notice>
  <div className="source-toolbar"><label>{msg("主机")}<select aria-label={msg("来源主机")} value={host} onChange={e=>setHost(e.target.value)}><option value="">{msg("全部对象")}</option>{host&&!hosts.includes(host)&&<option value={host}>{host}</option>}{hosts.map(h=><option value={h} key={h}>{h}</option>)}</select></label><div className="search"><Icon name="search" size={14}/><input aria-label={msg("搜索字段来源")} value={query} onChange={e=>setQuery(e.target.value)} placeholder={msg("搜索对象、主机或字段")}/></div><span>{msg("显示 {0} / {1}", filtered.length, objects.length)}</span></div>
  {filtered.map(o=><details key={o.ref} open={filtered.length===1}><summary>{o.kind} · {o.host&&o.host+' / '}{o.name}</summary><div className="table-scroll"><table><thead><tr><th>{msg("字段")}</th><th>{msg("当前来源")}</th><th>{msg("被覆盖的来源")}</th></tr></thead><tbody>{(o.field_sources||[]).map(f=><tr key={f.field}><td>{f.field}</td><td>{f.winner?.source?.kind} · {sourceName(f.winner?.source)}<small>{f.winner?.path}{f.winner?.line?' : '+f.winner.line:''}</small></td><td>{f.overridden?.length?f.overridden.map((v,i)=><small key={i}>{v.source?.kind} · {sourceName(v.source)}</small>):'—'}</td></tr>)}</tbody></table></div></details>)}
  {!filtered.length&&<div className="empty">{msg("当前视图没有匹配的已解析对象。")}<p>{msg("调整筛选，或检查候选配置中的诊断信息。")}</p></div>}
 </div>;
}
function changeValue(field,value){
 if(value==null)return msg("未配置");
 if(field==='sync_correlations'||field==='forward_heartbeat')return value?msg("开启"):msg("停用");
 if(field==='tls_mode')return {unencrypted:msg("明文"),host:msg("跟随主机"),psk:'TLS-PSK',cert:msg("证书")}[value]||String(value);
 if(field==='status')return value==='1'?msg("已禁用"):msg("已启用");
 if(field==='operations'&&Array.isArray(value))return value.map(v=>v.type==='0'?msg("关闭旧问题"):msg("关闭新问题")).join(msg("、"));
 if(field==='filter'&&value.conditions){const types={
 '0': "旧事件标签",
 '1': "新事件标签",
 '2': "新事件主机组",
 '3': "事件标签匹配",
 '4': "旧事件标签值",
 '5': "新事件标签值"
},ops={'0':msg("等于"),'1':msg("不等于"),'2':msg("包含"),'3':msg("不包含")};return msg("{0}：{1}", {'0':msg("不同类型且、相同类型或"),'1':msg("全部满足"),'2':msg("任一满足"),'3':value.formula}[value.evaltype]||value.evaltype, value.conditions.map(c=>(c.formulaid||'')+' '+msg(types[c.type])+' '+(c.type==='3'?c.oldtag+' ↔ '+c.newtag:c.type==='2'?(ops[c.operator||'0']||'')+' '+(c.group||''):(['4','5'].includes(c.type)?(c.tag||'')+' '+(ops[c.operator||'0']||'')+' '+(c.value??''):c.tag||''))).join(msg("；")));}
 if(field==='tls_connect')return {unencrypted:msg("明文"),psk:'TLS-PSK',cert:msg("证书")}[value]||String(value);
 if(field==='tls_accept'&&Array.isArray(value))return value.map(v=>({unencrypted:msg("明文"),psk:'TLS-PSK',cert:msg("证书")}[v]||v)).join(msg("、"));
 if(field==='agent_interfaces'&&Array.isArray(value))return value.map(a=>a.id+' · '+a.address+(a.main?msg("（主）"):'')+(a.ip&&a.dns?' · IP '+a.ip+' / DNS '+a.dns:'')).join(msg("；"))||msg("未配置");
 return String(value);
}
function Changes({changes,templates=false}){
 const names={host:msg("主机"),correlation:msg("事件关联"),template:msg("模板"),item:msg("检查项"),trigger:msg("触发器"),service:msg("服务")};
 const fields={host:msg("技术名称"),previous_host:msg("原技术名称"),previous_key:msg("原 key"),source_id:msg("来源标识"),name:msg("名称"),delay:msg("周期"),history:msg("历史保留"),enabled:msg("启停"),expression:msg("问题表达式"),recovery_expression:msg("恢复表达式"),preprocessing:msg("预处理"),macros:msg("宏"),tags:msg("标签"),event_name:msg("事件名称"),inventory_mode:msg("资产模式"),templates:msg("关联模板"),url:msg("地址"),token_file:msg("认证凭据"),batch:msg("批量条数"),hosts:msg("主机列表"),interval:msg("同步周期"),sync_correlations:msg("同步全局事件关联规则"),correlation:msg("事件关联"),status:msg("状态"),operations:msg("关联操作"),filter:msg("关联条件"),tls_connect:msg("连接到 Agent"),tls_accept:msg("允许 Agent 连接"),unreachable_period:msg("不可达判定周期"),unreachable_delay:msg("不可达重试间隔"),unavailable_delay:msg("不可用重试间隔"),agent_interfaces:msg("Agent 接口"),agent_interface:msg("绑定 Agent 接口"),address:msg("目标地址"),timeout:msg("连接超时"),max_queue:msg("内存队列上限"),workers:msg("并发工作线程"),forward_heartbeat:msg("转发心跳"),tls_mode:msg("传输安全模式"),psk_identity:msg("PSK 标识"),psk_file:msg("PSK 凭据文件")};
 return <div className="table-scroll"><table><thead><tr><th>{msg("操作")}</th><th>{msg("配置对象")}</th><th>{templates?msg("所属模板"):msg("所属主机")}</th><th>{msg("更改内容")}</th></tr></thead><tbody>{changes.map((c,i)=><tr key={c.ref||i}><td>{{add:msg("新增"),remove:msg("移除"),update:msg("修改")}[c.action]}</td><td>{names[c.kind]||c.kind} · {{zabbix_api:'Zabbix Server',zabbix_forward:msg("Zabbix Server 双写"),dataway:'DataWay',host_objects:msg("主机对象"),snmp_availability:msg("SNMP 探测策略"),agent_availability:msg("Agent 探测策略")}[c.object]||c.object}</td><td>{c.host||'—'}</td><td>{c.fields?.length?<details><summary>{c.fields.map(f=>fields[f.field]||f.field).join(msg("、"))}</summary>{c.fields.map(f=><p className="change-value" key={f.field}><strong>{fields[f.field]||f.field}</strong> {f.field==='token_file'||f.field==='psk_file'||f.before==='<redacted>'||f.after==='<redacted>'?msg("内容已更新"):`${changeValue(f.field,f.before)} → ${changeValue(f.field,f.after)}`}</p>)}</details>:msg("整个对象")}</td></tr>)}</tbody></table></div>;
}
export default function Publish({workspace,preview,onPublish,busy,releases,onRestore,onDiscard,activeRevision,status,onNavigate,onActive,dirty}){
 const [targetConfirmed,setTargetConfirmed]=useState(false);
 const stale=preview&&activeRevision>preview.active_revision;
 useEffect(()=>{setTargetConfirmed(false);},[preview?.plan_hash,activeRevision]);
 const restart=Boolean(preview?.restart_required?.length);
 const ready=!dirty&&(preview?.can_hot_reload||restart)&&preview?.report?.status==='ready'&&!stale&&!workspace.draft.conflict;
 const diagnostics=preview?.report?.diagnostics||[],changes=preview?.changes||[],templates=preview?.template_changes||[],discovery=preview?.discovery_changes||[];
 const pending=workspace.draft.saved||status?.configuration?.pending;
 const canPublish=ready&&!preview?.no_changes;
 return <>
  {workspace.draft.conflict&&<Notice error>{msg("源文件已被其他操作修改。请核对表单中的更改，再重新载入源配置。")}</Notice>}
  {stale&&!busy&&<Notice error>{msg("生效版本已更新为 v{0}。请刷新更改后重新确认。", activeRevision)}</Notice>}
  <section className="publication-summary"><div><h2>{diagnostics.length?msg("请修正配置"):preview?.no_changes?msg("配置已是最新"):pending||canPublish?msg("确认本次更改"):busy?msg("正在检查配置…"):msg("当前没有未应用的更改")}</h2><p className="muted-text">{preview?.no_changes?msg("没有需要应用的差异。"):canPublish?msg("以下更改将在确认后生效。"):pending&&!preview?msg("正在读取配置并检查影响。"):''}</p></div>{workspace.draft.saved&&<Button onClick={onDiscard} disabled={busy}>{msg("放弃更改")}</Button>}</section>
  {!pending&&(!preview||preview.no_changes)&&<div className="empty-config-actions"><div className="actions"><Button onClick={()=>onNavigate('hosts')}>{msg("管理主机")}</Button><Button onClick={()=>onNavigate('zabbix')}>Zabbix Server</Button><Button onClick={()=>onNavigate('dataway')}>{msg("转发目标配置")}</Button></div></div>}
  {!!diagnostics.length&&<section className="review-section"><h3>{msg("请修正以下问题")}</h3>{diagnostics.map((d,i)=><Notice key={i} error>{[d.host,d.object].filter(Boolean).join(' / ')||msg("配置校验")}{msg("：")}{diagnostic(d.message)}</Notice>)}</section>}
  {!!preview?.restart_required?.length&&<Notice error>{msg("以下启动配置需要重启后生效：{0}", preview.restart_required.join(msg("、")))}</Notice>}
  {!!templates.length&&<section className="review-section"><h3>{msg("模板定义更改")}</h3><Changes changes={templates} templates/></section>}
  {!!changes.length&&<section className="review-section"><h3>{msg("主机与投递配置影响")}</h3><Changes changes={changes}/></section>}
  {preview&&pending&&!preview.no_changes&&!changes.length&&!templates.length&&!diagnostics.length&&<Notice>{msg("主机规则没有差异；本次更新涉及配置来源、全局设置或未关联的定义。")}</Notice>}
  {!!discovery.length&&<section className="review-section"><h3>{msg("发现资源影响")}</h3><div className="table-scroll"><table><thead><tr><th>{msg("主机 / 规则")}</th><th>{msg("处理方式")}</th><th>{msg("检查项 / 触发器")}</th></tr></thead><tbody>{discovery.map((d,i)=><tr key={i}><td>{d.host} / {d.rule}</td><td>{msg(reasonLabels[d.reason])||d.reason}</td><td>{d.items} / {d.triggers}{!!(d.removed_items||d.removed_triggers)&&<small>{msg("本次移除 ")}{d.removed_items||0}{msg(" 项 / ")}{d.removed_triggers||0}{msg(" 个")}</small>}</td></tr>)}</tbody></table></div></section>}
  {preview?.dataway_change?.retarget&&<Notice>{msg("应用后，该渠道的积压、后续输出及失败队列重放使用新目标；在途请求可能仍在原目标完成。跨工作空间时，已有问题与后续恢复可能分开。")}</Notice>}
  {canPublish&&<footer className="publish-action"><div className="publish-confirmations">{preview.dataway_change?.retarget&&<label className="checkbox"><input type="checkbox" checked={targetConfirmed} onChange={e=>setTargetConfirmed(e.target.checked)}/>{msg("我确认该渠道的积压和后续数据将使用新目标")}</label>}</div><Button primary onClick={()=>onPublish(targetConfirmed,restart)} disabled={busy||(preview.dataway_change?.retarget&&!targetConfirmed)}>{busy?msg("正在应用…"):msg(restart?"重启应用":"确认应用")}</Button></footer>}
  {!!releases.length&&<details className="release-history"><summary>{msg("变更历史（{0}）", releases.length)}</summary><p className="muted-text">{msg("恢复旧配置时会先显示差异，确认应用后生效。")}</p><div className="table-scroll"><table><thead><tr><th>{msg("时间（本地）")}</th><th>{msg("生效版本")}</th><th>{msg("结果")}</th><th>{msg("操作")}</th></tr></thead><tbody>{releases.map(r=><tr key={r.id}><td>{new Date(r.at).toLocaleString(currentLanguage())}</td><td>{r.revision?'v'+r.revision:'—'}</td><td>{r.published?msg("已应用"):msg("未完成")}</td><td><button type="button" className="text-button" disabled={busy} onClick={()=>onRestore(r.id)}>{msg("恢复到此次变更前")}</button></td></tr>)}</tbody></table></div></details>}
  <details className="advanced-config"><summary>{msg("高级配置与诊断")}</summary><div className="actions"><Button onClick={onActive}>{msg("查看生效配置来源")}</Button></div><Runtime status={status}/><p className="muted-text">{msg("规则校验通过表示当前配置可执行，不代表完整 Zabbix 语义等价。")}</p></details>
 </>;
}
function Runtime({status}){
 if(!status?.configuration||!status?.queues)return null;
 const c=status.configuration,q=status.queues,f=status.zabbix_forward;
 return <section className="runtime-diagnostics"><h3>{msg("应用与投递状态")}</h3><dl><dt>{msg("应用方式")}</dt><dd>{c.mode==='manual'?msg("人工确认应用"):msg("自动应用有效配置")}</dd><dt>{msg("投递目标")}</dt><dd>{c.dataway?.url||msg("未配置")}</dd><dt>{msg("待处理数据")}</dt><dd>{msg("采集 {0} · 待发送 {1} · 失败 {2}", q.inbox, q.outbox, q.failed)}</dd>{f?.enabled&&<><dt>{msg("Zabbix Server 双写")}</dt><dd>{msg("{0} · 已转发 {1} · 排队 {2} · 丢弃 {3}", f.address, f.sent||0, f.queued||0, f.dropped||0)}</dd></>}</dl>{c.last_error&&<Notice error>{diagnostic(c.last_error)}</Notice>}</section>;
}
