"""Capture remaining configuration boundaries against fixed official servers."""
import itertools,json,time,pathlib,subprocess,os

def capture(api,wait,docker,trapper,run,group,version,name,token):
    modern=not version.startswith('6.0.')
    for h in api('host.get',{'filter':{'host':['Zabbix server']},'output':['hostid']}):api('host.update',{'hostid':h['hostid'],'status':1})
    tg=api('templategroup.create',{'name':name+' matrix'})['groupids'][0] if modern else group
    templates=[];sequence=itertools.count(1);stages=[]
    def tpl(label,parents=()):
        id=api('template.create',{'host':label,'groups':[{'groupid':tg}],'templates':[{'templateid':p} for p in parents]})['templateids'][0];templates.append(id);return id
    def host(label,links=()):return api('host.create',{'host':label,'groups':[{'groupid':group}],'templates':[{'templateid':t} for t in links]})['hostids'][0]
    def sync():docker('exec',name+'-server','zabbix_server','-R','config_cache_reload');time.sleep(1.1)
    def packet(owner,data):return trapper({'request':'agent data','host':owner,'version':version,'session':'abcdef0123456789abcdef0123456789','data':[dict(host=owner,id=next(sequence),clock=int(time.time()),**v) for v in data]})
    def export(label,root,links):
        file='matrix-'+label+'-export.json';(run/file).write_text(api('configuration.export',{'format':'json','options':{'hosts':[root],'templates':links}}));return file
    def sql(query):return docker('exec',name+'-db','psql','-U','zabbix','-d','zabbix','-At','-c',query)
    def view(hostids):
        result={};problems={}
        for h in api('host.get',{'hostids':hostids,'output':['hostid','host','name','status'],'selectMacros':'extend'}):
            items=api('item.get',{'hostids':[h['hostid']],'output':['itemid','key_','name','status','lastvalue','lastclock','state','error','delay'],'selectPreprocessing':'extend'})
            triggers=api('trigger.get',{'hostids':[h['hostid']],'output':['triggerid','description','expression','status']})
            active={t['triggerid']:t['description'] for t in triggers}
            result[h['hostid']]={'host':h['host'],'name':h['name'],'enabled':h['status']=='0','macros':{m['macro']:m['value'] for m in h['macros']},'items':{i['key_']:{'id':i['itemid'],'name':i['name'],'enabled':i['status']=='0','delay':i['delay'],'value':i['lastvalue'],'clock':i['lastclock'],'preprocessing':i['preprocessing']} for i in items}}
            problems[h['hostid']]={active[p['objectid']]:{'id':p['eventid'],'name':p['name']} for p in api('problem.get',{'hostids':[h['hostid']],'output':['eventid','objectid','name']}) if p['objectid'] in active}
        return result,problems
    # Host names are changed by changing the prototype expression, keeping the
    # previous expression's row values available for native identity matching.
    owner=tpl('Matrix names');base=tpl('Matrix agent')
    api('item.create',{'hostid':base,'key_':'probe','name':'probe','type':7,'value_type':3,'delay':'60s'})
    api('trigger.create',{'description':'probe','event_name':'Probe {HOST.HOST}','expression':'last(/Matrix agent/probe)>0','manual_close':1})
    rule=api('discoveryrule.create',{'hostid':owner,'name':'Names','key_':'names','type':7,'delay':'60s','lifetime':'1h'})['itemids'][0]
    proto=api('hostprototype.create',{'ruleid':rule,'host':'{#N0}','name':'Row {#ROW}','groupLinks':[{'groupid':group}],'templates':[{'templateid':base}],'macros':[{'macro':'{$ROW}','value':'{#ROW}'}]})['hostids'][0]
    root_name='matrix.names';root=host(root_name,[owner]);root_rule=api('discoveryrule.get',{'hostids':[root],'output':['itemid']})[0]['itemid']
    rows=[{'{#ROW}':r,'{#N0}':'matrix-'+r} for r in ['a','b','c']]
    def managed():return [h for h in api('host.get',{'groupids':[group],'output':['hostid','host'],'selectMacros':'extend'}) if any(m['macro']=='{$ROW}' for m in h['macros'])]
    def names_stage(label,config,values):
        sync();clock=int(time.time())
        def discovered():
            packet(root_name,[{'itemid':root_rule,'key':'names','value':json.dumps(values)}])
            return int(sql('select coalesce(max(hd.lastcheck),0) from host_discovery hd join hosts h on h.hostid=hd.hostid where h.flags=4'))>=clock
        wait(discovered,65);time.sleep(.6)
        def observed():
            hs=managed();clock2=int(time.time())
            for h in hs:
                entries=api('item.get',{'hostids':[h['hostid']],'output':['itemid','key_']})
                packet(h['host'],[{'itemid':i['itemid'],'key':i['key_'],'value':'2'} for i in entries])
            v,p=view([h['hostid'] for h in hs]);(run/'matrix-current.json').write_text(json.dumps([v,p],indent=2))
            return (v,p) if all('probe' in h['items'] and int(h['items']['probe']['clock'])>0 for h in v.values()) and sum(len(x) for x in p.values())==len(hs) else None
        v,p=wait(observed,65)
        stages.append({'group':'names','name':label,'config':config,'root':root_name,'rule':'names','rows':json.loads(json.dumps(values)),'hosts':v,'problems':p})
        (run/'configuration-matrix-progress.json').write_text(json.dumps(stages,indent=2));print('MATRIX',version,label,flush=True)
    names_stage('names-initial',export('names-initial',root,[owner,base]),rows)
    cases=[('swap',['matrix-b','matrix-a','matrix-c']),('rotate',['matrix-c','matrix-b','matrix-a']),('release',['matrix-a','matrix-b','matrix-c']),('chain',['matrix-b','matrix-free','matrix-c']),('duplicate',['matrix-duplicate','matrix-duplicate','matrix-c'])]
    for i,(label,names) in enumerate(cases,1):
        for row,value in zip(rows,names):row['{#N'+str(i)+'}']=value
        api('hostprototype.update',{'hostid':proto,'host':'{#N'+str(i)+'}'})
        names_stage('names-'+label,export('names-'+label,root,[owner,base]),rows)
    # Host-only exports have no UUID. Exercise the real API importer instead of
    # manufacturing source IDs in the comparison fixture.
    direct_name='matrix.direct';direct=host(direct_name)
    drule=api('discoveryrule.create',{'hostid':direct,'name':'Direct names','key_':'names','type':7,'delay':'60s','lifetime':'1h'})['itemids'][0]
    dproto=api('hostprototype.create',{'ruleid':drule,'host':'direct-{#N0}','name':'Direct {#ROW}','groupLinks':[{'groupid':group}],'templates':[{'templateid':base}],'macros':[{'macro':'{$ROW}','value':'{#ROW}'}]})['hostids'][0]
    direct_rows=[{'{#ROW}':'a','{#N0}':'a','{#N1}':'renamed'}]
    def api_snapshot(label):
        file='matrix-'+label+'-snapshot.json';repo=pathlib.Path(__file__).resolve().parents[1]
        token_file=run/'.native-api-token';token_file.write_text(token);token_file.chmod(0o600)
        port=docker('port',name+'-web','8080/tcp').split(':')[-1]
        env={'ZABBIX_NATIVE_API_URL':'http://host.docker.internal:'+port+'/api_jsonrpc.php','ZABBIX_NATIVE_API_HOSTS':direct_name,'ZABBIX_NATIVE_API_TOKEN':'/src/'+str(token_file.relative_to(repo)),'ZABBIX_NATIVE_API_SNAPSHOT':'/src/'+str((run/file).relative_to(repo))}
        command=['docker','run','--rm','-v',str(repo)+':/src','-v',str(pathlib.Path.home()/'go/pkg/mod')+':/go/pkg/mod','-v','zabbix-proxy-go-build:/root/.cache/go-build']
        for key,value in env.items():command+=['-e',key+'='+value]
        try:
            result=subprocess.run(command+['zabbix-proxy-dev','go','test','./internal/config','-run','^TestNativeAPIConfigurationSnapshot$','-count=1','-v'],capture_output=True,text=True)
            (run/(label+'-api.log')).write_text(result.stdout+result.stderr)
            if result.returncode:raise RuntimeError(result.stdout+result.stderr)
        finally:token_file.unlink(missing_ok=True)
        return file
    for label,expression in [('direct-initial','direct-{#N0}'),('direct-rename','direct-{#N1}')]:
        if label!='direct-initial':api('hostprototype.update',{'hostid':dproto,'host':expression})
        file=api_snapshot(label);sync();desired='direct-a' if label=='direct-initial' else 'direct-renamed'
        def direct_ready():
            packet(direct_name,[{'itemid':drule,'key':'names','value':json.dumps(direct_rows)}])
            hs=api('host.get',{'filter':{'host':[desired]},'output':['hostid','host']})
            if not hs:return None
            for h in hs:
                for i in api('item.get',{'hostids':[h['hostid']],'output':['itemid','key_']}):packet(h['host'],[{'itemid':i['itemid'],'key':i['key_'],'value':'2'}])
            v,p=view([h['hostid'] for h in hs])
            return (v,p) if all('probe' in h['items'] and h['items']['probe']['value']=='2' for h in v.values()) and sum(map(len,p.values()))==1 else None
        v,p=wait(direct_ready,65)
        stages.append({'group':'direct','name':label,'snapshot':True,'config':file,'root':direct_name,'rule':'names','rows':direct_rows,'hosts':v,'problems':p})
        print('MATRIX',version,label,flush=True)
    # Template link validation: the requested graph is exported separately from
    # the live host so a rejected native request remains a usable oracle.
    ancestor=tpl('Matrix ancestor');left=tpl('Matrix left',[ancestor]);right=tpl('Matrix right',[ancestor]);bad=tpl('Matrix bad')
    api('item.create',{'hostid':ancestor,'key_':'shared','name':'shared','type':7,'value_type':3,'delay':'60s'})
    api('item.create',{'hostid':left,'key_':'left','name':'left','type':7,'value_type':3,'delay':'60s'})
    api('item.create',{'hostid':right,'key_':'right','name':'right','type':7,'value_type':3,'delay':'60s'})
    api('item.create',{'hostid':bad,'key_':'shared','name':'bad shared','type':7,'value_type':3,'delay':'60s'})
    graph_root=host('matrix.graph',[left]);graph_cases=[]
    for label,links in [('diamond',[left,right]),('duplicate-key',[left,bad]),('ancestor-and-child',[ancestor,left]),('valid-chain',[right])]:
        error=''
        try:api('host.update',{'hostid':graph_root,'templates':[{'templateid':t} for t in links]})
        except RuntimeError as e:error=str(e)
        file=export('graph-'+label,graph_root,[ancestor,left,right,bad])
        graph_cases.append({'name':label,'config':file,'links':[{left:'Matrix left',right:'Matrix right',ancestor:'Matrix ancestor',bad:'Matrix bad'}[t] for t in links],'accepted':not error,'error':error})
    # Overrides may request a template set the Server cannot link. This is a
    # row error: other rows and the host's own fields still update.
    link_tpl=tpl('Matrix link owner');link_root=host('matrix.links',[link_tpl])
    override={'name':'conflict','step':1,'stop':1,'filter':{'evaltype':0,'conditions':[{'macro':'{#ROW}','value':'^a$','operator':8}]},'operations':[{'operationobject':3,'operator':2,'value':'','optemplate':[{'templateid':left},{'templateid':bad}]}]}
    lrule=api('discoveryrule.create',{'hostid':link_tpl,'name':'Links','key_':'links','type':7,'delay':'60s','lifetime':'1h','overrides':[override]})['itemids'][0]
    api('hostprototype.create',{'ruleid':lrule,'host':'link-{#ROW}','groupLinks':[{'groupid':group}],'templates':[{'templateid':right}],'macros':[{'macro':'{$ROW}','value':'{#ROW}'}]})
    actual_lrule=api('discoveryrule.get',{'hostids':[link_root],'output':['itemid']})[0]['itemid']
    link_rows=[{'{#ROW}':r} for r in ['a','b']]
    for label,conflicting in [('links-conflict',True),('links-repair',False),('links-existing-conflict',True)]:
        if label!='links-conflict':api('discoveryrule.update',{'itemid':lrule,'overrides':[override] if conflicting else []})
        file=export(label,link_root,[link_tpl,ancestor,left,right,bad]);sync()
        def links_ready():
            packet('matrix.links',[{'itemid':actual_lrule,'key':'links','value':json.dumps(link_rows)}])
            hs=api('host.get',{'filter':{'host':['link-a','link-b']},'output':['hostid','host']})
            if len(hs)!=2:return None
            v,p=view([h['hostid'] for h in hs])
            expected={'link-a':set() if label=='links-conflict' else {'shared','right'},'link-b':{'shared','right'}}
            if any(set(h['items'])!=expected[h['host']] for h in v.values()):return None
            for h in hs:
                for i in api('item.get',{'hostids':[h['hostid']],'output':['itemid','key_']}):packet(h['host'],[{'itemid':i['itemid'],'key':i['key_'],'value':'2'}])
            v,p=view([h['hostid'] for h in hs])
            return (v,p) if all(i['value']=='2' for h in v.values() for i in h['items'].values()) else None
        v,p=wait(links_ready,65)
        stages.append({'group':'links','name':label,'config':file,'root':'matrix.links','rule':'links','rows':link_rows,'hosts':v,'problems':p})
        print('MATRIX',version,label,flush=True)
    # Item/trigger prototype edits and discovery filter changes must not erase
    # unrelated instances at publication time.
    item_tpl=tpl('Matrix item rules');item_root=host('matrix.items',[item_tpl])
    params={'hostid':item_tpl,'name':'Items','key_':'items','type':7,'delay':'60s','lifetime':'1h'}
    if modern:params.update(lifetime_type=1,lifetime='0',enabled_lifetime_type=2)
    irule=api('discoveryrule.create',params)['itemids'][0]
    main=api('itemprototype.create',{'hostid':item_tpl,'ruleid':irule,'name':'Value {#ID}','key_':'value[{#ID}]','type':7,'value_type':3,'delay':'60s','preprocessing':[{'type':1,'params':'2','error_handler':0,'error_handler_params':''}]})['itemids'][0]
    extra=api('itemprototype.create',{'hostid':item_tpl,'ruleid':irule,'name':'Extra {#ID}','key_':'extra[{#ID}]','type':7,'value_type':3,'delay':'60s'})['itemids'][0]
    trigger=api('triggerprototype.create',{'description':'Item {#ID}','event_name':'Item {#ID} {ITEM.KEY}','expression':'last(/Matrix item rules/value[{#ID}])>3','manual_close':1})['triggerids'][0]
    actual_rule=api('discoveryrule.get',{'hostids':[item_root],'output':['itemid']})[0]['itemid']
    item_rows=[{'{#ID}':r} for r in ['a','b']]
    def items_stage(label,feed=False,desired=None):
        file=export(label,item_root,[item_tpl]);sync();clock=int(time.time())
        if feed:
            def ready():
                packet('matrix.items',[{'itemid':actual_rule,'key':'items','value':json.dumps(item_rows)}])
                v,p=view([item_root]);ks=set(v[item_root]['items']);return True if desired is None or ks==set(desired) else None
            wait(ready,65);sync()
        clock=int(time.time())
        def sampled():
            v,p=view([item_root]);entries=v[item_root]['items']
            packet('matrix.items',[{'itemid':it['id'],'key':key,'value':'2'} for key,it in entries.items() if it['enabled']])
            v,p=view([item_root]);entries=v[item_root]['items'];(run/'matrix-items-current.json').write_text(json.dumps([v,p],indent=2))
            return (v,p) if entries and all(not it['enabled'] or int(it['clock'])>=clock and it['value']==str(2*int(it['preprocessing'][0]['params']) if it['preprocessing'] else 2) for it in entries.values()) else None
        v,p=wait(sampled,65)
        stages.append({'group':'items','name':label,'config':file,'root':'matrix.items','rule':'items','rows':item_rows if feed else None,'hosts':v,'problems':p})
        (run/'configuration-matrix-progress.json').write_text(json.dumps(stages,indent=2));print('MATRIX',version,label,flush=True)
    items_stage('items-initial',True,['value[a]','value[b]','extra[a]','extra[b]'])
    api('itemprototype.update',{'itemid':main,'name':'Updated {#ID}','delay':'30s','preprocessing':[{'type':1,'params':'3','error_handler':0,'error_handler_params':''}]})
    api('triggerprototype.update',{'triggerid':trigger,'expression':'last(/Matrix item rules/value[{#ID}])>5'})
    items_stage('items-edit-pending');items_stage('items-edit',True)
    api('itemprototype.update',{'itemid':main,'key_':'changed[{#ID}]'})
    items_stage('items-key-pending');items_stage('items-key',True,['changed[a]','changed[b]','extra[a]','extra[b]'])
    api('discoveryrule.update',{'itemid':irule,'filter':{'evaltype':0,'conditions':[{'macro':'{#ID}','value':'^a$','operator':8}]}})
    items_stage('items-filter-pending');items_stage('items-filter',True)
    api('discoveryrule.update',{'itemid':irule,'filter':{'evaltype':0,'conditions':[]}})
    items_stage('items-restore',True)
    api('itemprototype.delete',[extra]);items_stage('items-prototype-delete')
    api('itemprototype.create',{'hostid':item_tpl,'ruleid':irule,'name':'New extra {#ID}','key_':'extra[{#ID}]','type':7,'value_type':3,'delay':'60s'})
    items_stage('items-prototype-recreate',True,['changed[a]','changed[b]','extra[a]','extra[b]'])
    api('discoveryrule.update',{'itemid':irule,'status':1});items_stage('items-rule-disabled')
    api('discoveryrule.update',{'itemid':irule,'status':0});items_stage('items-rule-enabled',True)
    (run/'configuration-matrix.json').write_text(json.dumps({'passed':True,'version':version,'stages':stages,'graphs':graph_cases},indent=2))
