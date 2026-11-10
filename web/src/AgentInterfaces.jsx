import React from 'react';
import {Button,Field} from './ui';

export default function AgentInterfaces({value=[],legacyAddress='',onChange}){
 const update=(index,patch)=>onChange(value.map((v,i)=>i===index?{...v,...patch}:v));
 function add(){
  let n=1;while(value.some(v=>v.id==='agent'+n))n++;
  onChange([...value,{id:'agent'+n,address:value.length?'':legacyAddress,main:!value.length}]);
 }
 return <div className="span-two">
  {value.length>0&&<p className="muted-text">未指定接口的被动检查使用主接口。各接口独立探测；认证设置由主机共享。</p>}
  {value.map((v,index)=><section className="snmp-interface" key={index} aria-label={'Agent 接口 '+(index+1)}>
   <div className="section-title"><h3>{v.id||'新接口'}</h3><Button quiet type="button" onClick={()=>onChange(value.filter((_,i)=>i!==index))}>移除接口</Button></div>
   <div className="form-grid">
    <Field label="接口标识"><input required aria-label={'Agent 接口 '+(index+1)+' 标识'} value={v.id||''} onChange={e=>update(index,{id:e.target.value})}/></Field>
    <Field label="被动端点" hint="IP 或 DNS 与端口；IPv6 使用 [地址]:10050"><input required aria-label={'Agent 接口 '+(index+1)+' 地址'} value={v.address||''} onChange={e=>update(index,{address:e.target.value})}/></Field>
    <Field label="默认选择"><label className="checkbox"><input type="radio" name="agent-main" checked={v.main===true||index===0&&!value.some(a=>a.main)} onChange={()=>onChange(value.map((a,i)=>({...a,main:i===index})))}/>主 Agent 接口</label></Field>
   </div>
  </section>)}
  <Button type="button" icon="plus" onClick={add}>添加 Agent 接口</Button>
 </div>;
}
