import React,{useState,useEffect} from 'react';
import {Button,Notice,Icon} from './ui';
const reasonLabels={unchanged_rule:'规则未变，保留实例',rule_changed:'规则改变，等待重新发现',macro_context_changed:'宏上下文改变，等待重新发现',prototype_removed:'移除已删除原型的实例，其余保留',rule_removed:'发现规则已移除',host_removed:'主机已移除'};
function sourceName(source){return source?.name?.includes('.console-preview-')?'待应用配置':source?.name||'内置默认值';}
export function SourceReport({report,initialHost='',initialQuery=''}){
 const [host,setHost]=useState(initialHost),[query,setQuery]=useState(initialQuery);
 const objects=report.objects||[],hosts=[...new Set(objects.map(o=>o.host).filter(Boolean))];
 const filtered=objects.filter(o=>(!host||o.host===host)&&[o.host,o.name,o.kind,...(o.field_sources||[]).map(f=>f.field)].join(' ').toLowerCase().includes(query.trim().toLowerCase()));
 const active=report.view==='active';
 return <div className="source-report">
  <Notice>{active?`生效版本 v${report.active_revision}，来源信息来自持久化快照。`:'待应用配置的字段来源；实际生效结果请查看“生效配置”。'}</Notice>
  <div className="source-toolbar"><label>主机<select aria-label="来源主机" value={host} onChange={e=>setHost(e.target.value)}><option value="">全部对象</option>{hosts.map(h=><option value={h} key={h}>{h}</option>)}</select></label><div className="search"><Icon name="search" size={14}/><input aria-label="搜索字段来源" value={query} onChange={e=>setQuery(e.target.value)} placeholder="搜索对象、主机或字段"/></div><span>显示 {filtered.length} / {objects.length}</span></div>
  {filtered.map(o=><details key={o.ref} open={filtered.length===1}><summary>{o.kind} · {o.host&&o.host+' / '}{o.name}</summary><div className="table-scroll"><table><thead><tr><th>字段</th><th>当前来源</th><th>被覆盖的来源</th></tr></thead><tbody>{(o.field_sources||[]).map(f=><tr key={f.field}><td>{f.field}</td><td>{f.winner.source?.kind} · {sourceName(f.winner.source)}<small>{f.winner.path}{f.winner.line?' : '+f.winner.line:''}</small></td><td>{f.overridden?.length?f.overridden.map((v,i)=><small key={i}>{v.source?.kind} · {sourceName(v.source)}</small>):'—'}</td></tr>)}</tbody></table></div></details>)}
  {!filtered.length&&<div className="empty">当前视图没有匹配的已解析对象。<p>调整筛选，或检查候选配置中的诊断信息。</p></div>}
 </div>;
}
function changeValue(field,value){
 if(value==null)return '未配置';
 if(field==='sync_correlations')return value?'开启':'关闭';
 if(field==='status')return value==='1'?'已禁用':'已启用';
 if(field==='operations'&&Array.isArray(value))return value.map(v=>v.type==='0'?'关闭旧问题':'关闭新问题').join('、');
 if(field==='filter'&&value.conditions){const types={'0':'旧事件标签','1':'新事件标签','2':'新事件主机组','3':'事件标签匹配','4':'旧事件标签值','5':'新事件标签值'},ops={'0':'等于','1':'不等于','2':'包含','3':'不包含'};return ({'0':'不同类型且、相同类型或','1':'全部满足','2':'任一满足','3':value.formula}[value.evaltype]||value.evaltype)+'：'+value.conditions.map(c=>(c.formulaid||'')+' '+types[c.type]+' '+(c.type==='3'?c.oldtag+' ↔ '+c.newtag:c.group||c.tag)+(c.value!==undefined?' '+ops[c.operator]+' '+c.value:'')).join('；');}
 if(field==='tls_connect')return {unencrypted:'明文',psk:'TLS-PSK',cert:'证书'}[value]||String(value);
 if(field==='tls_accept'&&Array.isArray(value))return value.map(v=>({unencrypted:'明文',psk:'TLS-PSK',cert:'证书'}[v]||v)).join('、');
 if(field==='agent_interfaces'&&Array.isArray(value))return value.map(a=>a.id+' · '+a.address+(a.main?'（主）':'')+(a.ip&&a.dns?' · IP '+a.ip+' / DNS '+a.dns:'')).join('；')||'未配置';
 return String(value);
}
function Changes({changes,templates=false}){
 const names={host:'主机',correlation:'事件关联',template:'模板',item:'检查项',trigger:'触发器',service:'服务'};
 const fields={host:'技术名称',previous_host:'原技术名称',previous_key:'原 key',source_id:'来源标识',name:'名称',delay:'周期',history:'历史保留',enabled:'启停',expression:'问题表达式',recovery_expression:'恢复表达式',preprocessing:'预处理',macros:'宏',tags:'标签',event_name:'事件名称',inventory_mode:'资产模式',templates:'关联模板',url:'地址',token_file:'认证凭据',batch:'批量条数',hosts:'同步主机',interval:'同步周期',sync_correlations:'同步全局事件关联规则',correlation:'事件关联',status:'状态',operations:'关联操作',filter:'关联条件',tls_connect:'连接到 Agent',tls_accept:'允许 Agent 连接',unreachable_period:'不可达判定周期',unreachable_delay:'不可达重试间隔',unavailable_delay:'不可用重试间隔',agent_interfaces:'Agent 接口',agent_interface:'绑定 Agent 接口'};
 return <div className="table-scroll"><table><thead><tr><th>操作</th><th>配置对象</th><th>{templates?'所属模板':'所属主机'}</th><th>更改内容</th></tr></thead><tbody>{changes.map((c,i)=><tr key={c.ref||i}><td>{{add:'新增',remove:'移除',update:'修改'}[c.action]}</td><td>{names[c.kind]||c.kind} · {{zabbix_api:'Zabbix Server',dataway:'DataWay',host_objects:'主机对象',snmp_availability:'SNMP 探测策略',agent_availability:'Agent 探测策略'}[c.object]||c.object}</td><td>{c.host||'—'}</td><td>{c.fields?.length?<details><summary>{c.fields.map(f=>fields[f.field]||f.field).join('、')}</summary>{c.fields.map(f=><p className="change-value" key={f.field}><strong>{fields[f.field]||f.field}</strong> {f.field==='token_file'||f.before==='<redacted>'||f.after==='<redacted>'?'内容已更新':`${changeValue(f.field,f.before)} → ${changeValue(f.field,f.after)}`}</p>)}</details>:'整个对象'}</td></tr>)}</tbody></table></div>;
}
export default function Publish({workspace,preview,onPublish,busy,releases,onRestore,onDiscard,activeRevision,status,onNavigate,onActive,onRaw}){
 const [targetConfirmed,setTargetConfirmed]=useState(false);
 const stale=preview&&activeRevision>preview.active_revision;
 useEffect(()=>{setTargetConfirmed(false);},[preview?.plan_hash,activeRevision]);
 const ready=preview?.can_hot_reload&&preview?.report.status==='ready'&&!stale&&!workspace.draft.conflict;
 const diagnostics=preview?.report.diagnostics||[],changes=preview?.changes||[],templates=preview?.template_changes||[],discovery=preview?.discovery_changes||[];
 const pending=workspace.draft.saved||status?.configuration?.pending;
 const canPublish=ready&&!preview?.no_changes;
 return <>
  {workspace.draft.conflict&&<Notice error>源文件已被其他操作修改。可在“高级配置”中备份当前更改，再放弃更改并重新编辑。</Notice>}
  {stale&&!busy&&<Notice error>生效版本已更新为 v{activeRevision}。请刷新更改后重新确认。</Notice>}
  <section className="publication-summary"><div><h2>{diagnostics.length?'请修正配置':preview?.no_changes?'配置已是最新':pending||canPublish?'确认本次更改':busy?'正在检查配置…':'当前没有未应用的更改'}</h2><p className="muted-text">{preview?.no_changes?'没有需要应用的差异。':canPublish?'以下更改将在确认后生效。':pending&&!preview?'正在读取配置并检查影响。':''}</p></div>{workspace.draft.saved&&<Button onClick={onDiscard} disabled={busy}>放弃更改</Button>}</section>
  {!pending&&(!preview||preview.no_changes)&&<div className="empty-config-actions"><div className="actions"><Button onClick={()=>onNavigate('hosts')}>管理主机</Button><Button onClick={()=>onNavigate('zabbix')}>Zabbix Server</Button><Button onClick={()=>onNavigate('dataway')}>目标 DataWay</Button></div></div>}
  {!!diagnostics.length&&<section className="review-section"><h3>请修正以下问题</h3>{diagnostics.map((d,i)=><Notice key={i} error>{[d.host,d.object].filter(Boolean).join(' / ')||'配置校验'}：{d.message}</Notice>)}</section>}
  {!!preview?.restart_required?.length&&<Notice error>以下启动配置需要重启后生效：{preview.restart_required.join('、')}</Notice>}
  {!!templates.length&&<section className="review-section"><h3>模板定义更改</h3><Changes changes={templates} templates/></section>}
  {!!changes.length&&<section className="review-section"><h3>主机与投递配置影响</h3><Changes changes={changes}/></section>}
  {preview&&pending&&!preview.no_changes&&!changes.length&&!templates.length&&!diagnostics.length&&<Notice>主机规则没有差异；本次更新涉及配置来源、全局设置或未关联的定义。</Notice>}
  {!!discovery.length&&<section className="review-section"><h3>发现资源影响</h3><div className="table-scroll"><table><thead><tr><th>主机 / 规则</th><th>处理方式</th><th>检查项 / 触发器</th></tr></thead><tbody>{discovery.map((d,i)=><tr key={i}><td>{d.host} / {d.rule}</td><td>{reasonLabels[d.reason]||d.reason}</td><td>{d.items} / {d.triggers}{!!(d.removed_items||d.removed_triggers)&&<small>本次移除 {d.removed_items||0} 项 / {d.removed_triggers||0} 个</small>}</td></tr>)}</tbody></table></div></section>}
  {preview?.dataway_change?.retarget&&<Notice>应用后，尚未确认的积压、后续输出及失败队列重放使用新 DataWay；在途请求可能仍在原目标完成。跨工作空间时，已有问题与后续恢复可能分开。</Notice>}
  {canPublish&&<footer className="publish-action"><div className="publish-confirmations">{preview.dataway_change?.retarget&&<label className="checkbox"><input type="checkbox" checked={targetConfirmed} onChange={e=>setTargetConfirmed(e.target.checked)}/>我确认未确认的积压和后续数据将使用新 DataWay 目标</label>}</div><Button primary onClick={()=>onPublish(targetConfirmed)} disabled={busy||(preview.dataway_change?.retarget&&!targetConfirmed)}>{busy?'正在应用…':'确认应用'}</Button></footer>}
  {!!releases.length&&<details className="release-history"><summary>变更历史（{releases.length}）</summary><p className="muted-text">恢复旧配置时会先显示差异，确认应用后生效。</p><div className="table-scroll"><table><thead><tr><th>时间（本地）</th><th>生效版本</th><th>结果</th><th>操作</th></tr></thead><tbody>{releases.map(r=><tr key={r.id}><td>{new Date(r.at).toLocaleString()}</td><td>{r.revision?'v'+r.revision:'—'}</td><td>{r.published?'已应用':'未完成'}</td><td><button className="text-button" onClick={()=>onRestore(r.id)}>恢复到此次变更前</button></td></tr>)}</tbody></table></div></details>}
  <details className="advanced-config"><summary>高级配置与诊断</summary><div className="actions"><Button onClick={onRaw}>编辑完整源配置</Button><Button onClick={onActive}>查看生效配置来源</Button></div><Runtime status={status}/><p className="muted-text">规则校验通过表示当前配置可执行，不代表完整 Zabbix 语义等价。</p></details>
 </>;
}
function Runtime({status}){
 if(!status)return null;
 const c=status.configuration,q=status.queues;
 return <section className="runtime-diagnostics"><h3>应用与投递状态</h3><dl><dt>应用方式</dt><dd>{c.mode==='manual'?'人工确认应用':'自动应用有效配置'}</dd><dt>投递目标</dt><dd>{c.dataway?.url||'未配置'}</dd><dt>待处理数据</dt><dd>采集 {q.inbox} · 待发送 {q.outbox} · 失败 {q.failed}</dd></dl>{c.last_error&&<Notice error>{c.last_error}</Notice>}</section>;
}
