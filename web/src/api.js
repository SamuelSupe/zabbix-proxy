import {msg} from './i18n.js';
export async function api(path,method='GET',body,{signal}={}){
 const response=await fetch('/console/api/'+path,{method,credentials:'same-origin',signal,headers:body?{'Content-Type':'application/json'}:{},body:body?JSON.stringify(body):undefined});
 const text=await response.text();
 let value=null;
 if(text){try{value=JSON.parse(text);}catch{}}
 if(!response.ok){
  const error=new Error(value?.error||text.trim()||"请求失败");
  error.status=response.status;
  if(value?.preview)error.preview=value.preview;
  throw error;
 }
 if(value===null&&text.trim())throw new Error("响应格式无效");
 return value;
}
export function parseCommaList(text=''){
 return String(text).split(',').map(v=>v.trim()).filter(Boolean);
}
export function triggerIdentity(trigger){
 return trigger?.id||trigger?.name||'';
}
export function defaultScopedObject(page,workspace,owner={}){
 if(page==='triggers')return {id:'',name:'',expression:'',severity:2,enabled:true};
 let value={key:'',name:'',mode:'active',value_type:page==='discovery'?'text':'float',delay:'60s',enabled:true,...(page==='discovery'?{discovery:{lifetime:'1d',item_prototypes:[],trigger_prototypes:[]}}:{})};
 if(owner?.host&&!owner?.template&&hasSNMP(workspace?.effective?.hosts?.find(h=>h.host===owner.host))&&['items','discovery'].includes(page)){
  value={...value,mode:'snmp',snmp_oid:'',value_type:page==='discovery'?'text':'uint'};
 }
 return value;
}
export const clone=value=>structuredClone(value);
export const pretty=value=>JSON.stringify(value,null,2);
export const modes={
 active: "Agent 主动",
 passive: "Agent 被动",
 icmp:'ICMP',
 snmp:'SNMP agent',
 snmptrap:'SNMP trap',
 dependent: "依赖项",
 calculated: "计算项",
 internal: "内部可用性",
 nested: "嵌套发现"
};
export const transports={
 unencrypted: "明文",
 psk:'TLS-PSK',
 cert: "证书"
};
export const titles={
 hosts: "主机",
 snmp:'SNMP',
 templates: "模板",
 items: "检查项",
 discovery: "发现规则",
 triggers: "触发器",
 correlations: "事件关联",
 dashboard:"仪表板",
 publish: "配置",
 dataway: "转发目标配置",
 zabbix:'Zabbix Server'
};
export const hasSNMP=host=>Boolean(host?.snmp_interfaces?.length);
export const hasAgent=host=>!hasSNMP(host)||Boolean(host.agent_interfaces?.length||host.address||host.allowed_ips?.length||(host.items||[]).some(it=>!it.mode||['active','passive'].includes(it.mode)));
export const ownerPage=(workspace,host)=>hasSNMP(workspace.effective?.hosts?.find(h=>h.host===host))?'snmp':'hosts';
export const REDACTED='<redacted>';
const runtimeFields=new Set([
 'original_key','discovery_parent','discovery_seen','discovery_disabled',
 'discovery_key','discovery_macros','discovery_owner','discovery_prototype',
 'discovery_identity','discovery_definition','declared_macro_keys',
 'api_source_id','api_selection_name','state_identity','macro_priority',
 'manual_enabled','auto_id','lld_context','regular_expressions',
 'template_catalog','global_macros','timezone','tls','base','host_object_item'
]);
const userMapFields=new Set(['macros','tags','inventory','macro_paths']);
export function cleanObject(value){
 if(Array.isArray(value))return value.filter(v=>!v?.host_object_item).map(cleanObject);
 if(!value||typeof value!=='object')return value;
 const out={};
 for(const [key,v] of Object.entries(value)){
  if(runtimeFields.has(key))continue;
  if(key==='semantics_version'&&Object.hasOwn(value,'key'))continue;
  if(key==='id'&&typeof v==='number')continue;
  out[key]=userMapFields.has(key)?clone(v):cleanObject(v);
 }
 return out;
}
export function rowsFor(workspace,page,templateScope=''){
 const hosts=workspace?.effective?.hosts||[],local=workspace?.draft?.document||{};
 if(page==='hosts'||page==='snmp')return hosts.filter(page==='snmp'?hasSNMP:hasAgent).map(host=>({value:host,host:host.host,local:(local.hosts||[]).find(h=>h.host===host.host),key:host.host}));
 if(page==='templates')return (workspace?.effective?.templates||[]).map(t=>({value:t,local:(local.templates||[]).find(v=>v.name===t.name),key:t.name}));
 const owners=templateScope?(workspace?.effective?.templates||[]).filter(t=>t.name===templateScope).map(t=>({value:t,template:t.name})):
  hosts.map(h=>({value:h,host:h.host}));
 return owners.flatMap(owner=>(page==='triggers'?owner.value.triggers||[]:owner.value.items||[]).filter(v=>!v.host_object_item).filter(v=>page==='discovery'?v.discovery:page==='items'?!v.discovery:true).map(value=>{
  const container=owner.template?(local.templates||[]).find(t=>t.name===owner.template):(local.hosts||[]).find(h=>h.host===owner.host);
  return {value,host:owner.host,template:owner.template,disabledByHost:owner.host&&owner.value.enabled===false,key:JSON.stringify([owner.template?'template':'host',owner.template||owner.host,value.key||value.id||value.name]),local:(container?.[page==='triggers'?'triggers':'items']||[]).find(v=>page==='triggers'?(v.id||v.name)===(value.id||value.name):v.key===value.key)};
 }));
}
export function putObject(document,page,row,value){
 const doc=clone(document&&typeof document==='object'&&!Array.isArray(document)?document:{});
 if(['hosts','snmp','templates'].includes(page)){
  const collection=page==='templates'?'templates':'hosts',identity=page==='templates'?'name':'host';doc[collection]||=[];
  const index=row?.isNew?-1:doc[collection].findIndex(v=>v[identity]===row?.value?.[identity]);
  if(index<0)doc[collection].push(value);else doc[collection][index]=value;
 }else{
  const owners=row.template?'templates':'hosts',identity=row.template?'name':'host',name=row.template||row.host;
  doc[owners]||=[];let host=doc[owners].find(h=>h[identity]===name);if(!host){host={[identity]:name};doc[owners].push(host);}
  const collection=page==='triggers'?'triggers':'items';host[collection]||=[];
  const index=row?.isNew?-1:host[collection].findIndex(v=>page==='triggers'?(v.id||v.name)===(row.value.id||row.value.name):v.key===row.value.key);
  if(index<0)host[collection].push(value);else host[collection][index]=value;
 }
 return doc;
}
export function removeObject(document,page,row){
 const doc=clone(document&&typeof document==='object'&&!Array.isArray(document)?document:{});
 if(page==='hosts'||page==='snmp')doc.hosts=(doc.hosts||[]).filter(h=>h.host!==row.value.host);
 else if(page==='templates')doc.templates=(doc.templates||[]).filter(t=>t.name!==row.value.name);
 else {const host=row.template?(doc.templates||[]).find(t=>t.name===row.template):(doc.hosts||[]).find(h=>h.host===row.host),collection=page==='triggers'?'triggers':'items';if(host)host[collection]=(host[collection]||[]).filter(v=>!v.host_object_item).filter(v=>page==='triggers'?(v.id||v.name)!==(row.value.id||row.value.name):v.key!==row.value.key);}
 return doc;
}
export function hasDuplicateIdentity(workspace,page,row,edited){
 const doc=workspace?.draft?.document||{};
 if(['hosts','snmp'].includes(page))return (doc.hosts||[]).some(h=>h?.host===edited.host)||(workspace?.effective?.hosts||[]).some(h=>h?.host===edited.host);
 if(page==='templates')return (doc.templates||[]).some(t=>t?.name===edited.name)||(workspace?.effective?.templates||[]).some(t=>t?.name===edited.name);
 const collection=page==='triggers'?'triggers':'items';
 const match=v=>page==='triggers'?triggerIdentity(v)===triggerIdentity(edited):v?.key===edited.key;
 const localOwner=row.template?(doc.templates||[]).find(t=>t?.name===row.template):(doc.hosts||[]).find(h=>h?.host===row.host);
 const effOwner=row.template?(workspace?.effective?.templates||[]).find(t=>t?.name===row.template):(workspace?.effective?.hosts||[]).find(h=>h?.host===row.host);
 return (localOwner?.[collection]||[]).some(match)||(effOwner?.[collection]||[]).some(v=>!v?.host_object_item&&match(v));
}
export const stepNames={
 SNMP_WALK_VALUE: "SNMP walk 取值",
 SNMP_WALK_TO_JSON: "SNMP walk 转 JSON",
 SNMP_GET_VALUE: "SNMP get 格式转换",
 MULTIPLIER: "自定义倍数",
 JSONPATH:'JSONPath',
 XMLPATH:'XPath',
 JAVASCRIPT:'JavaScript',
 REGEX: "正则表达式",
 TRIM: "去除两端字符",
 LTRIM: "去除左侧字符",
 RTRIM: "去除右侧字符",
 REPLACE: "字符串替换",
 BOOL_TO_DECIMAL: "布尔值转十进制",
 OCTAL_TO_DECIMAL: "八进制转十进制",
 HEX_TO_DECIMAL: "十六进制转十进制",
 SIMPLE_CHANGE: "简单变化",
 CHANGE_PER_SECOND: "每秒变化率",
 DISCARD_UNCHANGED: "丢弃未变化的值",
 DISCARD_UNCHANGED_HEARTBEAT: "丢弃未变化的值（心跳）",
 VALIDATE_RANGE: "范围检查",
 VALIDATE_REGEX: "正则匹配检查",
 VALIDATE_NOT_REGEX: "正则不匹配检查",
 ERROR_FIELD_JSON: "JSON 错误字段",
 ERROR_FIELD_XML: "XML 错误字段",
 ERROR_FIELD_REGEX: "正则错误检查",
 CSV_TO_JSON: "CSV 转 JSON",
 CHECK_NOT_SUPPORTED: "检查不支持的值"
};

