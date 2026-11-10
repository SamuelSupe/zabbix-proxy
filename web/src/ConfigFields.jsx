import React,{useRef,useState} from 'react';
import {Button} from './ui';

export function TemplateBindings({templates,value=[],exclude,onChange}){
 const [query,setQuery]=useState('');
 const names=[...new Set([...templates.map(t=>t.name),...value])].filter(name=>name!==exclude||value.includes(name));
 const shown=names.filter(name=>name.toLowerCase().includes(query.trim().toLowerCase()));
 return <div className="template-bindings"><div className="field"><input type="search" aria-label="查找可关联模板" placeholder="查找模板" value={query} onChange={e=>setQuery(e.target.value)}/></div><div className="binding-options">{shown.map(name=><label className="checkbox" key={name}><input type="checkbox" checked={value.includes(name)} onChange={e=>onChange(e.target.checked?[...value,name]:value.filter(v=>v!==name))}/>{name}{!templates.some(t=>t.name===name)&&<small>（未找到）</small>}</label>)}{!shown.length&&<p className="muted-text">{names.length?'没有匹配的模板':'还没有可关联的模板，可先保存并创建或导入模板。'}</p>}</div></div>;
}

export function MappingField({label,value={},original=value,local={},onChange,onValidity,macro=false}){
 const [rows,setRows]=useState(()=>Object.entries(value).flatMap(([key,value])=>(Array.isArray(value)?value:[value]).map(value=>({key,value}))).map((row,id)=>({...row,id}))),[error,setError]=useState('');
 const nextId=useRef(rows.length),initial=useRef(original);
 const hasInherited=rows.some(row=>Object.hasOwn(initial.current,row.key)&&!Object.hasOwn(local,row.key));
 function edit(next){
  setRows(next);
  const keys=next.map(row=>row.key.trim());
  const message=keys.some(key=>!key)?'请填写名称，或移除空行。':macro&&new Set(keys).size!==keys.length?'宏名称不能重复。':!macro&&new Set(next.map((row,i)=>JSON.stringify([keys[i],row.value]))).size!==next.length?'同名同值的标签不能重复。':macro&&keys.some(key=>!(key.length>3&&key.startsWith('{$')&&key.endsWith('}')))?'宏名称使用 {$NAME} 格式，也可包含上下文。':'';
  setError(message);onValidity(Boolean(message));
  if(!message){const result=Object.create(null);next.forEach((row,i)=>{const key=keys[i];if(macro||!Object.hasOwn(result,key))result[key]=row.value;else result[key]=[...(Array.isArray(result[key])?result[key]:[result[key]]),row.value];});onChange(result);}
 }
 return <div className="mapping-field"><div className="section-title"><h3>{label}</h3><Button type="button" quiet onClick={()=>edit([...rows,{id:nextId.current++,key:'',value:''}])}>添加{macro?'宏':'标签'}</Button></div>
  {!!rows.length&&<div className="table-scroll"><table><thead><tr><th>名称</th><th>值</th>{hasInherited&&<th>来源</th>}<th>操作</th></tr></thead><tbody>{rows.map((row,i)=>{const inherited=Object.hasOwn(initial.current,row.key)&&!Object.hasOwn(local,row.key);return <tr key={row.id}><td><input aria-label={label+' '+(i+1)+' 名称'} className="mono" placeholder={macro?'{$NAME}':'env'} readOnly={inherited} value={row.key} onChange={e=>edit(rows.map((r,j)=>j===i?{...r,key:e.target.value}:r))}/></td><td><input aria-label={label+' '+(i+1)+' 值'} value={row.value} onChange={e=>edit(rows.map((r,j)=>j===i?{...r,value:e.target.value}:r))}/></td>{hasInherited&&<td><small>{inherited?'继承 / 导入':'本地'}</small></td>}<td>{!inherited?<button type="button" className="text-button" aria-label={'移除'+label+' '+(i+1)} onClick={()=>edit(rows.filter((_,j)=>i!==j))}>移除</button>:<small title="继承值可在此覆盖；移除请修改原模板或导入来源。">可覆盖值</small>}</td></tr>;})}</tbody></table></div>}
  {error&&<p className="error-text" role="alert">{error}</p>}
 </div>;
}
