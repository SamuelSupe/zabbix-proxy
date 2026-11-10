import React from 'react';
import {Button,Field} from './ui';

const authProtocols=['MD5','SHA1','SHA224','SHA256','SHA384','SHA512'];
const privProtocols=['DES','AES128','AES192','AES256','AES192C','AES256C'];

export default function SNMPInterfaces({value=[],onChange}){
 const update=(index,patch)=>onChange(value.map((row,i)=>i===index?{...row,...patch}:row));
 function secret(index,key,next){
  const row={...value[index],[key]:next};if(next)delete row[key+'_file'];onChange(value.map((v,i)=>i===index?row:v));
 }
 function add(){let n=1;while(value.some(v=>v.id==='snmp'+n))n++;onChange([...value,{id:'snmp'+n,address:'',version:'2c',main:!value.length,max_repetitions:10,combined_requests:true}]);}
 return <fieldset className="form-section"><legend>SNMP 接口</legend>
  <p className="muted-text">同一主机可配置多个接口。检查项未指定接口时使用主接口；SNMP 主机不需要安装 Agent。</p>
  {value.map((row,index)=><section key={index} className="snmp-interface" aria-label={'SNMP 接口 '+(index+1)}>
   <div className="section-title"><h3>{row.id||'新接口'}</h3><Button quiet type="button" onClick={()=>onChange(value.filter((_,i)=>i!==index))}>移除接口</Button></div>
   <div className="form-grid">
    <Field label="接口标识"><input required aria-label={'SNMP 接口 '+(index+1)+' 标识'} value={row.id||''} onChange={e=>update(index,{id:e.target.value})}/></Field>
    <Field label="设备地址" hint="IP 或 DNS 与端口；IPv6 使用 [地址]:161"><input required aria-label={'SNMP 接口 '+(index+1)+' 地址'} placeholder="10.0.1.21:161" value={row.address||''} onChange={e=>update(index,{address:e.target.value})}/></Field>
    <Field label="SNMP 版本"><select aria-label={'SNMP 接口 '+(index+1)+' 版本'} value={row.version||'2c'} onChange={e=>update(index,{version:e.target.value})}><option value="1">SNMPv1</option><option value="2c">SNMPv2c</option><option value="3">SNMPv3</option></select></Field>
    <Field label="默认选择"><label className="checkbox"><input type="radio" name="snmp-main" checked={row.main===true||index===0&&!value.some(v=>v.main)} onChange={()=>onChange(value.map((v,i)=>({...v,main:i===index})))}/>主 SNMP 接口</label></Field>
    {row.version!=='3'?<Field label="Community" hint={row.community_file?'已配置凭据文件，留空沿用。':'保存时写入私有文件。'}><input type="password" autoComplete="new-password" aria-label={'SNMP 接口 '+(index+1)+' Community'} value={row.community||''} placeholder={row.community_file?'已保存凭据':''} onChange={e=>secret(index,'community',e.target.value)}/></Field>:<>
     <Field label="安全名称"><input value={row.security_name||''} onChange={e=>update(index,{security_name:e.target.value})}/></Field>
     <Field label="安全级别"><select aria-label="SNMPv3 安全级别" value={row.security_level||'noAuthNoPriv'} onChange={e=>update(index,{security_level:e.target.value})}><option value="noAuthNoPriv">noAuthNoPriv</option><option value="authNoPriv">authNoPriv</option><option value="authPriv">authPriv</option></select></Field>
     {row.security_level&&row.security_level!=='noAuthNoPriv'&&<><Field label="认证协议"><select value={row.auth_protocol||'MD5'} onChange={e=>update(index,{auth_protocol:e.target.value})}>{authProtocols.map(p=><option key={p}>{p}</option>)}</select></Field><Field label="认证口令" hint="至少 8 字节；已配置时留空沿用。"><input type="password" autoComplete="new-password" value={row.auth_passphrase||''} placeholder={row.auth_passphrase_file?'已保存凭据':''} onChange={e=>secret(index,'auth_passphrase',e.target.value)}/></Field></>}
     {row.security_level==='authPriv'&&<><Field label="加密协议"><select value={row.priv_protocol||'DES'} onChange={e=>update(index,{priv_protocol:e.target.value})}>{privProtocols.map(p=><option key={p}>{p}</option>)}</select></Field><Field label="加密口令" hint="至少 8 字节；已配置时留空沿用。"><input type="password" autoComplete="new-password" value={row.priv_passphrase||''} placeholder={row.priv_passphrase_file?'已保存凭据':''} onChange={e=>secret(index,'priv_passphrase',e.target.value)}/></Field></>}
     <Field label="Context name"><input value={row.context_name||''} onChange={e=>update(index,{context_name:e.target.value})}/></Field>
    </>}
   </div>
   <details><summary>请求选项、凭据引用与 Trap 来源</summary><div className="form-grid">
    <Field label="传输方式"><select value={row.transport||'udp'} onChange={e=>update(index,{transport:e.target.value})}><option value="udp">UDP</option><option value="tcp">TCP</option></select></Field>
    <Field label="Max repetitions" hint="v2c/v3 的 walk 与 discovery；1–2147483647"><input type="number" min="1" max="2147483647" value={row.max_repetitions??10} onChange={e=>update(index,{max_repetitions:Number(e.target.value)})}/></Field>
    <Field label="重试次数"><input type="number" min="0" max="5" value={row.retries??1} onChange={e=>update(index,{retries:Number(e.target.value)})}/></Field>
    <Field label="普通 OID 请求"><label className="checkbox"><input type="checkbox" checked={row.combined_requests!==false} onChange={e=>update(index,{combined_requests:e.target.checked})}/>合并请求</label></Field>
    {(row.version==='3'?['auth_passphrase','priv_passphrase']:['community']).map(key=><Field key={key} label={{community:'Community 文件',auth_passphrase:'认证口令文件',priv_passphrase:'加密口令文件'}[key]}><input value={row[key+'_file']||''} onChange={e=>update(index,{[key+'_file']:e.target.value})}/></Field>)}
    <Field label="允许的 Trap 来源" hint="留空使用设备地址；也可填写 IP、DNS 或 CIDR，逗号分隔。"><input value={(row.trap_sources||[]).join(', ')} onChange={e=>update(index,{trap_sources:e.target.value.split(',').map(v=>v.trim()).filter(Boolean)})}/></Field>
   </div></details>
  </section>)}
  <Button type="button" icon="plus" onClick={add}>添加 SNMP 接口</Button>
 </fieldset>;
}