export const scopedPages=['items','discovery','triggers'];
export function parseRoute(hash=''){
 const [path,query='']=hash.replace(/^#\/?/,'').split('?');
 const page=Object.hasOwn(titles,path)?path:(path?'hosts':'dashboard');
 const params=new URLSearchParams(query),template=scopedPages.includes(page)?params.get('template')||'':'';
 return {page,template,host:scopedPages.includes(page)&&!template?params.get('host')||'':''};
}
export function routeHash({page,host='',template=''}){
 const target=Object.hasOwn(titles,page)?page:'hosts';
 const query=scopedPages.includes(target)&&(template||host)?'?'+new URLSearchParams(template?{template}:{host}).toString():'';
 return '#/'+target+query;
}
export function sameValue(a,b){
 if(Object.is(a,b))return true;
 if(!a||!b||typeof a!=='object'||typeof b!=='object'||Array.isArray(a)!==Array.isArray(b))return false;
 const keys=Object.keys(a);
 return keys.length===Object.keys(b).length&&keys.every(key=>Object.hasOwn(b,key)&&sameValue(a[key],b[key]));
}
function pruneInheritedSNMPRedacted(interfaces,localInterfaces){
 if(!Array.isArray(interfaces))return;
 const locals=Array.isArray(localInterfaces)?localInterfaces:[];
 for(const iface of interfaces){
  if(!iface||typeof iface!=='object')continue;
  const localIface=locals.find(v=>v?.id&&v.id===iface.id);
  for(const secretKey of ['community','auth_passphrase','priv_passphrase']){
   if(iface[secretKey]===REDACTED&&!localIface?.[secretKey])delete iface[secretKey];
  }
 }
}
function pruneInheritedDiscoveryRedacted(discovery,localDiscovery){
 if(!discovery||typeof discovery!=='object')return;
 if(Array.isArray(discovery.item_prototypes)){
  const localProtos=Array.isArray(localDiscovery?.item_prototypes)?localDiscovery.item_prototypes:[];
  for(const proto of discovery.item_prototypes){
   if(proto?.discovery){
    const localProto=localProtos.find(p=>p?.key&&p.key===proto.key);
    pruneInheritedDiscoveryRedacted(proto.discovery,localProto?.discovery);
   }
  }
 }
 if(Array.isArray(discovery.host_prototypes)){
  const localHPs=Array.isArray(localDiscovery?.host_prototypes)?localDiscovery.host_prototypes:[];
  for(const hp of discovery.host_prototypes){
   const cfg=hp?.configuration;
   if(!cfg||typeof cfg!=='object')continue;
   const localCfg=localHPs.find(h=>h?.id&&h.id===hp.id)?.configuration;
   pruneInheritedSNMPRedacted(cfg.snmp_interfaces,localCfg?.snmp_interfaces);
   if(cfg.macros&&typeof cfg.macros==='object'&&!Array.isArray(cfg.macros)){
    for(const [k,v] of Object.entries(cfg.macros)){
     if(v===REDACTED&&!Object.hasOwn(localCfg?.macros||{},k))delete cfg.macros[k];
    }
   }
  }
 }
}
export function localOverride(initial,edited,local,identity,isNew=false){
 if(isNew)return clone(edited);
 const patch=clone(local||{});
 for(const key of new Set([...Object.keys(initial),...Object.keys(edited)])){
  if(sameValue(initial[key],edited[key]))continue;
  if(!Object.hasOwn(edited,key)){delete patch[key];continue;}
  const mapping=value=>value&&typeof value==='object'&&!Array.isArray(value);
  if(['macros','tags'].includes(key)&&mapping(edited[key])&&mapping(initial[key])){
   if(!Object.keys(edited[key]).length){patch[key]={};continue;}
   const values=clone(local?.[key]||{});
   for(const entry of new Set([...Object.keys(initial[key]),...Object.keys(edited[key])])){
    if(sameValue(initial[key][entry],edited[key][entry]))continue;
    if(Object.hasOwn(edited[key],entry)){
     if(entry==='__proto__')Object.defineProperty(values,entry,{value:edited[key][entry],enumerable:true,configurable:true,writable:true});
     else values[entry]=edited[key][entry];
    }else delete values[entry];
   }
   if(Object.keys(values).length)patch[key]=values;else delete patch[key];
  }else{
   patch[key]=clone(edited[key]);
   if(key==='snmp_interfaces')pruneInheritedSNMPRedacted(patch[key],local?.snmp_interfaces);
   else if(key==='discovery')pruneInheritedDiscoveryRedacted(patch[key],local?.discovery);
  }
 }
 patch[identity]=edited[identity];
 return patch;
}
export function filterRows(rows,{host='',state='all',source='all',query=''}={}){
 const text=query.trim().toLowerCase();
 return rows.filter(row=>(!host||row.host===host)&&
  (state==='all'||(state==='enabled')===(row.value.enabled!==false&&!row.disabledByHost))&&
  (source==='all'||(source==='local')===Boolean(row.local))&&
  [row.value.host,row.value.name,row.value.key,row.value.id,row.host,row.template,row.value.tags,row.local?msg("本地定义"):msg("继承 导入")].filter(v=>v!==undefined&&v!==null).map(v=>typeof v==='object'?JSON.stringify(v):String(v)).join(' ').toLowerCase().includes(text));
}

export function boundHosts(workspace,template){
 const templates=workspace.effective?.templates||[];
 function includes(names,seen=new Set()){
  return (names||[]).some(name=>{
   if(name===template)return true;
   if(seen.has(name))return false;
   seen.add(name);return includes(templates.find(t=>t.name===name)?.templates,seen);
  });
 }
 return (workspace.effective?.hosts||[]).filter(h=>includes(h.templates));
}

export function agentAuthSummary(host){
 const connect=host.tls_connect||host.transport||'unencrypted';
 const accept=host.tls_accept||[host.transport||'unencrypted'];
 return host.tls_connect||host.tls_accept?msg("连接 {0}；接收 {1}", msg(transports[connect]), accept.map(v=>msg(transports[v])).join(msg("、"))):msg(transports[connect]);
}

const correlationAliases=['OLD_EVENT_TAG','NEW_EVENT_TAG','NEW_EVENT_HOSTGROUP','EVENT_TAG_PAIR','OLD_EVENT_TAG_VALUE','NEW_EVENT_TAG_VALUE'];
export function nextFormulaID(used){
 for(let n=0;;n++){
  let id='',x=n;
  do{id=String.fromCharCode(65+(x%26))+id;x=Math.floor(x/26)-1;}while(x>=0);
  if(!used.has(id))return id;
 }
}
export function normalizeCorrelation(rule){
 const v=clone(rule);
 v.status=['1','DISABLED'].includes(v.status)?'1':'0';
 v.filter||={conditions:[]};
 v.filter.evaltype=({AND_OR:'0',AND:'1',OR:'2',FORMULA:'3',CUSTOM_EXPRESSION:'3'}[v.filter.evaltype]||v.filter.evaltype||'0');
 const conditions=v.filter.conditions||[];
 const used=new Set(conditions.map(c=>c?.formulaid).filter(Boolean));
 v.filter.conditions=conditions.map(c=>{
  const rawType=c?.type==null?'1':String(c.type);
  const fid=c?.formulaid||nextFormulaID(used);
  used.add(fid);
  return {...c,type:correlationAliases.includes(rawType)?String(correlationAliases.indexOf(rawType)):rawType,operator:({EQUAL:'0',NOT_EQUAL:'1',LIKE:'2',NOT_LIKE:'3'}[c?.operator]||c?.operator||'0'),formulaid:fid};
 });
 v.operations=(v.operations||[]).map(o=>({...o,type:({CLOSE_OLD:'0',CLOSE_NEW:'1'}[o.type]||String(o.type))}));
 return v;
}

export function initialForwardConfig(doc){
 const src=doc?.zabbix_forward||{};
 return {
  enabled:Boolean(src.enabled),
  address:src.address||'',
  timeout:src.timeout||'5s',
  max_queue:src.max_queue||10000,
  batch:src.batch||250,
  workers:src.workers||4,
  forward_heartbeat:src.forward_heartbeat==null?true:Boolean(src.forward_heartbeat),
  tls_mode:src.tls_mode||'unencrypted',
  psk_identity:src.psk_identity||'',
  psk_file:src.psk_file||'',
  hosts:Array.isArray(src.hosts)?src.hosts:[]
 };
}
function numOr(value,fallback){
 if(value===''||value===null||value===undefined)return fallback;
 const n=Number(value);
 return Number.isFinite(n)?n:fallback;
}
export function buildForwardPayload(forward){
 return {
  enabled:Boolean(forward.enabled),
  address:String(forward.address||'').trim(),
  timeout:String(forward.timeout||'').trim()||'5s',
  max_queue:numOr(forward.max_queue,10000),
  batch:numOr(forward.batch,250),
  workers:numOr(forward.workers,4),
  forward_heartbeat:Boolean(forward.forward_heartbeat),
  tls_mode:forward.tls_mode||'unencrypted',
  psk_identity:String(forward.psk_identity||'').trim(),
  psk_file:String(forward.psk_file||'').trim(),
  hosts:[...new Set(forward.hosts||[])].sort()
 };
}
export function submitForwardConfig(forward,initialFwd){
 if(forward.enabled)return buildForwardPayload(forward);
 const hasPersisted=Boolean(initialFwd&&(initialFwd.address.trim()||initialFwd.psk_identity.trim()||initialFwd.psk_file.trim()||initialFwd.hosts.length));
 return hasPersisted?buildForwardPayload({...initialFwd,enabled:false}):null;
}
