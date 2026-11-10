"""Native oracles for correlation phases, endpoint metadata and deeper LLD."""
import json,time,itertools

def capture(api,wait,docker,trapper,launch_snmp,run,group,version,name,containers):
    def sync():
        docker('exec',name+'-server','zabbix_server','-R','config_cache_reload');time.sleep(1.3)
    for h in api('host.get',{'filter':{'host':['Zabbix server']},'output':['hostid']}):api('host.update',{'hostid':h['hostid'],'status':1})
    def cleanup(host,triggers,rules):
        pending=api('problem.get',{'objectids':list(triggers.values()),'output':['eventid']})
        if pending:
            api('event.acknowledge',{'eventids':[p['eventid'] for p in pending],'action':1})
            wait(lambda:not api('problem.get',{'objectids':list(triggers.values()),'output':['eventid']}),40)
        if rules:api('correlation.delete',rules)
        api('host.delete',[host]);sync()
    def rule(label,conditions,ops,formula=None):
        return {'name':label,'filter':{'evaltype':3 if formula else 1,'conditions':conditions,**({'formula':formula} if formula else {})},'operations':[{'type':t} for t in ops]}
    oldnew=[{'type':0,'tag':'old'},{'type':1,'tag':'new'}]
    definitions=[
      ('new-phase-priority',False,False,[rule('dependent',oldnew,[1]),rule('direct',[{'type':1,'tag':'new'}],[1])]),
      ('old-claim',False,False,[rule('claim',oldnew,[0]),rule('late',oldnew,[1])]),
      ('or-short-circuit',False,False,[rule('claim',oldnew,[0]),rule('direct-or',[{'type':1,'tag':'new','formulaid':'A'},{'type':0,'tag':'absent','formulaid':'B'}],[1],'A or B')]),
      ('unknown-not',False,False,[rule('negation',[{'type':1,'tag':'new','formulaid':'A'},{'type':0,'tag':'old','formulaid':'B'}],[1],'A and not B')]),
      ('no-old-not',False,True,[rule('negation',[{'type':1,'tag':'new','formulaid':'A'},{'type':0,'tag':'old','formulaid':'B'}],[1],'A and not B')]),
      ('same-input-fresh',True,True,[rule('both',oldnew,[0,1])]),
      ('same-input-claim',True,False,[rule('both',oldnew,[0,1])]),
    ]
    resume=__import__('os').environ.get('ZABBIX_EVENT_EDGES_RESUME')
    cases=json.loads((__import__('pathlib').Path(resume)/'edges-correlation-progress.json').read_text()) if resume else []
    definitions=[d for d in definitions if d[0] not in {c['name'] for c in cases}]
    for label,shared,no_old,definitions in definitions:
        host_name='edges.'+label
        host=api('host.create',{'host':host_name,'groups':[{'groupid':group}]})['hostids'][0]
        keys=['shared'] if shared else ['old','new'];items={};triggers={};specs=[]
        for key in keys:items[key]=api('item.create',{'hostid':host,'key_':key,'name':key,'type':2,'value_type':3})['itemids'][0]
        for i,key in enumerate(['old','new','new2'] if label=='same-input-claim' else ['old','new']):
            expr='last(/'+host_name+'/'+('shared' if shared else key)+')>'+('1' if shared and not no_old and key!='old' else '0')
            tags=[{'tag':'old' if key=='old' else 'new','value':''}]
            params={'description':key,'expression':expr,'type':1,'recovery_mode':2,'manual_close':1,'tags':tags}
            triggers[key]=api('trigger.create',params)['triggerids'][0]
            specs.append({'id':triggers[key],'name':key,'expression':expr,'tags':tags})
        rules=[];native_rules=[]
        for params in definitions:
            ident=api('correlation.create',params)['correlationids'][0];rules.append(ident)
            r=api('correlation.get',{'correlationids':[ident],'output':'extend','selectFilter':'extend','selectOperations':'extend'})[0]
            r['source_id']=ident;native_rules.append(r)
        sync();steps=[];clocks={}
        inputs=[('shared','1')] if shared and no_old else [('shared','1'),('shared','2')] if shared else ([('new','1')] if no_old else [('old','1'),('new','1')])
        for seq,(key,value) in enumerate(inputs):
            clock=int(time.time());ns=seq+1;clocks[(clock,ns)]=seq
            before=int(api('event.get',{'objectids':list(triggers.values()),'value':1,'countOutput':True}))
            api('history.push',[{'itemid':items[key],'value':value,'clock':clock,'ns':ns}])
            wait(lambda:int(api('event.get',{'objectids':list(triggers.values()),'value':1,'countOutput':True}))>before,30)
            time.sleep(2)
            def current():
                events=api('problem.get',{'objectids':list(triggers.values()),'recent':True,'output':'extend'})
                return sorted([{'trigger':next(k for k,v in triggers.items() if v==e['objectid']),'step':clocks[(int(e['clock']),int(e['ns']))],'closed':e['r_eventid']!='0','rule':next((r['name'] for r in native_rules if r['source_id']==e.get('correlationid')),'')} for e in events],key=lambda e:(e['step'],e['trigger']))
            rows=current();steps.append({'key':key,'value':value,'events':rows})
            if shared and not no_old and seq==0:assert len(rows)==1,rows
        cases.append({'name':label,'host':host_name,'shared':shared,'triggers':specs,'rules':native_rules,'steps':steps})
        (run/'edges-correlation-progress.json').write_text(json.dumps(cases,indent=2));cleanup(host,triggers,rules)
    # Real passive Agent/SNMP polling binds event macros to each referenced item.
    agent=name+'-edge-agent';tag='zabbix/zabbix-agent:alpine-'+'.'.join(version.split('.')[:2])+'-latest'
    image=json.loads(docker('image','inspect',tag))[0]['RepoDigests'][0]
    (run/'edge-agent.conf').write_text('LogType=console\nDebugLevel=3\nHostname=macro-agent\nServer=0.0.0.0/0\nStartAgents=4\nPidFile=/tmp/edge-agent.pid\n')
    docker('run','-d','--name',agent,'--network',name,'--network-alias','edge-agent','-v',str(run)+':/evidence:ro','--entrypoint','/usr/sbin/zabbix_agentd',image,'-f','-c','/evidence/edge-agent.conf');containers.append(agent)
    ip=json.loads(docker('inspect',agent))[0]['NetworkSettings']['Networks'][name]['IPAddress'];launch_snmp()
    macros=['{HOST.CONN}','{HOST.IP}','{HOST.DNS}','{HOST.PORT}','{HOST.CONN1}','{HOST.IP1}','{HOST.DNS1}','{HOST.PORT1}','{HOST.CONN2}','{HOST.IP2}','{HOST.DNS2}','{HOST.PORT2}']
    macro_cases=[]
    for label,interfaces in [('interfaces',[{'type':1,'main':1,'useip':0,'ip':'192.0.2.10','dns':'edge-agent','port':'10050'},{'type':1,'main':0,'useip':1,'ip':ip,'dns':'unused-agent.example','port':'10050'},{'type':2,'main':1,'useip':0,'ip':'192.0.2.20','dns':'snmp','port':'161','details':{'version':2,'community':'semantic-public'}}]),('fallback',[{'type':2,'main':1,'useip':0,'ip':'192.0.2.20','dns':'snmp','port':'161','details':{'version':2,'community':'semantic-public'}}]),('none',[])]:
        hostname='macro.edges.'+label
        host=api('host.create',{'host':hostname,'groups':[{'groupid':group}],'interfaces':interfaces})['hostids'][0]
        resolved=api('hostinterface.get',{'hostids':[host],'output':'extend'})
        ids={(r['type'],r['main']):r['interfaceid'] for r in resolved}
        trap=api('item.create',{'hostid':host,'key_':'trapped','name':'trapped','type':2,'value_type':3})['itemids'][0]
        item_ids={'trapped':trap};expressions={'unbound':'last(/'+hostname+'/trapped)>0'}
        if label=='interfaces':
            for key,kind,interface,value_type,extra in [('agent.ping',0,ids['1','1'],3,{}),('agent.hostname',0,ids['1','0'],4,{}),('snmp.name',20,ids['2','1'],4,{'snmp_oid':'.1.3.6.1.2.1.1.5.0'})]:
                item_ids[key]=api('item.create',{'hostid':host,'key_':key,'name':key,'type':kind,'value_type':value_type,'interfaceid':interface,'delay':'1s',**extra})['itemids'][0]
            expressions.update(secondary='find(/'+hostname+'/agent.hostname,,"like","macro")=1',mixed='last(/'+hostname+'/agent.ping)>0 and find(/'+hostname+'/agent.hostname,,"like","macro")=1',snmp='find(/'+hostname+'/snmp.name,,"like","Fixture")=1')
        ts={}
        for key,expression in expressions.items():ts[key]=api('trigger.create',{'description':key,'event_name':' | '.join(macros),'expression':expression,'tags':[{'tag':'case','value':key}]+[{'tag':'m'+str(i),'value':v} for i,v in enumerate(macros)]})['triggerids'][0]
        sync();api('history.push',[{'itemid':trap,'value':'1'}])
        def ready():
            rows=api('event.get',{'objectids':list(ts.values()),'value':1,'output':['objectid','name'],'selectTags':'extend'})
            return rows if len({r['objectid'] for r in rows})==len(ts) else None
        events=wait(ready,50)
        (run/('macro-'+label+'-export.json')).write_text(api('configuration.export',{'format':'json','options':{'hosts':[host]}}))
        values=api('item.get',{'itemids':list(item_ids.values()),'output':['key_','lastvalue']})
        macro_cases.append({'name':label,'values':values,'events':events})
    (run/'edges-macro-cases.json').write_text(json.dumps(macro_cases,indent=2))
    deep=None
    if version.startswith('7.4.'):
        hostname='nested.edges';host=api('host.create',{'host':hostname,'groups':[{'groupid':group}],'macros':[{'macro':'{$FILTER}','value':'^(ok|alt)$'},{'macro':'{$FILTER:"keep/one"}','value':'^drop$'},{'macro':'{$FILTER:"shadow/two"}','value':'^alt$'},{'macro':'{$SCALE}','value':'1'},{'macro':'{$SCALE:"keep/one"}','value':'2'},{'macro':'{$SCALE:"shadow/two"}','value':'4'}]})['hostids'][0]
        root=api('discoveryrule.create',{'hostid':host,'name':'Root','key_':'databases','type':7,'delay':'60s','lld_macro_paths':[{'lld_macro':'{#DB}','path':'$.database'}]})['itemids'][0]
        child=api('discoveryruleprototype.create',{'hostid':host,'ruleid':root,'name':'Tables {#DB}','key_':'tables[{#DB}]','type':23,'preprocessing':[{'type':12,'params':'$.tables','error_handler':0,'error_handler_params':''}],'lld_macro_paths':[{'lld_macro':'{#TABLE}','path':'$.name'}],'overrides':[{'name':'skip-stop','step':1,'stop':1,'filter':{'evaltype':1,'conditions':[{'macro':'{#TABLE}','operator':8,'value':'^skip$'}]},'operations':[{'operationobject':4,'operator':0,'value':'Columns keep/skip','opdiscover':{'discover':1}}]},{'name':'would-restore','step':2,'filter':{'evaltype':1,'conditions':[{'macro':'{#TABLE}','operator':8,'value':'^skip$'}]},'operations':[{'operationobject':4,'operator':0,'value':'Columns keep/skip','opdiscover':{'discover':0}}]}]})['itemids'][0]
        grand=api('discoveryruleprototype.create',{'hostid':host,'ruleid':child,'name':'Columns {#DB}/{#TABLE}','key_':'columns[{#DB},{#TABLE}]','type':23,'lifetime_type':1,'enabled_lifetime_type':2,'preprocessing':[{'type':12,'params':'$.columns','error_handler':0,'error_handler_params':''}],'lld_macro_paths':[{'lld_macro':'{#COLUMN}','path':'$.name'}],'filter':{'evaltype':1,'conditions':[{'macro':'{#COLUMN}','operator':8,'value':'{$FILTER:"{#DB}/{#TABLE}"}'}]}})['itemids'][0]
        api('itemprototype.create',{'hostid':host,'ruleid':grand,'name':'Leaf {#DB}/{#TABLE}/{#COLUMN}','key_':'leaf[{#DB},{#TABLE},{#COLUMN}]','type':7,'value_type':3,'delay':'60s','preprocessing':[{'type':1,'params':'{$SCALE:"{#DB}/{#TABLE}"}','error_handler':0,'error_handler_params':''}],'tags':[{'tag':'scope','value':'{#DB}/{#TABLE}/{#COLUMN}'}]})
        (run/'deep-export.json').write_text(api('configuration.export',{'format':'json','options':{'hosts':[host]}}));sync();counter=itertools.count(1)
        rows=[{'database':'keep','tables':[{'name':'one','columns':[{'name':'ok'},{'name':'alt'},{'name':'drop'}]},{'name':'skip','columns':[{'name':'ok'}]},{'name':'two','{#DB}':'shadow','columns':[{'name':'alt'}]}]}]
        def feed(rows):trapper({'request':'agent data','host':hostname,'version':version,'session':'0123456789abcdef0123456789abcdef','data':[{'host':hostname,'itemid':root,'key':'databases','id':next(counter),'clock':int(time.time()),'value':json.dumps(rows)}]})
        def current():
            rules=api('discoveryrule.get',{'hostids':[host],'output':['key_','status']})
            leaves=api('item.get',{'hostids':[host],'filter':{'flags':4},'output':['itemid','key_','status','lastvalue','lastclock','state','error'],'selectPreprocessing':'extend'})
            return {r['key_']:int(r['status']) for r in rules+leaves if r['key_']!='databases'},leaves
        def initial_ready():feed(rows);state,leaves=current();(run/'deep-progress.json').write_text(json.dumps({'state':state,'leaves':leaves},indent=2));return state if any(k.startswith('leaf[') for k in state) else None
        initial=wait(initial_ready,60);state,leaves=current();sync();clock=int(time.time())
        samples=[{'host':hostname,'itemid':leaf['itemid'],'key':leaf['key_'],'id':next(counter),'clock':clock,'value':'3'} for leaf in leaves]
        def processed():
            ack=trapper({'request':'agent data','host':hostname,'version':version,'session':'0123456789abcdef0123456789abcdef','data':samples})
            _,values=current();(run/'deep-values-progress.json').write_text(json.dumps({'ack':ack,'items':values},indent=2))
            return {r['key_']:r['lastvalue'] for r in values} if values and all(int(r['lastclock'])>=clock for r in values) else None
        output=wait(processed,35)
        initial,_=current()
        again=json.loads(json.dumps(rows));again[0]['tables'][0]['columns']=[{'name':'ok'}]
        def lost():feed(again);state,_=current();return state if state.get('leaf[keep,one,alt]')==1 else None
        restored=wait(lost,75)
        deep={'rows':rows,'initial':initial,'values':output,'again':again,'restored':restored}
    fixture={'passed':True,'version':version,'correlation':cases,'macro_cases':macro_cases,'agent_image':image,'deep':deep,'correlation_source':resume or str(run)}
    (run/'event-edges.json').write_text(json.dumps(fixture,indent=2));print('EVENT_EDGES',version,'passed',flush=True)
