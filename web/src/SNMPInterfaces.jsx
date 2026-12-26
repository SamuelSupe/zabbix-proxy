import {msg} from './i18n.js';
import React from 'react';
import {REDACTED} from './api';
import {Button,CommaListInput,Field} from './ui';

const authProtocols=['MD5','SHA1','SHA224','SHA256','SHA384','SHA512'];
const privProtocols=['DES','AES128','AES192','AES256','AES192C','AES256C'];

export default function SNMPInterfaces({value=[],original=[],onChange}){
 const update=(index,patch)=>onChange(value.map((row,i)=>{if(i!==index)return row;const next={...row,...patch};for(const [k,v] of Object.entries(patch)){if(v===undefined)delete next[k];}return next;}));
 const isRedacted=v=>v===REDACTED;
 const stored=(row,key)=>Boolean(row[key+'_file']||isRedacted(row[key]));
 function secret(index,key,next){
  const row={...value[index]};
  const base=original.find(o=>o?.id&&o.id===row.id);
  if(next===''){
   if(base&&isRedacted(base[key]))row[key]=REDACTED;
   else delete row[key];
   if(base?.[key+'_file'])row[key+'_file']=base[key+'_file'];
  }else{
   row[key]=next;
   delete row[key+'_file'];
  }
  onChange(value.map((v,i)=>i===index?row:v));
 }
 function add(){let n=1;while(value.some(v=>v.id==='snmp'+n))n++;onChange([...value,{id:'snmp'+n,address:'',version:'2c',main:!value.length,max_repetitions:10,combined_requests:true}]);}
 return <fieldset className="form-section"><legend>{msg("SNMP 接口")}</legend>
  <p className="muted-text">{msg("同一主机可配置多个接口。检查项未指定接口时使用主接口；SNMP 主机不需要安装 Agent。")}</p>
  {value.map((row,index)=><section key={index} className="snmp-interface" aria-label={msg("SNMP 接口 {0}", index+1)}>
   <div className="section-title"><h3>{row.id||msg("新接口")}</h3><Button quiet type="button" onClick={()=>onChange(value.filter((_,i)=>i!==index))}>{msg("移除接口")}</Button></div>
   <div className="form-grid">
    <Field label={msg("接口标识")}><input required aria-label={msg("SNMP 接口 {0} 标识", index+1)} value={row.id||''} onChange={e=>update(index,{id:e.target.value})}/></Field>
    <Field label={msg("设备地址")} hint={msg("IP 或 DNS 与端口；IPv6 使用 [地址]:161")}><input required aria-label={msg("SNMP 接口 {0} 地址", index+1)} placeholder="10.0.1.21:161" value={row.address||''} onChange={e=>update(index,{address:e.target.value})}/></Field>
    <Field label={msg("SNMP 版本")}><select aria-label={msg("SNMP 接口 {0} 版本", index+1)} value={row.version||'2c'} onChange={e=>update(index,{version:e.target.value})}><option value="1">SNMPv1</option><option value="2c">SNMPv2c</option><option value="3">SNMPv3</option></select></Field>
    <Field label={msg("默认选择")}><label className="checkbox"><input type="radio" name="snmp-main" checked={row.main===true||index===0&&!value.some(v=>v.main)} onChange={()=>onChange(value.map((v,i)=>({...v,main:i===index})))}/>{msg("主 SNMP 接口")}</label></Field>
    {row.version!=='3'?<Field label={msg("团体名")} hint={row.community_file?msg("已配置凭据文件，留空沿用。"):isRedacted(row.community)?msg("已配置凭据，留空沿用。"):msg("保存时写入私有文件。")}><input type="password" autoComplete="new-password" aria-label={msg("SNMP 接口 {0} Community", index+1)} value={isRedacted(row.community)?'':row.community||''} placeholder={stored(row,'community')?msg("已保存凭据"):''} onChange={e=>secret(index,'community',e.target.value)}/></Field>:<>
     <Field label={msg("安全名称")}><input value={row.security_name||''} onChange={e=>update(index,{security_name:e.target.value})}/></Field>
     <Field label={msg("安全级别")}><select aria-label={msg("SNMPv3 安全级别")} value={row.security_level||'noAuthNoPriv'} onChange={e=>update(index,{security_level:e.target.value})}><option value="noAuthNoPriv">noAuthNoPriv</option><option value="authNoPriv">authNoPriv</option><option value="authPriv">authPriv</option></select></Field>
     {row.security_level&&row.security_level!=='noAuthNoPriv'&&<><Field label={msg("认证协议")}><select value={row.auth_protocol||'MD5'} onChange={e=>update(index,{auth_protocol:e.target.value})}>{authProtocols.map(p=><option key={p}>{p}</option>)}</select></Field><Field label={msg("认证口令")} hint={msg("至少 8 字节；已配置时留空沿用。")}><input type="password" autoComplete="new-password" value={isRedacted(row.auth_passphrase)?'':row.auth_passphrase||''} placeholder={stored(row,'auth_passphrase')?msg("已保存凭据"):''} onChange={e=>secret(index,'auth_passphrase',e.target.value)}/></Field></>}
     {row.security_level==='authPriv'&&<><Field label={msg("加密协议")}><select value={row.priv_protocol||'DES'} onChange={e=>update(index,{priv_protocol:e.target.value})}>{privProtocols.map(p=><option key={p}>{p}</option>)}</select></Field><Field label={msg("加密口令")} hint={msg("至少 8 字节；已配置时留空沿用。")}><input type="password" autoComplete="new-password" value={isRedacted(row.priv_passphrase)?'':row.priv_passphrase||''} placeholder={stored(row,'priv_passphrase')?msg("已保存凭据"):''} onChange={e=>secret(index,'priv_passphrase',e.target.value)}/></Field></>}
     <Field label={msg("上下文名称")}><input value={row.context_name||''} onChange={e=>update(index,{context_name:e.target.value})}/></Field>
    </>}
   </div>
   <details><summary>{msg("请求选项、凭据引用与 Trap 来源")}</summary><div className="form-grid">
    <Field label={msg("传输方式")}><select value={row.transport||'udp'} onChange={e=>update(index,{transport:e.target.value})}><option value="udp">UDP</option><option value="tcp">TCP</option></select></Field>
    <Field label={msg("最大重复次数")} hint={msg("v2c/v3 的 walk 与 discovery；1–2147483647")}><input type="number" min="1" max="2147483647" placeholder="10" value={row.max_repetitions??''} onChange={e=>update(index,{max_repetitions:e.target.value===''?undefined:Number(e.target.value)})}/></Field>
    <Field label={msg("重试次数")}><input type="number" min="0" max="5" placeholder="1" value={row.retries??''} onChange={e=>update(index,{retries:e.target.value===''?undefined:Number(e.target.value)})}/></Field>
    <Field label={msg("普通 OID 请求")}><label className="checkbox"><input type="checkbox" checked={row.combined_requests!==false} onChange={e=>update(index,{combined_requests:e.target.checked})}/>{msg("合并请求")}</label></Field>
    {(row.version==='3'?['auth_passphrase','priv_passphrase']:['community']).map(key=><Field key={key} label={{community:msg("Community 文件"),auth_passphrase:msg("认证口令文件"),priv_passphrase:msg("加密口令文件")}[key]}><input value={row[key+'_file']||''} onChange={e=>update(index,{[key+'_file']:e.target.value||undefined,[key]:e.target.value?undefined:row[key]})}/></Field>)}
    <Field label={msg("允许的 Trap 来源")} hint={msg("留空使用设备地址；也可填写 IP、DNS 或 CIDR，逗号分隔。")}><CommaListInput value={row.trap_sources||[]} onChange={v=>update(index,{trap_sources:v})}/></Field>
   </div></details>
  </section>)}
  <Button type="button" icon="plus" onClick={add}>{msg("添加 SNMP 接口")}</Button>
 </fieldset>;
}
