import React,{useEffect,useState} from 'react';
import {api,pretty,modes,transports,titles,stepNames,sameValue,localOverride,boundHosts} from './api';
import {Button,Field,Icon,Notice,State} from './ui';
import {TemplateBindings,MappingField} from './ConfigFields';
import SNMPInterfaces from './SNMPInterfaces';
import AgentInterfaces from './AgentInterfaces';

function clean(value){
 if(Array.isArray(value))return value.filter(v=>!v?.host_object_item).map(clean);
 if(!value||typeof value!=='object')return value;
 return Object.fromEntries(Object.entries(value).filter(([key,v])=>!['original_key','discovery_parent','discovery_seen','discovery_disabled'].includes(key)&&!(key==='semantics_version'&&Object.hasOwn(value,'key'))&&!(key==='id'&&typeof v==='number')).map(([k,v])=>[k,clean(v)]));
}
function JsonField({label,value,onChange,onValidity,rows=5}){
 const [text,setText]=useState(pretty(value)),[error,setError]=useState('');
 return <Field label={label}><textarea rows={rows} className="code" value={text} onChange={event=>{
  setText(event.target.value);
  try{
   const parsed=JSON.parse(event.target.value);
   if(!parsed||typeof parsed!=='object'||Array.isArray(parsed))throw new Error();
   onChange(parsed);setError('');onValidity(false);
  }catch{setError('请输入有效的 JSON 对象');onValidity(true);}
 }}/>{error&&<span className="error-text">{error}</span>}</Field>;
}
function FormSection({title,description,children}){
 return <fieldset className="form-section"><legend>{title}</legend>{description&&<p className="muted-text">{description}</p>}<div className="form-grid">{children}</div></fieldset>;
}
export default function Editor({page,row,workspace,onSave,onRemove,onCancel,onDirtyChange,busy}){
 const isHost=['hosts','snmp'].includes(page),isTemplate=page==='templates',isTrigger=page==='triggers';
 const [initial]=useState(()=>clean(row.value));
 const [invalidFields,setInvalidFields]=useState({}),[value,setValue]=useState(initial),[tab,setTab]=useState(row.initialTab||'basic');
 const [raw,setRaw]=useState(pretty(initial)),[error,setError]=useState(''),[testing,setTesting]=useState(false),[testResults,setTestResults]=useState(null);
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
   if(!edited||typeof edited!=='object'||Array.isArray(edited))throw new Error('配置必须为 JSON 对象');
   const identity=isHost?'host':isTemplate?'name':isTrigger?'id':'key';
   if(!edited[identity]||(isTrigger&&!edited.expression))throw new Error('请填写名称、key 或表达式等必填字段');
   await onSave(row,localOverride(initial,edited,row.local,identity,row.isNew));
  }catch(err){setError(err.message);}
 }
 async function test(collect=false){
  setTesting(true);setError('');
  try{
   const samples=sample.startsWith('@sequence\n')?JSON.parse(sample.slice(10)):[{value:sample,clock:Math.floor(Date.now()/1000)}];
   setTestResults(await api(collect?'collect':'test','POST',{expected:workspace.draft.revision,host:trialHost,item:value,samples}));
  }catch(err){setError(err.message);}finally{setTesting(false);}
 }
 function changeTab(next){
  if(next===tab)return;
  if(invalidJSON){setError('请先修正当前 JSON 字段');return;}
  if(tab==='advanced'){
   try{const parsed=JSON.parse(raw);if(!parsed||typeof parsed!=='object'||Array.isArray(parsed))throw new Error();setValue(parsed);}
   catch{setError('请先修正高级配置 JSON 对象');return;}
  }
  if(next==='advanced')setRaw(pretty(value));
  setTab(next);setError('');
 }
 return <form className="editor" onSubmit={save}>
  {!row.local&&!row.isNew&&<div className="editor-context"><Icon name="info" size={14}/><span>正在编辑继承配置；保存后仅修改字段成为本地覆盖。</span></div>}
  <div className="tabs" role="tablist" aria-label="编辑配置"><button type="button" role="tab" aria-selected={tab==='basic'} onClick={()=>changeTab('basic')}>基本配置</button>{!isHost&&!isTemplate&&!isTrigger&&<button type="button" role="tab" aria-selected={tab==='processing'} onClick={()=>changeTab('processing')}>预处理与试跑</button>}<button type="button" role="tab" aria-selected={tab==='advanced'} onClick={()=>changeTab('advanced')}>高级配置</button></div>
  {error&&<Notice error>{error}</Notice>}
  <fieldset className="editor-body" disabled={testing||busy}>
  {tab==='advanced'?<>
   <Notice>删除本地字段可恢复继承。保存后请预览检查兼容性。</Notice>
   <textarea aria-label="高级配置 JSON" className="code raw-editor" value={raw} onChange={e=>setRaw(e.target.value)}/>
   {row.local&&!row.isNew&&<details className="danger-zone"><summary>本地定义操作</summary><p>移除本地定义后，下层来源可能重新显现。应用更改后生效。</p><Button type="button" onClick={()=>onRemove(row)} disabled={busy}>移除本地定义</Button></details>}
  </>:tab==='processing'?<>
   <div className="processing"><section><div className="section-title"><h3>处理步骤 <small>按顺序执行</small></h3><Button quiet icon="plus" type="button" onClick={()=>update('preprocessing',[...steps,{type:'JSONPATH',parameters:['$.value']}])}>添加步骤</Button></div>
    <div className="steps"><div className="step-row step-header"><span>#</span><span>处理类型</span><span>参数</span><span>操作</span></div>{steps.map((step,i)=><div key={i} className="step-row"><span>{i+1}</span><select aria-label={'步骤 '+(i+1)+' 类型'} value={step.type} onChange={e=>setStep(i,{type:e.target.value})}>{workspace.report.implemented_preprocessing.map(kind=><option key={kind} value={kind}>{stepNames[kind]||kind}</option>)}</select><div>{step.type==='JAVASCRIPT'?<Field label={'步骤 '+(i+1)+' JavaScript 脚本'}>
     <textarea name={'step-'+(i+1)+'-script'} rows={6} className="code" spellCheck={false} autoCapitalize="none" autoCorrect="off" value={(step.parameters||[]).join('\n')} onChange={e=>setStep(i,{parameters:[e.target.value]})}/>
    </Field>:<Field label={'步骤 '+(i+1)+' 参数（每行一个）'}>
     <textarea rows={2} className="code" value={(step.parameters||[]).join('\n')} onChange={e=>setStep(i,{parameters:e.target.value.split('\n')})}/>
    </Field>}<select aria-label={'步骤 '+(i+1)+' 失败处理'} value={step.on_fail||''} onChange={e=>setStep(i,{on_fail:e.target.value})}><option value="">失败时标记不支持</option><option value="discard">丢弃值</option><option value="value">设置替代值</option><option value="error">设置错误消息</option></select>{['value','error'].includes(step.on_fail)&&<input aria-label={'步骤 '+(i+1)+(step.on_fail==='error'?' 错误消息':' 替代值')} value={step.error_value||''} onChange={e=>setStep(i,{error_value:e.target.value})}/>}</div><div className="step-actions">{i>0&&<button type="button" className="text-button" aria-label={'上移步骤 '+(i+1)} onClick={()=>{const next=[...steps];[next[i-1],next[i]]=[next[i],next[i-1]];update('preprocessing',next);}}><Icon name="up" size={13}/></button>}{i<steps.length-1&&<button type="button" className="text-button" aria-label={'下移步骤 '+(i+1)} onClick={()=>{const next=[...steps];[next[i+1],next[i]]=[next[i],next[i+1]];update('preprocessing',next);}}><Icon name="down" size={13}/></button>}<button type="button" className="text-button" aria-label={'删除步骤 '+(i+1)} onClick={()=>update('preprocessing',steps.filter((_,j)=>j!==i))}>删除</button></div></div>)}{!steps.length&&<p className="empty compact">尚无预处理步骤，样本将直接进行类型转换。</p>}</div>
   </section><section className="sample">{row.template&&!trialHost?<p className="muted-text">模板尚未关联主机。保存并在主机配置中关联后，可使用该主机的宏上下文试跑。</p>:<><h3>样本试跑</h3>{row.template&&trialHosts.length>0&&<Field label="试跑主机上下文"><select value={trialHost} onChange={e=>setTrialHost(e.target.value)}>{trialHosts.map(h=><option key={h.host} value={h.host}>{h.host}</option>)}</select></Field>}<Field label="样本输入（原始值）"><textarea aria-label="样本输入" placeholder="粘贴设备的原始采样值" rows={5} className="code" value={sample} onChange={e=>setSample(e.target.value)}/></Field><Button primary type="button" onClick={()=>test()} disabled={testing||!trialHost||!sample}>{testing?'正在试跑…':'运行测试'}</Button>{value.mode==='snmp'&&<Button type="button" onClick={()=>test(true)} disabled={testing||!trialHost||!value.snmp_oid}>从设备采集并测试</Button>}
   {testResults&&testResults.map((result,index)=><div key={index} className="test-result"><table><thead><tr><th>步骤</th><th>输出</th></tr></thead><tbody>{result.trace.map((step,i)=><tr key={i}><td>{stepNames[step.type]||step.type}</td><td className="mono">{step.error|| (step.discarded?'已丢弃':step.value)}</td></tr>)}</tbody></table><div className={'result-strip '+(result.error?'bad':'')}><State enabled={!result.error}>{result.error|| (result.discarded?'已丢弃，不输出':'转换结果  '+result.value)}</State></div>{result.discovery&&<><h4>发现展开结果</h4><table><thead><tr><th>检查项 Key</th><th>类型</th><th>周期</th></tr></thead><tbody>{(result.discovery.Items||[]).map(it=><tr key={it.key}><td className="mono">{it.key}</td><td>{it.value_type||'float'}</td><td>{it.delay||'60s'}</td></tr>)}</tbody></table>{!!result.discovery.Triggers?.length&&<table><thead><tr><th>Trigger</th><th>表达式</th><th>严重程度</th></tr></thead><tbody>{result.discovery.Triggers.map(tr=><tr key={tr.id}><td>{tr.name}</td><td className="mono">{tr.expression}</td><td>{tr.severity}</td></tr>)}</tbody></table>}<p className="muted-text">这里只展开样本；应用前会检查完整配置及冲突。</p></>}</div>)}
   </>}</section></div><div className="footnote"><Icon name="info"/>试跑使用独立状态，不写入历史或发送数据。状态型步骤可输入 @sequence 后换行，填写样本 JSON 数组。</div>  </>:<>
   <FormSection title="标识与状态" >
    <Field label={isHost?'技术名称':isTemplate?'模板名称':isTrigger?'Trigger ID':'完整 Key'}><input required readOnly={!row.isNew} className={isHost||isTemplate?'':'mono'} value={isHost?value.host||'':isTemplate?value.name||'':isTrigger?value.id||'':value.key||''} onChange={e=>update(isHost?'host':isTemplate?'name':isTrigger?'id':'key',e.target.value)}/></Field>
    {!isTemplate&&<Field label={isHost?'显示名称':'名称'}><input value={value.name||''} onChange={e=>update('name',e.target.value)}/></Field>}
    {!isTemplate&&<Field label="状态"><select value={value.enabled===false?'false':'true'} onChange={e=>update('enabled',e.target.value==='true')}><option value="true">已启用</option><option value="false">已禁用</option></select></Field>}
   </FormSection>
   {page==='hosts'&&<FormSection title="Agent 连接与认证">
    {!value.agent_interfaces?.length&&<Field label="被动端点" hint="被动检查时使用，例如 10.0.1.21:10050"><input value={value.address||''} onChange={e=>update('address',e.target.value)}/></Field>}
    <AgentInterfaces value={value.agent_interfaces||[]} legacyAddress={value.address||''} onChange={v=>setValue(old=>({...old,address:'',agent_interfaces:v}))}/>
    <Field label="连接到 Agent"><select value={value.tls_connect||value.transport||'unencrypted'} onChange={e=>update('tls_connect',e.target.value)}>{Object.entries(transports).map(([k,v])=><option value={k} key={k}>{v}</option>)}</select></Field>
    <div className="field span-two" role="group" aria-label="允许 Agent 连接"><span>允许 Agent 连接</span><div className="actions">{Object.entries(transports).map(([mode,label])=><label className="checkbox" key={mode}><input type="checkbox" checked={(value.tls_accept||[value.transport||'unencrypted']).includes(mode)} onChange={e=>{const modes=value.tls_accept||[value.transport||'unencrypted'];update('tls_accept',e.target.checked?[...modes,mode]:modes.filter(v=>v!==mode));}}/>{label}</label>)}</div><small>主动上报可允许多种方式；明文连接仍需匹配允许的 IP。</small></div>
    <Field label="允许的 Agent IP" hint="逗号分隔的 IP 或 CIDR"><input value={(value.allowed_ips||[]).join(', ')} onChange={e=>update('allowed_ips',e.target.value.split(',').map(v=>v.trim()).filter(Boolean))}/></Field>
    {((value.tls_connect||value.transport)==='psk'||(value.tls_accept||[value.transport]).includes('psk'))&&<><Field label="PSK 身份标识"><input value={value.psk_identity||''} onChange={e=>update('psk_identity',e.target.value)}/></Field><Field label="PSK 文件路径"><input value={value.psk_file||''} onChange={e=>update('psk_file',e.target.value)}/></Field></>}
    {((value.tls_connect||value.transport)==='cert'||(value.tls_accept||[value.transport]).includes('cert'))&&<><Field label="证书 Subject"><input value={value.subject||''} onChange={e=>update('subject',e.target.value)}/></Field><Field label="证书 Issuer"><input value={value.issuer||''} onChange={e=>update('issuer',e.target.value)}/></Field></>}
   </FormSection>}
   {page==='snmp'&&<SNMPInterfaces value={value.snmp_interfaces||[]} onChange={v=>update('snmp_interfaces',v)}/>}
   {(isHost||isTemplate)&&<>
    <FormSection title="关联模板"><div className="span-two"><TemplateBindings templates={workspace.effective?.templates||[]} value={value.templates||[]} exclude={isTemplate?value.name:undefined} onChange={v=>update('templates',v)}/></div></FormSection>
    <FormSection title="宏与标签"><div className="span-two"><MappingField macro label="宏" value={value.macros||{}} original={initial.macros||{}} local={row.isNew?value.macros:row.local?.macros} onChange={v=>update('macros',v)} onValidity={bad=>validity('macros',bad)}/></div>{<div className="span-two"><MappingField label="标签" value={value.tags||{}} original={initial.tags||{}} local={row.isNew?value.tags:row.local?.tags} onChange={v=>update('tags',v)} onValidity={bad=>validity('tags',bad)}/></div>}</FormSection>
   </>}
   {!isHost&&!isTemplate&&!isTrigger&&<FormSection title="采集设置">
    <Field label="采集方式"><select value={value.mode||'active'} onChange={e=>update('mode',e.target.value)}>{Object.entries(modes).filter(([k])=>page==='discovery'||k!=='nested').map(([k,v])=><option key={k} value={k}>{v}</option>)}</select></Field>
    <Field label="数据类型"><select value={value.value_type||'float'} onChange={e=>update('value_type',e.target.value)}>{Object.entries({float:'数值（浮点）',uint:'数值（无符号整数）',text:'文本',string:'文本（string）',log:'日志'}).map(([v,label])=><option value={v} key={v}>{label}</option>)}</select></Field>
    {!['dependent','snmptrap'].includes(value.mode)&&<Field label="采集周期" hint="固定周期如 30s；工作日如 60s;10s/1-5,09:00-18:00；整点如 0;h9,18"><input value={value.delay||'60s'} onChange={e=>update('delay',e.target.value)}/></Field>}
    {value.mode==='passive'&&<Field label="Agent 接口" hint={row.template?'未指定时绑定具体主机的主 Agent 接口。':undefined}><select value={value.agent_interface||''} onChange={e=>update('agent_interface',e.target.value)}><option value="">主 Agent 接口</option>{(workspace.effective?.hosts?.find(h=>h.host===(row.host||trialHost))?.agent_interfaces||[]).map(a=><option key={a.id} value={a.id}>{a.id} · {a.address}</option>)}{value.agent_interface&&!(workspace.effective?.hosts?.find(h=>h.host===(row.host||trialHost))?.agent_interfaces||[]).some(a=>a.id===value.agent_interface)&&<option value={value.agent_interface}>{value.agent_interface}</option>}</select></Field>}
    {['snmp','snmptrap'].includes(value.mode)&&<><Field label="SNMP 接口" hint={row.template?'默认绑定具体主机的主 SNMP 接口。':undefined}><select value={value.snmp_interface||''} onChange={e=>update('snmp_interface',e.target.value)}><option value="">主 SNMP 接口</option>{(workspace.effective?.hosts?.find(h=>h.host===(row.host||trialHost))?.snmp_interfaces||[]).map(s=><option value={s.id} key={s.id}>{s.id} · {s.address}</option>)}{value.snmp_interface&&row.template&&<option value={value.snmp_interface}>{value.snmp_interface}</option>}</select></Field>{value.mode==='snmp'&&<Field label="SNMP OID" hint="普通 OID、walk[OID,...]、get[OID]、discovery[宏,OID,...] 或动态索引"><input required className="mono" value={value.snmp_oid||''} onChange={e=>update('snmp_oid',e.target.value)} placeholder="walk[1.3.6.1.2.1.2.2.1]"/></Field>}{value.mode==='snmptrap'&&<p className="muted-text span-two">Key 使用 snmptrap[正则表达式] 或 snmptrap.fallback。Trap 接收地址通过服务配置 snmp_traps.listen 设置。</p>}</>}
    {['snmp','passive'].includes(value.mode)&&<Field label="请求超时"><input value={value.timeout||'3s'} onChange={e=>update('timeout',e.target.value)}/></Field>}
    {value.mode==='snmptrap'&&value.value_type==='log'&&<Field label="日志时间格式" hint="按字符位置提取年月日时分秒，例如 yyyy-MM-ddThh:mm:ss；使用网关本地时区。"><input value={value.log_time_format||''} onChange={e=>update('log_time_format',e.target.value)}/></Field>}
    <Field label="历史保留"><input value={value.history||'7d'} onChange={e=>update('history',e.target.value)}/></Field>
    {value.mode==='dependent'&&<Field label="主检查项 Key"><input value={value.master||''} onChange={e=>update('master',e.target.value)}/></Field>}
    {value.mode==='calculated'&&<div className="span-two"><Field label="计算公式"><textarea className="code" rows={3} value={value.formula||''} onChange={e=>update('formula',e.target.value)}/></Field></div>}
   </FormSection>}
   {!isHost&&!isTemplate&&!isTrigger&&page!=='discovery'&&value.value_type==='log'&&<FormSection title="日志输出">
    <Field label="日志来源（source）" hint="例如 nginx；留空时继承 source 标签，默认 zabbix_agent。"><input value={value.source||''} placeholder="zabbix_agent" onChange={e=>update('source',e.target.value)}/></Field>
    <Field label="所属服务（service）" hint="例如 order-api；留空时继承 service 标签，否则跟随日志来源。"><input value={value.service||''} placeholder="跟随日志来源" onChange={e=>update('service',e.target.value)}/></Field>
   </FormSection>}
   {page==='discovery'&&<FormSection title="发现定义" description="宏路径、过滤、原型与覆盖规则统一定义，试跑可查看样本展开结果。"><div className="span-two"><JsonField onValidity={bad=>validity('discovery',bad)} label="发现规则 JSON" rows={14} value={value.discovery||{}} onChange={d=>update('discovery',d)}/></div></FormSection>}
   {isTrigger&&<>
    <FormSection title="问题与恢复"><Field label="事件名称" hint="留空使用名称。支持 {HOST.NAME}、{ITEM.VALUE}、{?last(//key)} 等宏。"><input value={value.event_name||''} onChange={e=>update('event_name',e.target.value)}/></Field><Field label="问题表达式"><textarea required className="code" rows={4} value={value.expression||''} onChange={e=>update('expression',e.target.value)}/></Field>{value.recovery_mode==='RECOVERY_EXPRESSION'&&<Field label="恢复表达式"><textarea className="code" rows={4} value={value.recovery_expression||''} onChange={e=>update('recovery_expression',e.target.value)}/></Field>}</FormSection>
    <FormSection title="级别与依赖"><Field label="严重程度"><select value={value.severity??0} onChange={e=>update('severity',Number(e.target.value))}>{['未分类','信息','警告','一般严重','严重','灾难'].map((v,i)=><option value={i} key={i}>{i} · {v}</option>)}</select></Field><Field label="恢复模式"><select value={value.recovery_mode||'EXPRESSION'} onChange={e=>update('recovery_mode',e.target.value)}><option value="EXPRESSION">问题条件不成立时恢复</option><option value="RECOVERY_EXPRESSION">使用恢复表达式</option><option value="NONE">不自动恢复</option></select></Field><Field label="依赖 Trigger ID" hint="逗号分隔"><input value={(value.dependencies||[]).join(', ')} onChange={e=>update('dependencies',e.target.value.split(',').map(v=>v.trim()).filter(Boolean))}/></Field></FormSection>
   </>}
   {!isHost&&!isTemplate&&<FormSection title="标签"><div className="span-two"><MappingField label="标签" value={value.tags||{}} original={initial.tags||{}} local={row.isNew?value.tags:row.local?.tags} onChange={v=>update('tags',v)} onValidity={bad=>validity('tags',bad)}/></div></FormSection>}
  </>}
  </fieldset>
  <footer className="editor-footer"><span><Icon name="info" size={14}/>{dirty?'修改尚未保存。':'保存后可继续编辑，或查看并应用更改。'}</span><div className="actions"><Button onClick={onCancel} type="button">返回列表</Button><Button primary disabled={busy||testing||invalidJSON||(!dirty&&!row.isNew)} type="submit">{busy?'正在保存…':'保存'}</Button></div></footer>
 </form>;
}
