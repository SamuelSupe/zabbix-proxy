import {msg} from './i18n.js';
import {useEffect,useRef,useState} from 'react';
import {parseRoute,routeHash,sameValue,scopedPages} from './api';

export default function useConsoleRoute({dirty,confirm,onLeave}){
 const [route,setRoute]=useState(()=>parseRoute(window.location.hash));
 const current=useRef(route),latest=useRef(null),pending=useRef(false);
 latest.current={dirty,confirm,onLeave};
 async function change(next,fromHistory=false){
  const before=current.current;
  if(pending.current)return false;
  pending.current=true;
  try{
   if(latest.current.dirty&&!await latest.current.confirm(msg("表单尚未保存，放弃修改并离开？"))){
    if(fromHistory)window.history.replaceState(window.history.state,'',routeHash(before));
    return false;
   }
   current.current=next;
   if(!fromHistory&&!sameValue(next,before))window.history.pushState(null,'',routeHash(next));
   latest.current.onLeave(next,before);
   setRoute(next);
   if(next.page!==before.page)window.scrollTo(0,0);
   return true;
  }finally{pending.current=false;}
 }
 const changeRef=useRef(change);changeRef.current=change;
 useEffect(()=>{
  window.history.replaceState(window.history.state,'',routeHash(current.current));
  function restored(){
   const next=parseRoute(window.location.hash);
   if(!sameValue(next,current.current))void changeRef.current(next,true);
  }
  window.addEventListener('popstate',restored);
  window.addEventListener('hashchange',restored);
  return()=>{window.removeEventListener('popstate',restored);window.removeEventListener('hashchange',restored);};
 },[]);
 useEffect(()=>{
  if(!dirty)return;
  const preventLoss=event=>{event.preventDefault();event.returnValue='';};
  window.addEventListener('beforeunload',preventLoss);
  return()=>window.removeEventListener('beforeunload',preventLoss);
 },[dirty]);
 function navigate(page,options={}){
  const scoped=scopedPages.includes(page);
  const template=scoped?(options.template??(options.host!==undefined?'':current.current.template)):'';
  return change({page,template,host:scoped&&!template?options.host??current.current.host:''});
 }
 return [route,navigate];
}
