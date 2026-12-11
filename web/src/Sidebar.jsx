import {msg} from './i18n.js';
import React,{useState} from 'react';
import {Brand,Icon} from './ui';
import {titles} from './api';
export default function Sidebar({page,onNavigate,collapsed,onCollapse,onLogout}){
 const [collectionOpen,setCollectionOpen]=useState(true),[adminOpen,setAdminOpen]=useState(true);
 const links=keys=>keys.map(key=><button key={key} className={'nav-child '+(page===key?'active':'')} onClick={()=>onNavigate(key)} aria-current={page===key?'page':undefined} title={msg(titles[key])}><Icon name={key}/><span className="nav-label">{msg(titles[key])}</span></button>);
 return <aside className="sidebar"><div className="sidebar-header"><Brand/><button className="icon-button collapse-button" aria-label={collapsed?msg("展开菜单"):msg("收起菜单")} onClick={onCollapse}><Icon name={collapsed?'expand':'collapse'}/></button></div>

 <nav aria-label={msg("主导航")}><div className="nav-children dashboard-link">{links(['dashboard'])}</div><button className="nav-group-title" aria-expanded={collectionOpen} onClick={()=>setCollectionOpen(v=>!v)}><Icon name="layers"/><span className="nav-label">{msg("数据采集")}</span><Icon name={collectionOpen?'up':'down'} size={12}/></button>{(collectionOpen||collapsed)&&<div className="nav-children">{links(['hosts','snmp','templates','items','discovery','triggers','correlations'])}</div>}
 <button className="nav-group-title" aria-expanded={adminOpen} onClick={()=>setAdminOpen(v=>!v)}><Icon name="settings"/><span className="nav-label">{msg("管理")}</span><Icon name={adminOpen?'up':'down'} size={12}/></button>{(adminOpen||collapsed)&&<div className="nav-children">{links(['zabbix','dataway','publish'])}</div>}

 </nav><div className="sidebar-bottom"><button className="sidebar-logout" title={msg("退出登录")} aria-label={msg("退出登录")} onClick={onLogout}><Icon name="logout"/><span className="nav-label">{msg("退出登录")}</span></button></div></aside>;
}
