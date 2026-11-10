"""Official-server oracles for global correlation, event macros and nested LLD."""
import json,time,itertools

def capture(api,wait,docker,trapper,run,group,version,name,session):
    for h in api('host.get',{'filter':{'host':['Zabbix server']},'output':['hostid']}):api('host.update',{'hostid':h['hostid'],'status':1})
    def sync():
        docker('exec',name+'-server','zabbix_server','-R','config_cache_reload');time.sleep(1.2)
    tests=[
      ('tag-pair',0,[{'type':1,'tag':'new'},{'type':3,'oldtag':'port','newtag':'port'}],[0]),
      ('close-new',0,[{'type':1,'tag':'new'},{'type':3,'oldtag':'port','newtag':'port'}],[1]),
      ('both',1,[{'type':0,'tag':'old'},{'type':1,'tag':'new'},{'type':3,'oldtag':'port','newtag':'port'}],[0,1]),
      ('pair-miss',1,[{'type':1,'tag':'new'},{'type':3,'oldtag':'other','newtag':'port'}],[0,1]),
      ('new-only',1,[{'type':1,'tag':'new'}],[1]),
      ('old-exists',1,[{'type':0,'tag':'old'},{'type':1,'tag':'new'}],[0]),
      ('old-equals',1,[{'type':4,'tag':'port','operator':0,'value':'443'},{'type':1,'tag':'new'}],[0]),
      ('old-not-equals',1,[{'type':4,'tag':'port','operator':1,'value':'80'},{'type':1,'tag':'new'}],[0]),
      ('old-missing-negative',1,[{'type':4,'tag':'absent','operator':1,'value':'80'},{'type':1,'tag':'new'}],[0]),
      ('new-contains',1,[{'type':5,'tag':'port','operator':2,'value':'44'},{'type':0,'tag':'old'}],[0]),
      ('new-not-contains',1,[{'type':5,'tag':'port','operator':3,'value':'99'},{'type':0,'tag':'old'}],[0]),
      ('and-or',0,[{'type':4,'tag':'port','operator':0,'value':'443'},{'type':4,'tag':'port','operator':0,'value':'missing'},{'type':1,'tag':'new'}],[0]),
      ('or',2,[{'type':4,'tag':'absent','operator':0,'value':'x'},{'type':1,'tag':'new'}],[0]),
      ('custom',3,[{'type':0,'tag':'old'},{'type':1,'tag':'new'},{'type':5,'tag':'missing','operator':0,'value':'x'}],[0]),
      ('host-group',1,[{'type':2,'groupid':group,'operator':0},{'type':1,'tag':'new'}],[0]),
    ]
    unused_group=api('hostgroup.create',{'name':name+'-unrelated'})['groupids'][0]
    tests += [
      ('new-missing-negative',1,[{'type':1,'tag':'new'},{'type':5,'tag':'missing','operator':1,'value':'x'}],[0]),
      ('new-negative-multivalue',1,[{'type':0,'tag':'old'},{'type':5,'tag':'port','operator':1,'value':'80'}],[0]),
      ('new-notlike-multivalue',1,[{'type':0,'tag':'old'},{'type':5,'tag':'port','operator':3,'value':'44'}],[0]),
      ('old-notlike-multivalue',1,[{'type':1,'tag':'new'},{'type':4,'tag':'port','operator':3,'value':'44'}],[0]),
      ('host-group-not',1,[{'type':1,'tag':'new'},{'type':2,'groupid':unused_group,'operator':1}],[0]),
    ]
    selected=__import__("os").environ.get("ZABBIX_CORRELATION_CASE")
    if selected:tests=[t for t in tests if t[0] in selected.split(',')]
    resume=__import__("os").environ.get("ZABBIX_EVENT_LLD_RESUME")
    cases=json.loads((__import__('pathlib').Path(resume)/'correlation-progress.json').read_text()) if resume else []
    tests=[t for t in tests if t[0] not in {c['name'] for c in cases}]
    (run/'correlation-progress.json').write_text(json.dumps(cases,indent=2))
    for label,evaltype,conditions,operations in tests:
        host_name='corr.'+label
        host=api('host.create',{'host':host_name,'groups':[{'groupid':group}]})['hostids'][0]
        items={};triggers={}
        tags={'old':[{'tag':'old','value':''},{'tag':'port','value':'80'},{'tag':'port','value':'443'}], 'new':[{'tag':'new','value':''},{'tag':'port','value':'443'}]}
        if label in ['new-negative-multivalue','new-notlike-multivalue']:tags['new'].append({'tag':'port','value':'80'})
        for key in ['old','new']:
            items[key]=api('item.create',{'hostid':host,'key_':key,'name':key,'type':2,'value_type':3})['itemids'][0]
            triggers[key]=api('trigger.create',{'description':key,'expression':'last(/'+host_name+'/'+key+')>0','type':1,'recovery_mode':2,'manual_close':1,'tags':tags[key]})['triggerids'][0]
        if evaltype==3:
            for i,c in enumerate(conditions):c['formulaid']=chr(65+i)
        rule={'name':label,'filter':{'evaltype':evaltype,'conditions':conditions},'operations':[{'type':x} for x in operations]}
        if evaltype==3:rule['filter']['formula']='A and (B or not C)'
        rule_id=api('correlation.create',rule)['correlationids'][0];sync()
        native_rule=api('correlation.get',{'correlationids':[rule_id],'output':'extend','selectFilter':'extend','selectOperations':'extend'})[0]
        for c in native_rule['filter']['conditions']:
            if c['type']=='2':c['group']='suite' if c['groupid']==group else 'unrelated'
        steps=[]
        def state():
            events=api('event.get',{'objectids':list(triggers.values()),'source':0,'object':0,'output':'extend','sortfield':'eventid','sortorder':'ASC'})
            return [{'trigger':next(k for k,v in triggers.items() if v==e['objectid']),'value':int(e['value']),'closed':e.get('r_eventid','0')!='0'} for e in events if e['value']=='1']
        for seq,key in enumerate(['old','new','new']):
            before=len(state());clock=int(time.time())
            if label=='both' and seq==2:
                wait(lambda:not api('problem.get',{'objectids':list(triggers.values()),'output':['eventid']}),30)
                time.sleep(10)
                clock=int(time.time())
            def push():
                r=api('history.push',[{'itemid':items[key],'value':'1','clock':clock,'ns':seq+1}])
                return r if 'failed: 0;' in r.get('info','') or r.get('data') and not any('error' in x for x in r['data']) else None
            wait(push,25);wait(lambda:len(state())>before,25);time.sleep(1.8)
            steps.append({'key':key,'events':state(),'problems':api('problem.get',{'objectids':list(triggers.values()),'recent':True,'output':'extend'})})
        cases.append({'name':label,'rule':native_rule,'tags':tags,'steps':steps})
        (run/'correlation-progress.json').write_text(json.dumps(cases,indent=2))
        # Deleting a host does not synchronously remove its unresolved problem
        # rows. Close them while their triggers still exist so the next global
        # correlation case cannot match an orphan from this case.
        pending=api('problem.get',{'objectids':list(triggers.values()),'output':['eventid']})
        if pending:
            api('event.acknowledge',{'eventids':[p['eventid'] for p in pending],'action':1})
            wait(lambda:not api('problem.get',{'objectids':list(triggers.values()),'output':['eventid']}),40)
        api('correlation.delete',[rule_id]);api('host.delete',[host]);sync()
    macros=['{HOST.HOST}','{HOST.NAME}','{HOST.CONN}','{HOST.PORT}','{ITEM.KEY}','{ITEM.KEY.ORIG}','{ITEM.NAME}','{ITEM.NAME.ORIG}','{TRIGGER.NAME}','{TRIGGER.SEVERITY}','{TRIGGER.NSEVERITY}','{TRIGGER.VALUE}','{EVENT.STATUS}','{DATE}']
    host=api('host.create',{'host':'macro.positions','name':'Visible host','groups':[{'groupid':group}],'interfaces':[{'type':1,'main':1,'useip':0,'ip':'192.0.2.10','dns':'agent.example','port':'10055'}],'macros':[{'macro':'{$LABEL}','value':'Expanded'}]})['hostids'][0]
    item=api('item.create',{'hostid':host,'key_':'value[{$LABEL}]','name':'Value {$LABEL}','type':2,'value_type':3})['itemids'][0]
    trig=api('trigger.create',{'description':'Problem','event_name':' | '.join(macros),'expression':'last(/macro.positions/value[{$LABEL}])>0','priority':3,'tags':[{'tag':str(i),'value':v} for i,v in enumerate(macros)]})['triggerids'][0]
    sync();wait(lambda:api('history.push',[{'itemid':item,'value':'1'}]));event=wait(lambda:api('event.get',{'objectids':[trig],'value':1,'output':['name'],'selectTags':'extend'}))[-1]
    macro={'macros':macros,'name':event['name'],'tags':event['tags'],'item_name':'Value {$LABEL}','item_key':'value[{$LABEL}]','zone':'Etc/UTC'}
    if not selected:
        probe=api('host.create',{'host':'correlation.api','groups':[{'groupid':group}]})['hostids'][0]
        api('item.create',{'hostid':probe,'key_':'agent.ping','name':'Ping','type':7,'value_type':3,'delay':'60s'})
        api('correlation.create',{'name':'API correlation probe','filter':{'evaltype':1,'conditions':[{'type':1,'tag':'new'},{'type':2,'groupid':group,'operator':0}]},'operations':[{'type':1}]})
        # Session tokens use the same API authentication as personal API tokens.
        from pathlib import Path
        import hashlib,subprocess
        credential=run/'correlation-api.token'
        credential.write_text(session);credential.chmod(0o600)
        config={'listen':'127.0.0.1:10051','state_dir':'/tmp/correlation-api-state','host_objects':{'enabled':False},'dataway':{'url':'http://127.0.0.1:9'},'zabbix_api':{'url':'http://web:8080/api_jsonrpc.php','token_file':'/evidence/correlation-api.token','hosts':['correlation.api'],'sync_correlations':True},'hosts':[{'host':'correlation.api','allowed_ips':['127.0.0.1']}]}
        (run/'correlation-api.json').write_text(json.dumps(config))
        try:
            output=docker('run','--rm','--network',name,'-v',str(Path.cwd())+':/src','-v',str(run)+':/evidence','zabbix-proxy-dev','/src/bin/zabbix-proxy','compatibility-report','-config','/evidence/correlation-api.json')
            report=json.loads(output)
            assert 'API correlation probe' in output,report
            (run/'correlation-api-report.json').write_text(json.dumps(report,indent=2))
            (run/'correlation-api-result.json').write_text(json.dumps({'passed':True,'version':version,'real_api':True,'sync_correlations':True,'gateway_sha256':hashlib.sha256((Path.cwd()/'bin/zabbix-proxy').read_bytes()).hexdigest()},indent=2))
        finally:credential.unlink(missing_ok=True)
    nested=None;filtered=None
    if version.startswith('7.4.') and not selected:
        host=api('host.create',{'host':'nested.combinations','groups':[{'groupid':group}]})['hostids'][0]
        root=api('discoveryrule.create',{'hostid':host,'name':'databases','key_':'databases','type':7,'delay':'60s','lifetime_type':1,'enabled_lifetime_type':2,'lld_macro_paths':[{'lld_macro':'{#DB}','path':'$.database'}],'overrides':[{'name':'skip','step':1,'filter':{'evaltype':1,'conditions':[{'macro':'{#DB}','operator':8,'value':'^skip$'}]},'operations':[{'operationobject':4,'operator':0,'value':'Tables {#DB}','opdiscover':{'discover':1}}]}]})['itemids'][0]
        child=api('discoveryruleprototype.create',{'hostid':host,'ruleid':root,'name':'Tables {#DB}','key_':'tables[{#DB}]','type':23,'lifetime_type':1,'enabled_lifetime_type':2,'preprocessing':[{'type':12,'params':'$.tables','error_handler':0,'error_handler_params':''}],'lld_macro_paths':[{'lld_macro':'{#TABLE}','path':'$.name'}]})['itemids'][0]
        api('itemprototype.create',{'hostid':host,'ruleid':child,'name':'Table {#DB}/{#TABLE}','key_':'table[{#DB},{#TABLE}]','type':7,'value_type':3,'delay':'60s'})
        disabled=api('discoveryruleprototype.create',{'hostid':host,'ruleid':root,'name':'Disabled {#DB}','key_':'disabled[{#DB}]','type':23,'status':1,'preprocessing':[{'type':12,'params':'$.tables','error_handler':0,'error_handler_params':''}],'lld_macro_paths':[{'lld_macro':'{#TABLE}','path':'$.name'}]})['itemids'][0]
        api('itemprototype.create',{'hostid':host,'ruleid':disabled,'name':'Disabled leaf {#DB}/{#TABLE}','key_':'disabled.leaf[{#DB},{#TABLE}]','type':7,'value_type':3,'delay':'60s'})
        (run/'nested-combinations-export.json').write_text(api('configuration.export',{'format':'json','options':{'hosts':[host]}}))
        counter=itertools.count(1)
        def feed(rows):return trapper({'request':'agent data','version':version,'host':'nested.combinations','session':'0123456789abcdef0123456789abcdef','data':[{'host':'nested.combinations','itemid':root,'key':'databases','id':next(counter),'clock':int(time.time()),'ns':int(time.time_ns()%1000000000),'value':json.dumps(rows)}]})
        def current():
            rules=api('discoveryrule.get',{'hostids':[host],'output':['key_','status']})
            items=api('item.get',{'hostids':[host],'filter':{'flags':4},'output':['key_','status']})
            state={r['key_']:int(r['status']) for r in rules+items if r['key_']!='databases'}
            (run/'nested-combinations-progress.json').write_text(json.dumps(state,indent=2))
            return state
        initial=[{'database':'keep','tables':[{'name':'a'}]},{'database':'skip','tables':[{'name':'a'}]}]
        def ready():feed(initial);return current() if 'table[keep,a]' in current() else None
        initial_state=wait(ready,40);feed([])
        lost=wait(lambda:current() if current().get('tables[keep]')==1 else None,75)
        again=[{'database':'keep','tables':[{'name':'b'}]}]
        def restored():feed(again);return current() if 'table[keep,b]' in current() and current().get('tables[keep]')==0 else None
        restored_state=wait(restored,45)
        nested={'initial':initial,'initial_state':initial_state,'lost':lost,'again':again,'restored':restored_state}
        filtered_host=api('host.create',{'host':'nested.override','groups':[{'groupid':group}]})['hostids'][0]
        filtered_root=api('discoveryrule.create',{'hostid':filtered_host,'name':'databases','key_':'databases','type':7,'delay':'60s','lld_macro_paths':[{'lld_macro':'{#DB}','path':'$.database'}],'overrides':[{'name':'skip','step':1,'filter':{'evaltype':1,'conditions':[{'macro':'{#DB}','operator':8,'value':'^skip$'}]},'operations':[{'operationobject':4,'operator':0,'value':'Tables skip','opdiscover':{'discover':1}}]}]})['itemids'][0]
        filtered_child=api('discoveryruleprototype.create',{'hostid':filtered_host,'ruleid':filtered_root,'name':'Tables {#DB}','key_':'tables[{#DB}]','type':23,'preprocessing':[{'type':12,'params':'$.tables','error_handler':0,'error_handler_params':''}],'lld_macro_paths':[{'lld_macro':'{#TABLE}','path':'$.name'}]})['itemids'][0]
        api('itemprototype.create',{'hostid':filtered_host,'ruleid':filtered_child,'name':'Leaf {#DB}/{#TABLE}','key_':'table[{#DB},{#TABLE}]','type':7,'value_type':3,'delay':'60s'})
        (run/'nested-filtered-export.json').write_text(api('configuration.export',{'format':'json','options':{'hosts':[filtered_host]}}));sync()
        def filtered_ready():
            trapper({'request':'agent data','version':version,'host':'nested.override','session':'0123456789abcdef0123456789abcdef','data':[{'host':'nested.override','itemid':filtered_root,'key':'databases','id':next(counter),'clock':int(time.time()),'value':json.dumps(initial)}]})
            rows=api('discoveryrule.get',{'hostids':[filtered_host],'output':['key_','status']})+api('item.get',{'hostids':[filtered_host],'filter':{'flags':4},'output':['key_','status']})
            current={r['key_']:int(r['status']) for r in rows if r['key_']!='databases'}
            return current if 'table[keep,a]' in current else None
        filtered={'initial':initial,'initial_state':wait(filtered_ready,40)}
    data={'passed':True,'version':version,'correlation':cases,'macros':macro,'nested':nested,'filtered':filtered,'correlation_capture_source':str(resume) if resume else str(run)}
    (run/'event-lld.json').write_text(json.dumps(data,indent=2));print('EVENT_LLD',version,'passed',flush=True)
