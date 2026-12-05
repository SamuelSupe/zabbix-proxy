import useFeedback from './useFeedback.js';
import {msg} from './i18n.js';
import React,{useEffect,useState} from 'react';
import {clone,sameValue} from './api';
import {Button,Field,Notice,State} from './ui';

const types={
 '0': "旧事件标签名",
 '1': "新事件标签名",
 '2': "新事件主机组",
 '3': "事件标签值匹配",
 '4': "旧事件标签值",
 '5': "新事件标签值"
};
const aliases=['OLD_EVENT_TAG','NEW_EVENT_TAG','NEW_EVENT_HOSTGROUP','EVENT_TAG_PAIR','OLD_EVENT_TAG_VALUE','NEW_EVENT_TAG_VALUE'];
function nextFormulaID(used){
 for(let n=0;;n++){
  let id='',x=n;
  do{id=String.fromCharCode(65+(x%26))+id;x=Math.floor(x/26)-1;}while(x>=0);
  if(!used.has(id))return id;
 }
}
function normalize(rule){const v=clone(rule);v.status=['1','DISABLED'].includes(v.status)?'1':'0';v.filter||={conditions:[]};v.filter.evaltype=({AND_OR:'0',AND:'1',OR:'2',FORMULA:'3',CUSTOM_EXPRESSION:'3'}[v.filter.evaltype]||v.filter.evaltype||'0');const used=new Set();v.filter.conditions=(v.filter.conditions||[]).map(c=>{const rawType=c?.type==null?'1':String(c.type);const fid=c.formulaid||nextFormulaID(used);used.add(fid);return {...c,type:aliases.includes(rawType)?String(aliases.indexOf(rawType)):rawType,operator:({EQUAL:'0',NOT_EQUAL:'1',LIKE:'2',NOT_LIKE:'3'}[c.operator]||c.operator||'0'),formulaid:fid};});v.operations=(v.operations||[]).map(o=>({...o,type:({CLOSE_OLD:'0',CLOSE_NEW:'1'}[o.type]||String(o.type))}));return v;}
export default function Correlations({workspace,busy,onSave,onDirtyChange,onReview,confirm}){
 const [editing,setEditing]=useState(null),[value,setValue]=useState(null),[error,setError]=useFeedback();
 const rules=workspace.effective?.correlations||[],local=workspace.draft.document.correlations||[];
 const dirty=value&&(!editing?.original||!sameValue(value,editing.original));
 useEffect(()=>onDirtyChange(Boolean(dirty)),[dirty,onDirtyChange]);
 async function open(rule){if(dirty&&!await confirm(msg("放弃尚未保存的规则修改？")))return;const original=rule?normalize(rule):null;setEditing({original,name:rule?.name||''});setValue(original||{name:'',status:'0',filter:{evaltype:'1',conditions:[{type:'1',tag:'',formulaid:'A'},{type:'3',oldtag:'',newtag:'',formulaid:'B'}]},operations:[{type:'0'}]});setError('');}
 function update(key,next){setValue(current=>({...current,[key]:next}));}
 function condition(i,changes){update('filter',{...value.filter,conditions:value.filter.conditions.map((c,j)=>i===j?{...c,...changes}:c)});}
 function changeConditionType(i,type){
  update('filter',{...value.filter,conditions:value.filter.conditions.map((c,j)=>{
   if(i!==j)return c;
   if(type==='3')return {formulaid:c.formulaid,type,oldtag:c.oldtag||'',newtag:c.newtag||''};
   if(type==='2')return {formulaid:c.formulaid,type,group:c.group||'',operator:['0','1'].includes(c.operator)?c.operator:'0'};
   if(type==='4'||type==='5')return {formulaid:c.formulaid,type,tag:c.tag||'',operator:['0','1','2','3'].includes(c.operator)?c.operator:'0',value:c.value||''};
   return {formulaid:c.formulaid,type,tag:c.tag||''};
  })});
 }
 async function submit(event){event.preventDefault();setError('');if(!value.operations.length){setError("至少选择一个关联操作。");return;}const name=value.name.trim();if(!name){setError("请填写关联规则名称。");return;}if(!editing.name&&(rules.some(r=>r.name===name)||local.some(r=>r.name===name))){setError("已存在同名关联规则。");return;}const next={...value,name};const doc=clone(workspace.draft.document);doc.correlations||=[];const index=doc.correlations.findIndex(r=>r.name===editing.name);if(index<0)doc.correlations.push(next);else doc.correlations[index]=next;const ok=await onSave(doc);if(ok){setValue(null);setEditing(null);}}
 async function remove(){if(!await confirm(msg("移除本地定义后将恢复 Server 来源规则；已有问题不会被此操作直接关闭。"),msg("移除本地定义"),msg("取消")))return;const doc=clone(workspace.draft.document);doc.correlations=(doc.correlations||[]).filter(r=>r.name!==editing.name);if(!doc.correlations.length)delete doc.correlations;const ok=await onSave(doc);if(ok){setValue(null);setEditing(null);}}
 if(!value)return <><div className="section-title"><p className="muted-text">{msg("新问题产生时，按标签或主机组匹配并关闭旧问题或新问题。只处理网关管理范围内的问题。")}</p><Button primary onClick={()=>open(null)} disabled={busy}>{msg("新建关联规则")}</Button></div><div className="table-scroll"><table><thead><tr><th>{msg("名称")}</th><th>{msg("条件")}</th><th>{msg("操作")}</th><th>{msg("来源")}</th><th>{msg("状态")}</th><th>{msg("管理")}</th></tr></thead><tbody>{rules.map(rule=>{const r=normalize(rule);return <tr key={r.name}><td>{r.name}</td><td>{msg("{0} 项", r.filter.conditions.length)}</td><td>{r.operations.map(o=>o.type==='0'?msg("关闭旧问题"):msg("关闭新问题")).join(msg("、"))}</td><td>{local.some(v=>v.name===r.name)?msg("本地定义"):msg("Server 同步")}</td><td><State enabled={r.status==='0'}/></td><td><Button onClick={()=>open(rule)}>{msg("编辑 {0}", r.name)}</Button></td></tr>})}{!rules.length&&<tr><td colSpan="6">{msg("暂无关联规则。可新建本地规则，或在 Zabbix Server 设置中启用同步。")}</td></tr>}</tbody></table></div>{workspace.draft.saved&&<Button onClick={onReview}>{msg("查看更改")}</Button>}</>;
 return <form className="editor" onSubmit={submit}><div className="editor-body"><fieldset className="form-section" disabled={busy}><legend>{msg("关联规则")}</legend><div className="form-grid"><Field label={msg("名称")}><input required readOnly={Boolean(editing.name)} value={value.name} onChange={e=>update('name',e.target.value)}/></Field><Field label={msg("状态")}><select value={value.status} onChange={e=>update('status',e.target.value)}><option value="0">{msg("已启用")}</option><option value="1">{msg("已禁用")}</option></select></Field><Field label={msg("条件计算")}><select value={value.filter.evaltype} onChange={e=>{const next={...value.filter,evaltype:e.target.value};if(e.target.value!=='3')delete next.formula;update('filter',next);}}>{[['0',msg("不同类型且、相同类型或")],['1',msg("全部满足")],['2',msg("任一满足")],['3',msg("自定义表达式")]].map(([id,label])=><option key={id} value={id}>{label}</option>)}</select></Field>{value.filter.evaltype==='3'&&<Field label={msg("表达式")} hint={msg("使用条件标识和 and、or、not，例如 A and (B or not C)。")}><input required value={value.filter.formula||''} onChange={e=>update('filter',{...value.filter,formula:e.target.value})}/></Field>}</div>
 {value.filter.conditions.map((c,i)=><fieldset className="form-section" key={i}><legend>{msg("条件 {0}", i+1)}</legend><div className="form-grid"><Field label={msg("标识")}><input required pattern="[A-Z]+" value={c.formulaid} onChange={e=>condition(i,{formulaid:e.target.value})}/></Field><Field label={msg("条件类型")}><select value={c.type} onChange={e=>changeConditionType(i,e.target.value)}>{Object.entries(types).map(([id,label])=><option value={id} key={id}>{msg(label)}</option>)}</select></Field>
 {c.type==='3'?<><Field label={msg("旧事件标签名")}><input required value={c.oldtag||''} onChange={e=>condition(i,{oldtag:e.target.value})}/></Field><Field label={msg("新事件标签名")}><input required value={c.newtag||''} onChange={e=>condition(i,{newtag:e.target.value})}/></Field></>:c.type==='2'?<Field label={msg("主机组名称")} hint={msg("包含下级主机组。")}><input required value={c.group||''} onChange={e=>condition(i,{group:e.target.value})}/></Field>:<Field label={msg("标签名")}><input required value={c.tag||''} onChange={e=>condition(i,{tag:e.target.value})}/></Field>}
 {['2','4','5'].includes(c.type)&&<Field label={msg("比较方式")}><select value={c.operator||'0'} onChange={e=>condition(i,{operator:e.target.value})}>{[['0',msg("等于")],['1',msg("不等于")],...(['4','5'].includes(c.type)?[['2',msg("包含")],['3',msg("不包含")]]:[])].map(([id,label])=><option key={id} value={id}>{label}</option>)}</select></Field>}{['4','5'].includes(c.type)&&<Field label={msg("标签值")}><input value={c.value||''} onChange={e=>condition(i,{value:e.target.value})}/></Field>}</div><Button type="button" disabled={value.filter.conditions.length===1} onClick={()=>update('filter',{...value.filter,conditions:value.filter.conditions.filter((_,j)=>i!==j)})}>{msg("移除此条件")}</Button></fieldset>)}
 <Button type="button" disabled={value.filter.conditions.length>=100} onClick={()=>{const used=new Set(value.filter.conditions.map(c=>c.formulaid));update('filter',{...value.filter,conditions:[...value.filter.conditions,{type:'1',tag:'',formulaid:nextFormulaID(used)}]});}}>{msg("添加条件")}</Button>
 <div className="field" role="group" aria-label={msg("关联操作")}><span>{msg("关联操作")}</span>{[['0',msg("关闭匹配的旧问题")],['1',msg("关闭新问题")]].map(([type,label])=><label className="checkbox" key={type}><input type="checkbox" checked={value.operations.some(o=>o.type===type)} onChange={e=>update('operations',e.target.checked?[...value.operations,{type}]:value.operations.filter(o=>o.type!==type))}/>{label}</label>)}</div>
 {value.operations.some(o=>o.type==='0')&&!value.filter.conditions.some(c=>['0','3','4'].includes(c.type))&&<Notice>{msg("当前没有旧事件条件，可能关闭管理范围内所有旧问题。建议添加标签值匹配条件。")}</Notice>}
 {error&&<Notice error>{error}</Notice>}</fieldset></div><footer className="editor-footer"><span>{msg("保存后查看差异，确认应用才会生效。")}</span><div className="actions">{editing.name&&local.some(r=>r.name===editing.name)&&<Button type="button" onClick={remove} disabled={busy}>{msg("移除本地定义")}</Button>}<Button type="button" onClick={async()=>{if(!dirty||await confirm(msg("放弃尚未保存的规则修改？"))){setValue(null);setEditing(null);}}}>{msg("返回列表")}</Button><Button primary type="submit" disabled={busy||!dirty}>{msg("保存")}</Button></div></footer></form>;
}
