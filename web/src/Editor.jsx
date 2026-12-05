import useFeedback from './useFeedback.js';
import {diagnostic, msg} from './i18n.js';
import React,{useEffect,useState} from 'react';
import {api,pretty,modes,transports,titles,stepNames,sameValue,localOverride,boundHosts} from './api';
import {Button,CommaListInput,Field,Icon,Notice,State} from './ui';
import {TemplateBindings,MappingField} from './ConfigFields';
import SNMPInterfaces from './SNMPInterfaces';
import AgentInterfaces from './AgentInterfaces';

function clean(value){
 if(Array.isArray(value))return value.filter(v=>!v?.host_object_item).map(clean);
 if(!value||typeof value!=='object')return value;
 return Object.fromEntries(Object.entries(value).filter(([key,v])=>!['original_key','discovery_parent','discovery_seen','discovery_disabled'].includes(key)&&!(key==='semantics_version'&&Object.hasOwn(value,'key'))&&!(key==='id'&&typeof v==='number')).map(([k,v])=>[k,clean(v)]));
}
function JsonField({label,value,onChange,onValidity,rows=5}){
 const [text,setText]=useState(pretty(value)),[error,setError]=useFeedback();
 return <Field label={label}><textarea rows={rows} className="code" value={text} onChange={event=>{
  setText(event.target.value);
  try{
   const parsed=JSON.parse(event.target.value);
   if(!parsed||typeof parsed!=='object'||Array.isArray(parsed))throw new Error();
   onChange(parsed);setError('');onValidity(false);
  }catch{setError("请输入有效的 JSON 对象");onValidity(true);}
 }}/>{error&&<span className="error-text">{error}</span>}</Field>;
}
function FormSection({title,description,children}){
 return <fieldset className="form-section"><legend>{title}</legend>{description&&<p className="muted-text">{description}</p>}<div className="form-grid">{children}</div></fieldset>;
}
export default function Editor({page,row,workspace,onSave,onRemove,onCancel,onDirtyChange,onUnauthorized,busy}){
 const isHost=['hosts','snmp'].includes(page),isTemplate=page==='templates',isTrigger=page==='triggers';
 const [initial]=useState(()=>clean(row.value));
 const [invalidFields,setInvalidFields]=useState({}),[value,setValue]=useState(initial),[tab,setTab]=useState(row.initialTab||'basic');
 const [raw,setRaw]=useState(pretty(initial)),[error,setError]=useFeedback(),[testing,setTesting]=useState(false),[testResults,setTestResults]=useState(null);
 const [sample,setSample]=useState(page==='discovery'?'[{"{#NAME}":"/data"}]':['float','uint'].includes(row.value.value_type||'float')?'1':'');
 const trialHosts=row.template?boundHosts(workspace,row.template):[];
 const [trialHost,setTrialHost]=useState(row.host||trialHosts[0]?.host||'');
 const invalidJSON=Object.values(invalidFields).some(Boolean);
 const validity=(field,bad)=>setInvalidFields(fields=>fields[field]===bad?fields:{...fields,[field]:bad});
 let rawDirty=false;
 if(tab==='advanced'){try{rawDirty=!sameValue(initial,JSON.parse(raw));}catch{rawDirty=true;}}
 const dirty=invalidJSON||!sameValue(initial,value)||rawDirty;
 useEffect(()=>onDirtyChange(dirty),[dirty,onDirtyChange]);
 const update=(key,next)=>setValue(old=>({...old,[key]:next}));
 useEffect(()=>setTestResults(null),[value,sample,trialHost]);
 const steps=value.preprocessing||[];
 const setStep=(index,patch)=>update('preprocessing',steps.map((s,i)=>i===index?{...s,...patch}:s));
 async function save(event){
  event.preventDefault();setError('');
  try{
   const edited=tab==='advanced'?JSON.parse(raw):value;
   if(!edited||typeof edited!=='object'||Array.isArray(edited))throw new Error("配置必须为 JSON 对象");
   const identity=isHost?'host':isTemplate?'name':isTrigger?(edited.id?'id':'name'):'key';
   if(!edited[identity]||(isTrigger&&(!edited.expression||(!edited.id&&!edited.name))))throw new Error("请填写名称、key 或表达式等必填字段");
   await onSave(row,localOverride(initial,edited,row.local,identity,row.isNew));
  }catch(err){setError(err.message);}
 }
 async function test(collect=false){
  setTesting(true);setError('');
  try{
   const samples=sample.startsWith('@sequence\n')?JSON.parse(sample.slice(10)):[{value:sample,clock:Math.floor(Date.now()/1000)}];
   setTestResults(await api(collect?'collect':'test','POST',{expected:workspace.draft.revision,host:trialHost,item:value,samples}));
  }catch(err){if(err.status===401)onUnauthorized?.();setError(err.message);}finally{setTesting(false);}
 }
 function changeTab(next){
  if(next===tab)return;
  if(invalidJSON){setError("请先修正当前 JSON 字段");return;}
  if(tab==='advanced'){
   try{const parsed=JSON.parse(raw);if(!parsed||typeof parsed!=='object'||Array.isArray(parsed))throw new Error();setValue(parsed);}
   catch{setError("请先修正高级配置 JSON 对象");return;}
  }
  if(next==='advanced')setRaw(pretty(value));
  setTab(next);setError('');
 }
 return <form className="editor" onSubmit={save} onInvalidCapture={event=>event.target.closest('details')?.setAttribute('open','')}>
  {!row.local&&!row.isNew&&<div className="editor-context"><Icon name="info" size={14}/><span>{msg("正在编辑继承配置；保存后仅修改字段成为本地覆盖。")}</span></div>}
  <div className="tabs" role="tablist" aria-label={msg("编辑配置")}><button type="button" role="tab" aria-selected={tab==='basic'} onClick={()=>changeTab('basic')}>{msg("基本配置")}</button>{!isHost&&!isTemplate&&!isTrigger&&<button type="button" role="tab" aria-selected={tab==='processing'} onClick={()=>changeTab('processing')}>{msg("预处理与试跑")}</button>}<button type="button" role="tab" aria-selected={tab==='advanced'} onClick={()=>changeTab('advanced')}>{msg("高级配置")}</button></div>
  {error&&<Notice error>{error}</Notice>}
  <fieldset className="editor-body" disabled={testing||busy}>
  {tab==='advanced'?<>
   <Notice>{msg("删除本地字段可恢复继承。保存后请预览检查兼容性。")}</Notice>
   <textarea aria-label={msg("高级配置 JSON")} className="code raw-editor" value={raw} onChange={e=>setRaw(e.target.value)}/>
   {row.local&&!row.isNew&&<details className="danger-zone"><summary>{msg("本地定义操作")}</summary><p>{msg("移除本地定义后，下层来源可能重新显现。应用更改后生效。")}</p><Button type="button" onClick={()=>onRemove(row)} disabled={busy}>{msg("移除本地定义")}</Button></details>}
  </>:tab==='processing'?<>
   <div className="processing"><section><div className="section-title"><h3>{msg("处理步骤 ")}<small>{msg("按顺序执行")}</small></h3><Button quiet icon="plus" type="button" onClick={()=>update('preprocessing',[...steps,{type:'JSONPATH',parameters:['$.value']}])}>{msg("添加步骤")}</Button></div>
    <div className="steps"><div className="step-row step-header"><span>#</span><span>{msg("处理类型")}</span><span>{msg("参数")}</span><span>{msg("操作")}</span></div>{steps.map((step,i)=>{const kinds=workspace.report?.implemented_preprocessing||Object.keys(stepNames);return <div key={i} className="step-row"><span>{i+1}</span><select aria-label={msg("步骤 {0} 类型", i+1)} value={step.type} onChange={e=>setStep(i,e.target.value==='JAVASCRIPT'?{type:'JAVASCRIPT',parameters:[(step.parameters||[]).join('\n')]}:{type:e.target.value})}>{kinds.map(kind=><option key={kind} value={kind}>{msg(stepNames[kind])||kind}</option>)}{step.type&&!kinds.includes(step.type)&&<option key={step.type} value={step.type}>{msg(stepNames[step.type])||step.type}</option>}</select><div>{step.type==='JAVASCRIPT'?<Field label={msg("步骤 {0} JavaScript 脚本", i+1)}>
     <textarea name={'step-'+(i+1)+'-script'} rows={6} className="code" spellCheck={false} autoCapitalize="none" autoCorrect="off" value={(step.parameters||[]).join('\n')} onChange={e=>setStep(i,{parameters:[e.target.value]})}/>
    </Field>:<Field label={msg("步骤 {0} 参数（每行一个）", i+1)}>
     <textarea rows={2} className="code" value={(step.parameters||[]).join('\n')} onChange={e=>setStep(i,{parameters:e.target.value===''?[]:e.target.value.split('\n')})}/>
    </Field>}<select aria-label={msg("步骤 {0} 失败处理", i+1)} value={step.on_fail||''} onChange={e=>setStep(i,['value','error'].includes(e.target.value)?{on_fail:e.target.value}:{on_fail:e.target.value,error_value:''})}><option value="">{msg("失败时标记不支持")}</option><option value="discard">{msg("丢弃值")}</option><option value="value">{msg("设置替代值")}</option><option value="error">{msg("设置错误消息")}</option></select>{['value','error'].includes(step.on_fail)&&<input aria-label={msg("步骤 {0}{1}", i+1, step.on_fail==='error'?msg(" 错误消息"):msg(" 替代值"))} value={step.error_value||''} onChange={e=>setStep(i,{error_value:e.target.value})}/>}</div><div className="step-actions">{i>0&&<button type="button" className="text-button" aria-label={msg("上移步骤 {0}", i+1)} onClick={()=>{const next=[...steps];[next[i-1],next[i]]=[next[i],next[i-1]];update('preprocessing',next);}}><Icon name="up" size={13}/></button>}{i<steps.length-1&&<button type="button" className="text-button" aria-label={msg("下移步骤 {0}", i+1)} onClick={()=>{const next=[...steps];[next[i+1],next[i]]=[next[i],next[i+1]];update('preprocessing',next);}}><Icon name="down" size={13}/></button>}<button type="button" className="text-button" aria-label={msg("删除步骤 {0}", i+1)} onClick={()=>update('preprocessing',steps.filter((_,j)=>j!==i))}>{msg("删除")}</button></div></div>;})}{!steps.length&&<p className="empty compact">{msg("尚无预处理步骤，样本将直接进行类型转换。")}</p>}</div>
   </section><section className="sample">{row.template&&!trialHost?<p className="muted-text">{msg("模板尚未关联主机。保存并在主机配置中关联后，可使用该主机的宏上下文试跑。")}</p>:<><h3>{msg("样本试跑")}</h3>{row.template&&trialHosts.length>0&&<Field label={msg("试跑主机上下文")}><select value={trialHost} onChange={e=>setTrialHost(e.target.value)}>{trialHosts.map(h=><option key={h.host} value={h.host}>{h.host}</option>)}</select></Field>}<Field label={msg("样本输入（原始值）")}><textarea aria-label={msg("样本输入")} placeholder={msg("粘贴设备的原始采样值")} rows={5} className="code" value={sample} onChange={e=>setSample(e.target.value)}/></Field><Button primary type="button" onClick={()=>test()} disabled={testing||!trialHost||!sample}>{testing?msg("正在试跑…"):msg("运行测试")}</Button>{value.mode==='snmp'&&<Button type="button" onClick={()=>test(true)} disabled={testing||!trialHost||!value.snmp_oid}>{msg("从设备采集并测试")}</Button>}
   {testResults&&testResults.map((result,index)=><div key={index} className="test-result"><table><thead><tr><th>{msg("步骤")}</th><th>{msg("输出")}</th></tr></thead><tbody>{result.trace.map((step,i)=><tr key={i}><td>{msg(stepNames[step.type])||step.type}</td><td className="mono">{diagnostic(step.error)|| (step.discarded?msg("已丢弃"):step.value)}</td></tr>)}</tbody></table><div className={'result-strip '+(result.error?'bad':'')}><State enabled={!result.error}>{diagnostic(result.error)|| (result.discarded?msg("已丢弃，不输出"):msg("转换结果  {0}", result.value))}</State></div>{result.discovery&&<><h4>{msg("发现展开结果")}</h4><table><thead><tr><th>{msg("检查项 Key")}</th><th>{msg("类型")}</th><th>{msg("周期")}</th></tr></thead><tbody>{(result.discovery.Items||[]).map(it=><tr key={it.key}><td className="mono">{it.key}</td><td>{it.value_type||'float'}</td><td>{it.delay||'60s'}</td></tr>)}</tbody></table>{!!result.discovery.Triggers?.length&&<table><thead><tr><th>Trigger</th><th>{msg("表达式")}</th><th>{msg("严重程度")}</th></tr></thead><tbody>{result.discovery.Triggers.map(tr=><tr key={tr.id}><td>{tr.name}</td><td className="mono">{tr.expression}</td><td>{tr.severity}</td></tr>)}</tbody></table>}<p className="muted-text">{msg("这里只展开样本；应用前会检查完整配置及冲突。")}</p></>}</div>)}
   </>}</section></div><div className="footnote"><Icon name="info"/>{msg("试跑使用独立状态，不写入历史或发送数据。状态型步骤可输入 @sequence 后换行，填写样本 JSON 数组。")}</div>  </>:<>
   <FormSection title={msg("标识与状态")} >
    <Field label={isHost?msg("技术名称"):isTemplate?msg("模板名称"):isTrigger?'Trigger ID':msg("完整 Key")}><input required={!isTrigger||row.isNew||Boolean(initial.id)} readOnly={!row.isNew} className={isHost||isTemplate?'':'mono'} value={isHost?value.host||'':isTemplate?value.name||'':isTrigger?value.id||'':value.key||''} onChange={e=>update(isHost?'host':isTemplate?'name':isTrigger?'id':'key',e.target.value)}/></Field>
    {!isTemplate&&<Field label={isHost?msg("显示名称"):msg("名称")}><input required={isTrigger&&!value.id} readOnly={isTrigger&&!row.isNew&&!initial.id} value={value.name||''} onChange={e=>update('name',e.target.value)}/></Field>}
    {!isTemplate&&<Field label={msg("状态")}><select value={value.enabled===false?'false':'true'} onChange={e=>update('enabled',e.target.value==='true')}><option value="true">{msg("已启用")}</option><option value="false">{msg("已禁用")}</option></select></Field>}
   </FormSection>
   {page==='hosts'&&<FormSection title={msg("Agent 连接与认证")}>
    {!value.agent_interfaces?.length&&<Field label={msg("被动端点")} hint={msg("被动检查时使用，例如 10.0.1.21:10050")}><input value={value.address||''} onChange={e=>update('address',e.target.value)}/></Field>}
    <AgentInterfaces value={value.agent_interfaces||[]} legacyAddress={value.address||''} onChange={v=>setValue(old=>({...old,address:'',agent_interfaces:v}))}/>
    <Field label={msg("连接到 Agent")}><select value={value.tls_connect||value.transport||'unencrypted'} onChange={e=>update('tls_connect',e.target.value)}>{Object.entries(transports).map(([k,v])=><option value={k} key={k}>{msg(v)}</option>)}</select></Field>
    <div className="field span-two" role="group" aria-label={msg("允许 Agent 连接")}><span>{msg("允许 Agent 连接")}</span><div className="actions">{Object.entries(transports).map(([mode,label])=><label className="checkbox" key={mode}><input type="checkbox" checked={(value.tls_accept||[value.transport||'unencrypted']).includes(mode)} onChange={e=>{const modes=value.tls_accept||[value.transport||'unencrypted'];update('tls_accept',e.target.checked?[...modes,mode]:modes.filter(v=>v!==mode));}}/>{msg(label)}</label>)}</div><small>{msg("主动上报可允许多种方式；明文连接仍需匹配允许的 IP。")}</small></div>
    <Field label={msg("允许的 Agent IP")} hint={msg("逗号分隔的 IP 或 CIDR")}><CommaListInput value={value.allowed_ips||[]} onChange={v=>update('allowed_ips',v)}/></Field>
    {((value.tls_connect||value.transport)==='psk'||(value.tls_accept||[value.transport]).includes('psk'))&&<><Field label={msg("PSK 身份标识")}><input value={value.psk_identity||''} onChange={e=>update('psk_identity',e.target.value)}/></Field><Field label={msg("PSK 文件路径")}><input value={value.psk_file||''} onChange={e=>update('psk_file',e.target.value)}/></Field></>}
    {((value.tls_connect||value.transport)==='cert'||(value.tls_accept||[value.transport]).includes('cert'))&&<><Field label={msg("证书 Subject")}><input value={value.subject||''} onChange={e=>update('subject',e.target.value)}/></Field><Field label={msg("证书 Issuer")}><input value={value.issuer||''} onChange={e=>update('issuer',e.target.value)}/></Field></>}
   </FormSection>}
   {page==='snmp'&&<SNMPInterfaces value={value.snmp_interfaces||[]} onChange={v=>update('snmp_interfaces',v)}/>}
   {(isHost||isTemplate)&&<>
    <FormSection title={msg("关联模板")}><div className="span-two"><TemplateBindings templates={workspace.effective?.templates||[]} value={value.templates||[]} exclude={isTemplate?value.name:undefined} onChange={v=>update('templates',v)}/></div></FormSection>
    <FormSection title={msg("宏与标签")}><div className="span-two"><MappingField macro label={msg("宏")} value={value.macros||{}} original={initial.macros||{}} local={row.isNew?value.macros:row.local?.macros} onChange={v=>update('macros',v)} onValidity={bad=>validity('macros',bad)}/></div>{<div className="span-two"><MappingField label={msg("标签")} value={value.tags||{}} original={initial.tags||{}} local={row.isNew?value.tags:row.local?.tags} onChange={v=>update('tags',v)} onValidity={bad=>validity('tags',bad)}/></div>}</FormSection>
   </>}
   {!isHost&&!isTemplate&&!isTrigger&&<FormSection title={msg("采集设置")}>
    <Field label={msg("采集方式")}><select value={value.mode||'active'} onChange={e=>update('mode',e.target.value)}>{Object.entries(modes).filter(([k])=>page==='discovery'||k!=='nested').map(([k,v])=><option key={k} value={k}>{msg(v)}</option>)}</select></Field>
    <Field label={msg("数据类型")}><select value={value.value_type||'float'} onChange={e=>update('value_type',e.target.value)}>{Object.entries({float:msg("数值（浮点）"),uint:msg("数值（无符号整数）"),text:msg("文本"),string:msg("文本（string）"),log:msg("日志")}).map(([v,label])=><option value={v} key={v}>{label}</option>)}</select></Field>
    {!['dependent','snmptrap'].includes(value.mode)&&<Field label={msg("采集周期")} hint={msg("固定周期如 30s；工作日如 60s;10s/1-5,09:00-18:00；整点如 0;h9,18")}><input value={value.delay??'60s'} onChange={e=>update('delay',e.target.value)}/></Field>}
    {value.mode==='passive'&&<Field label={msg("Agent 接口")} hint={row.template?msg("未指定时绑定具体主机的主 Agent 接口。"):undefined}><select value={value.agent_interface||''} onChange={e=>update('agent_interface',e.target.value)}><option value="">{msg("主 Agent 接口")}</option>{(workspace.effective?.hosts?.find(h=>h.host===(row.host||trialHost))?.agent_interfaces||[]).map(a=><option key={a.id} value={a.id}>{a.id} · {a.address}</option>)}{value.agent_interface&&!(workspace.effective?.hosts?.find(h=>h.host===(row.host||trialHost))?.agent_interfaces||[]).some(a=>a.id===value.agent_interface)&&<option value={value.agent_interface}>{value.agent_interface}</option>}</select></Field>}
    {['snmp','snmptrap'].includes(value.mode)&&<><Field label={msg("SNMP 接口")} hint={row.template?msg("默认绑定具体主机的主 SNMP 接口。"):undefined}><select value={value.snmp_interface||''} onChange={e=>update('snmp_interface',e.target.value)}><option value="">{msg("主 SNMP 接口")}</option>{(workspace.effective?.hosts?.find(h=>h.host===(row.host||trialHost))?.snmp_interfaces||[]).map(s=><option value={s.id} key={s.id}>{s.id} · {s.address}</option>)}{value.snmp_interface&&!(workspace.effective?.hosts?.find(h=>h.host===(row.host||trialHost))?.snmp_interfaces||[]).some(s=>s.id===value.snmp_interface)&&<option value={value.snmp_interface}>{value.snmp_interface}</option>}</select></Field>{value.mode==='snmp'&&<Field label="SNMP OID" hint={msg("普通 OID、walk[OID,...]、get[OID]、discovery[宏,OID,...] 或动态索引")}><input required className="mono" value={value.snmp_oid||''} onChange={e=>update('snmp_oid',e.target.value)} placeholder="walk[1.3.6.1.2.1.2.2.1]"/></Field>}{value.mode==='snmptrap'&&<p className="muted-text span-two">{msg("Key 使用 snmptrap[正则表达式] 或 snmptrap.fallback。Trap 接收地址通过服务配置 snmp_traps.listen 设置。")}</p>}</>}
    {['snmp','passive'].includes(value.mode)&&<Field label={msg("请求超时")}><input value={value.timeout??'3s'} onChange={e=>update('timeout',e.target.value)}/></Field>}
    {value.mode==='snmptrap'&&value.value_type==='log'&&<Field label={msg("日志时间格式")} hint={msg("按字符位置提取年月日时分秒，例如 yyyy-MM-ddThh:mm:ss；使用网关本地时区。")}><input value={value.log_time_format||''} onChange={e=>update('log_time_format',e.target.value)}/></Field>}
    <Field label={msg("历史保留")}><input value={value.history??'7d'} onChange={e=>update('history',e.target.value)}/></Field>
    {value.mode==='dependent'&&<Field label={msg("主检查项 Key")}><input value={value.master||''} onChange={e=>update('master',e.target.value)}/></Field>}
    {value.mode==='calculated'&&<div className="span-two"><Field label={msg("计算公式")}><textarea className="code" rows={3} value={value.formula||''} onChange={e=>update('formula',e.target.value)}/></Field></div>}
   </FormSection>}
   {!isHost&&!isTemplate&&!isTrigger&&page!=='discovery'&&value.value_type==='log'&&<FormSection title={msg("日志输出")}>
    <Field label={msg("日志来源（source）")} hint={msg("例如 nginx；留空时继承 source 标签，默认 zabbix_agent。")}><input value={value.source||''} placeholder="zabbix_agent" onChange={e=>update('source',e.target.value)}/></Field>
    <Field label={msg("所属服务（service）")} hint={msg("例如 order-api；留空时继承 service 标签，否则跟随日志来源。")}><input value={value.service||''} placeholder={msg("跟随日志来源")} onChange={e=>update('service',e.target.value)}/></Field>
   </FormSection>}
   {page==='discovery'&&<FormSection title={msg("发现定义")} description={msg("宏路径、过滤、原型与覆盖规则统一定义，试跑可查看样本展开结果。")}><div className="span-two"><JsonField onValidity={bad=>validity('discovery',bad)} label={msg("发现规则 JSON")} rows={14} value={value.discovery||{}} onChange={d=>update('discovery',d)}/></div></FormSection>}
   {isTrigger&&<>
    <FormSection title={msg("问题与恢复")}><Field label={msg("事件名称")} hint={msg("留空使用名称。支持 {HOST.NAME}、{ITEM.VALUE}、{?last(//key)} 等宏。")}><input value={value.event_name||''} onChange={e=>update('event_name',e.target.value)}/></Field><Field label={msg("问题表达式")}><textarea required className="code" rows={4} value={value.expression||''} onChange={e=>update('expression',e.target.value)}/></Field>{value.recovery_mode==='RECOVERY_EXPRESSION'&&<Field label={msg("恢复表达式")}><textarea className="code" rows={4} value={value.recovery_expression||''} onChange={e=>update('recovery_expression',e.target.value)}/></Field>}</FormSection>
    <FormSection title={msg("级别与依赖")}><Field label={msg("严重程度")}><select value={value.severity??0} onChange={e=>update('severity',Number(e.target.value))}>{[msg("未分类"),msg("信息"),msg("警告"),msg("一般严重"),msg("严重"),msg("灾难")].map((v,i)=><option value={i} key={i}>{i} · {v}</option>)}</select></Field><Field label={msg("恢复模式")}><select value={value.recovery_mode||'EXPRESSION'} onChange={e=>update('recovery_mode',e.target.value)}><option value="EXPRESSION">{msg("问题条件不成立时恢复")}</option><option value="RECOVERY_EXPRESSION">{msg("使用恢复表达式")}</option><option value="NONE">{msg("不自动恢复")}</option></select></Field><Field label={msg("依赖 Trigger ID")} hint={msg("逗号分隔")}><CommaListInput value={value.dependencies||[]} onChange={v=>update('dependencies',v)}/></Field></FormSection>
   </>}
   {!isHost&&!isTemplate&&<FormSection title={msg("标签")}><div className="span-two"><MappingField label={msg("标签")} value={value.tags||{}} original={initial.tags||{}} local={row.isNew?value.tags:row.local?.tags} onChange={v=>update('tags',v)} onValidity={bad=>validity('tags',bad)}/></div></FormSection>}
  </>}
  </fieldset>
  <footer className="editor-footer"><span><Icon name="info" size={14}/>{dirty?msg("修改尚未保存。"):msg("保存后可继续编辑，或查看并应用更改。")}</span><div className="actions"><Button onClick={onCancel} type="button">{msg("返回列表")}</Button><Button primary disabled={busy||testing||invalidJSON||(!dirty&&!row.isNew)} type="submit">{busy?msg("正在保存…"):msg("保存")}</Button></div></footer>
 </form>;
}
