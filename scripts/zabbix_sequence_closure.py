"""Exact Agent sample sequences, stateful preprocessing and configuration changes."""
import json,os,time,pathlib,subprocess

def snapshot_api(docker, run, name, token, original, file, baseline):
    repo=pathlib.Path(__file__).resolve().parents[1]
    secret=run/'.native-api-token';secret.write_text(token);secret.chmod(0o600)
    port=docker('port',name+'-web','8080/tcp').split(':')[-1]
    env={'ZABBIX_NATIVE_API_URL':'http://host.docker.internal:'+port+'/api_jsonrpc.php','ZABBIX_NATIVE_API_HOSTS':original,'ZABBIX_NATIVE_API_TOKEN':'/src/'+str(secret.relative_to(repo)),'ZABBIX_NATIVE_API_SNAPSHOT':'/src/'+str((run/file).relative_to(repo))}
    if baseline:env['ZABBIX_NATIVE_API_BASELINE']='/src/'+str((run/baseline).relative_to(repo))
    cmd=['docker','run','--rm','-v',str(repo)+':/src','-v',str(pathlib.Path.home()/'go/pkg/mod')+':/go/pkg/mod','-v','zabbix-proxy-go-build:/root/.cache/go-build']
    for k,v in env.items():cmd+=['-e',k+'='+v]
    try:
        p=subprocess.run(cmd+['zabbix-proxy-dev','go','test','./internal/config','-run','^TestNativeAPIConfigurationSnapshot$','-count=1','-v'],capture_output=True,text=True);(run/(file+'.log')).write_text(p.stdout+p.stderr)
        if p.returncode:raise RuntimeError(p.stdout+p.stderr)
    finally:secret.unlink(missing_ok=True)
    return file

def capture(api,wait,docker,trapper,run,group,version,name,token,restart_native):
    for h in api('host.get',{'filter':{'host':['Zabbix server']},'output':['hostid']}):api('host.update',{'hostid':h['hostid'],'status':1})
    cases=[]
    selected={v for v in os.environ.get('ZABBIX_SEQUENCE_CASES','').split(',') if v}
    if selected-{'ordered-batches','configuration-changes','correlated-batches','trigger-hysteresis','nanosecond-rate','inherited-identity','host-overrides','lld-host-policy','lld-unlink','lld-nested-sync','lld-prototype-policy','lld-status-refresh','lld-deadline','lld-reclamation'}:raise RuntimeError('unknown sequence case selection')
    for label in ['ordered-batches','configuration-changes','trigger-hysteresis','nanosecond-rate']:
        if selected and label not in selected:continue
        # 6.0.49 writes unquoted NAN to PostgreSQL when these timestamps collapse
        # in rate(). Keep the failing probe available as an explicit selection.
        if not selected and label=='nanosecond-rate' and version=='6.0.49':continue
        original='sequence.'+label;hostname=original;key='value';baseline=None
        host=api('host.create',{'host':hostname,'groups':[{'groupid':group}],'macros':[{'macro':'{$LIMIT}','value':'0'}]})['hostids'][0]
        source=api('item.create',{'hostid':host,'name':'Source','key_':key,'type':7,'value_type':3,'delay':'60s','history':'1h'})['itemids'][0]
        for suffix,step in [('delta',9),('speed',10),('unique',19)]:
            api('item.create',{'hostid':host,'name':suffix,'key_':suffix,'type':18,'master_itemid':source,'value_type':0,'preprocessing':[{'type':step,'params':'','error_handler':0,'error_handler_params':''}]})
        functions={'samples':'count(//'+key+',#100)','total':'sum(//'+key+',#100)','distinct':'countunique(//'+key+',#100)','previous':'last(//'+key+',#2)','counter_rate':'rate(//'+key+',5m)'}
        calculated={k:api('item.create',{'hostid':host,'name':k,'key_':k,'type':15,'value_type':0,'delay':'1s','params':v})['itemids'][0] for k,v in functions.items()}
        trigger_spec={'description':'Repeated condition','event_name':'Sample {ITEM.VALUE}','expression':'last(/'+hostname+'/'+key+')>{$LIMIT}','type':1,'manual_close':1}
        if label=='trigger-hysteresis':
            last='last(/'+hostname+'/'+key+')'
            trigger_spec.update(expression='({TRIGGER.VALUE}=0 and '+last+'>=20) or ({TRIGGER.VALUE}=1 and '+last+'>10)',recovery_mode=1,recovery_expression='{TRIGGER.VALUE}=1 and '+last+'<=5')
        trigger=api('trigger.create',trigger_spec)['triggerids'][0]
        def reload():docker('exec',name+'-server','zabbix_server','-R','config_cache_reload')
        def cached():
            checks=trapper({'request':'active checks','host':hostname,'version':version})
            return isinstance(checks,list) and any(i.get('key')==key for i in checks)
        def snapshot(stage):
            nonlocal baseline
            baseline=snapshot_api(docker, run, name, token, original, label+'-'+stage+'-snapshot.json', baseline)
            return baseline
        config=snapshot('initial');reload();wait(cached,60)
        epoch=int(time.time())-60
        specs=[[(0,0,'10')],[(10,0,'20')],[(5,0,'15')],[(10,1,'21')],[(20,0,'0')],[(19,0,'22')],[(30,0,'30')],[(31,0,'30')],[(40,0,'5')],[(41,0,'7')],[(42,0,'8'),(43,0,'0'),(44,0,'10')]]
        if label=='trigger-hysteresis':specs[7]=[(31,0,'12')]
        if label=='nanosecond-rate':specs=[[(0,1,'100')],[(0,2,'105')],[(1,0,'107')]]
        identity=0;stages=[]
        for index,values in enumerate(specs):
            restart=index==7
            if restart:
                restart_native();wait(cached,60)
            if label=='configuration-changes' and index in [3,5,8]:
                if index==3:
                    api('item.update',{'itemid':source,'key_':'renamed'});key='renamed'
                    for calc,expression in functions.items():api('item.update',{'itemid':calculated[calc],'params':expression.replace('//value','//renamed')})
                elif index==5:
                    api('host.update',{'hostid':host,'host':original+'.renamed','name':'Renamed sequence'});hostname=original+'.renamed'
                else:
                    api('usermacro.update',{'hostmacroid':api('usermacro.get',{'hostids':[host],'output':['hostmacroid']})[0]['hostmacroid'],'value':'6'})
                config=snapshot(str(index));reload();wait(cached,60)
            entries=[]
            for offset,ns,value in values:
                identity+=1;entries.append({'host':hostname,'itemid':source,'key':key,'id':identity,'clock':epoch+offset,'ns':ns,'value':value})
            packet={'request':'agent data','host':hostname,'version':version,'session':'0123456789abcdef0123456789abcdef','data':entries}
            before=len(api('history.get',{'itemids':[source],'history':3,'output':['clock','ns','value']}))
            ack=trapper(packet)
            if 'failed: 0;' not in ack.get('info',''):raise RuntimeError(ack)
            wait(lambda:len(api('history.get',{'itemids':[source],'history':3,'output':['clock']}))>=before+len(entries),30)
            packets=[entries]
            if index==3:
                duplicate=trapper(packet);packets.append(entries)
                if duplicate.get('response')!='success':raise RuntimeError(duplicate)
                time.sleep(.3)
                if len(api('history.get',{'itemids':[source],'history':3,'output':['clock']}))!=before+len(entries):raise RuntimeError('native Agent dedup did not preserve exact source count')
            # Wait for periodic calculated values after processing, without adding
            # source samples. The source/dependent sequence is never retried here.
            boundary=int(time.time())+2
            wait(lambda:all(int(i['lastclock'])>=boundary for i in api('item.get',{'itemids':list(calculated.values()),'output':['lastclock','state']}) if i['state']=='0'),30)
            time.sleep(.4)
            items=api('item.get',{'hostids':[host],'output':['itemid','key_','type','value_type','lastvalue','lastclock','state','error']})
            histories={}
            for it in items:
                if it['type']=='15':continue
                hs=api('history.get',{'itemids':[it['itemid']],'history':int(it['value_type']),'output':['clock','ns','value']})
                histories[it['itemid']]=sorted(hs,key=lambda r:(int(r['clock']),int(r['ns'])))
            problems=api('problem.get',{'objectids':[trigger],'recent':True,'output':['eventid','clock','ns','name','r_eventid','r_clock','r_ns']})
            state=api('trigger.get',{'triggerids':[trigger],'output':['value','state']})[0]
            stage={'name':str(index),'config':config,'host':hostname,'source':source,'packets':[[{k:v for k,v in e.items() if k!='itemid'} for e in p] for p in packets],'native_packets':packets,'ack':ack,'restart':restart,'items':items,'history':histories,'problems':problems,'trigger':state}
            stages.append(stage)
            cases_out=cases+[{'name':label,'stages':stages}]
            (run/'sequence-closure.json').write_text(json.dumps({'version':version,'cases':cases_out},indent=2));print('SEQUENCE',version,label,index,flush=True)
        cases.append({'name':label,'stages':stages})
        api('host.update',{'hostid':host,'status':1})
    if not selected or 'correlated-batches' in selected:
        cases.append(capture_correlations(api,wait,docker,trapper,run,group,version,name))
    if not selected or 'inherited-identity' in selected:
        cases.append(capture_inherited(api,wait,docker,trapper,run,group,version,name,token))
    if not selected or 'host-overrides' in selected:
        cases.append(capture_host_overrides(api,wait,docker,trapper,run,group,version,name,token))
    if not selected or 'lld-host-policy' in selected:
        from zabbix_lld_host_policy import capture_lld_host_policy
        cases.append(capture_lld_host_policy(api,wait,docker,trapper,run,group,version,name,token))
    if not selected or 'lld-unlink' in selected:
        from zabbix_lld_unlink import capture_lld_unlink
        cases.append(capture_lld_unlink(api,wait,docker,trapper,run,group,version,name,token))
    if not selected or 'lld-prototype-policy' in selected:
        from zabbix_lld_prototype_policy import capture_lld_prototype_policy
        cases.append(capture_lld_prototype_policy(api,wait,docker,trapper,run,group,version,name,token))
    if not selected or 'lld-status-refresh' in selected:
        from zabbix_lld_status_refresh import capture_lld_status_refresh
        cases.append(capture_lld_status_refresh(api,wait,docker,trapper,run,group,version,name,token))
    if not selected or 'lld-deadline' in selected:
        from zabbix_lld_deadline import capture_lld_deadline
        cases.append(capture_lld_deadline(api,wait,docker,trapper,run,group,version,name,token))
    if 'lld-reclamation' in selected:
        from zabbix_lld_deadline import capture_lld_reclamation
        cases.append(capture_lld_reclamation(api,wait,docker,trapper,run,group,version,name,token))
    if 'lld-nested-sync' in selected and not version.startswith('7.4.'):
        raise RuntimeError('nested discovery prototypes require Zabbix 7.4')
    if version.startswith('7.4.') and (not selected or 'lld-nested-sync' in selected):
        from zabbix_lld_nested_sync import capture_nested_sync
        cases.append(capture_nested_sync(api,wait,docker,trapper,run,group,version,name,token))
    (run/'sequence-closure.json').write_text(json.dumps({'version':version,'cases':cases},indent=2))

def capture_correlations(api,wait,docker,trapper,run,group,version,name):
    hostname='sequence.correlated-batches'
    host=api('host.create',{'host':hostname,'groups':[{'groupid':group}],'status':1})['hostids'][0]
    items={};triggers=[]
    for key in ['old','new']:
        items[key]=api('item.create',{'hostid':host,'name':key,'key_':key,'type':7,'value_type':3,'delay':'60s'})['itemids'][0]
        triggers+=api('trigger.create',{'description':key,'event_name':key+' {ITEM.VALUE}','expression':'last(/'+hostname+'/'+key+')>0','type':1,'recovery_mode':2,'tags':[{'tag':key,'value':''},{'tag':'pair','value':'{ITEM.VALUE}'}]})['triggerids']
    rid=api('correlation.create',{'name':'Close matching pair','filter':{'evaltype':1,'conditions':[{'type':0,'tag':'old'},{'type':1,'tag':'new'},{'type':3,'oldtag':'pair','newtag':'pair'}]},'operations':[{'type':0},{'type':1}]})['correlationids'][0]
    rule=api('correlation.get',{'correlationids':[rid],'output':'extend','selectFilter':'extend','selectOperations':'extend'})[0];rule['source_id']=rid
    api('host.update',{'hostid':host,'status':0})
    file='correlated-batches-export.json';(run/file).write_text(api('configuration.export',{'format':'json','options':{'hosts':[host]}}))
    docker('exec',name+'-server','zabbix_server','-R','config_cache_reload')
    def cached():
        checks=trapper({'request':'active checks','host':hostname,'version':version})
        return isinstance(checks,list) and {c.get('key') for c in checks}==set(items)
    wait(cached,60);epoch=int(time.time())-20;stages=[]
    for index,(key,value,closed) in enumerate([('old','7',0),('new','8',0),('new','7',2),('old','8',2),('new','8',4)],1):
        sample={'host':hostname,'key':key,'value':value,'clock':epoch+index,'ns':index,'id':index}
        packet=dict(sample,itemid=items[key]);ack=trapper({'request':'agent data','host':hostname,'version':version,'session':'0123456789abcdef0123456789abcdef','data':[packet]})
        if 'failed: 0;' not in ack.get('info',''):raise RuntimeError(ack)
        def observed():
            ps=api('problem.get',{'objectids':triggers,'recent':True,'output':['eventid','clock','ns','name','r_eventid','r_clock','r_ns','correlationid']})
            (run/'correlation-progress.json').write_text(json.dumps(ps,indent=2))
            return ps if len(ps)==index and sum(p['r_eventid']!='0' for p in ps)==closed else None
        ps=wait(observed,35)
        for p in ps:p['correlation']='Close matching pair' if p.get('correlationid')==rid else ''
        current=api('item.get',{'hostids':[host],'output':['itemid','key_','type','lastvalue','lastclock','state']})
        history={i:sorted(api('history.get',{'itemids':[i],'history':3,'output':['clock','ns','value']}),key=lambda r:(int(r['clock']),int(r['ns']))) for i in items.values()}
        stages.append({'name':str(index),'config':file,'host':hostname,'packets':[[sample]],'native_packets':[[packet]],'ack':ack,'items':current,'history':history,'problems':ps})
        print('CORRELATION_BATCH',version,index,flush=True)
    return {'name':'correlated-batches','correlations':[rule],'stages':stages}

def capture_inherited(api, wait, docker, trapper, run, group, version, name, token):
    hostname = 'sequence.inherited-identity'
    template_group = group if version.startswith('6.0.') else api('templategroup.create', {'name': name+' inherited'})['groupids'][0]
    def template(label, key, multiplier):
        tid = api('template.create', {'host': label, 'groups': [{'groupid': template_group}]})['templateids'][0]
        item = api('item.create', {'hostid': tid, 'key_': key, 'name': 'Value', 'type': 7, 'value_type': 3, 'delay': '60s',
                                   'preprocessing': [{'type': 1, 'params': str(multiplier), 'error_handler': 0, 'error_handler_params': ''}]})['itemids'][0]
        api('trigger.create', {'description': 'Inherited alarm', 'expression': 'last(/'+label+'/'+key+')>0'})
        return tid, item
    first, item = template('Sequence origin', 'value', 1)
    second, _ = template('Sequence replacement', 'renamed', 2)
    host = api('host.create', {'host': hostname, 'groups': [{'groupid': group}], 'templates': [{'templateid': first}]})['hostids'][0]
    stages, baseline = [], None
    epoch = int(time.time())-30

    def stage(label, key, value=None, multiplier=1, reset_problems=False):
        nonlocal baseline
        index = len(stages)+1
        baseline = snapshot_api(docker, run, name, token, hostname, 'inherited-'+label+'-snapshot.json', baseline)
        docker('exec', name+'-server', 'zabbix_server', '-R', 'config_cache_reload')
        want_keys = {key} if key else set()
        def cached():
            checks = trapper({'request': 'active checks', 'host': hostname, 'version': version})
            return isinstance(checks, list) and {c['key'] for c in checks} == want_keys
        wait(cached, 60)
        items = api('item.get', {'hostids': [host], 'output': ['itemid','key_','type','templateid','state']})
        assert {row['key_'] for row in items} == want_keys, items
        triggers = api('trigger.get', {'hostids': [host], 'output': ['triggerid','templateid','state','value']})
        packets, native_packets, ack, history = [], [], None, {}
        if value is not None:
            source = items[0]['itemid']
            sample = {'host': hostname, 'key': key, 'id': index, 'clock': epoch+index, 'ns': index, 'value': str(value)}
            native = dict(sample, itemid=source)
            ack = trapper({'request': 'agent data', 'host': hostname, 'version': version, 'session': '0123456789abcdef0123456789abcdef', 'data': [native]})
            assert 'failed: 0;' in ack.get('info', ''), ack
            def observed():
                rows = api('history.get', {'itemids': [source], 'history': 3, 'output': ['clock','ns','value']})
                state = api('trigger.get', {'triggerids': [triggers[0]['triggerid']], 'output': ['value']})[0]['value']
                return rows if state == str(int(value > 0)) and any(int(r['ns']) == index and r['value'] == str(value*multiplier) for r in rows) else None
            history[source] = sorted(wait(observed, 30), key=lambda r: (int(r['clock']),int(r['ns'])))
            packets, native_packets = [[sample]], [[native]]
        elif items:
            source = items[0]['itemid']
            history[source] = sorted(api('history.get', {'itemids': [source], 'history': 3, 'output': ['clock','ns','value']}), key=lambda r: (int(r['clock']),int(r['ns'])))
        triggers = api('trigger.get', {'hostids': [host], 'output': ['triggerid','templateid','state','value']})
        problems = api('problem.get', {'objectids': [t['triggerid'] for t in triggers], 'recent': True,
                                      'output': ['eventid','clock','ns','name','r_eventid','r_clock','r_ns']}) if triggers else []
        stages.append({'name':label, 'config':baseline, 'host':hostname, 'packets':packets, 'native_packets':native_packets, 'ack':ack,
                       'items':items, 'history':history, 'problems':problems, 'trigger':triggers[0] if triggers else None,
                       'reset_problems':reset_problems, 'exact_items':True})
        (run/'inherited-progress.json').write_text(json.dumps(stages, indent=2))
        print('INHERITED', version, label, flush=True)

    stage('link', 'value', 5)
    api('item.update', {'itemid': item, 'key_': 'renamed'})
    stage('rename', 'renamed', 6)
    api('host.update', {'hostid': host, 'templates': []})
    stage('unlink-keep', 'renamed', 0)
    api('host.update', {'hostid': host, 'templates': [{'templateid': first}]})
    stage('relink', 'renamed', 7)
    api('host.update', {'hostid': host, 'templates': []})
    api('host.update', {'hostid': host, 'templates': [{'templateid': second}]})
    stage('replace-keep', 'renamed', 4, 2)
    api('host.update', {'hostid': host, 'templates_clear': [{'templateid': second}]})
    stage('unlink-clear', None, reset_problems=True)
    api('host.update', {'hostid': host, 'templates': [{'templateid': second}]})
    stage('recreate', 'renamed', 9, 2)
    # The gateway can miss the empty configuration between these two operations.
    api('host.update', {'hostid': host, 'templates_clear': [{'templateid': second}]})
    api('host.update', {'hostid': host, 'templates': [{'templateid': second}]})
    stage('recreate-between-syncs', 'renamed', 3, 2, reset_problems=True)
    return {'name':'inherited-identity', 'stages':stages}

def capture_host_overrides(api, wait, docker, trapper, run, group, version, name, token):
    hostname = 'sequence.host-overrides'
    modern = not version.startswith('6.0.')
    template_group = api('templategroup.create', {'name': name+' overrides'})['groupids'][0] if modern else group
    template = 'Sequence policy'
    tid = api('template.create', {'host':template, 'groups':[{'groupid':template_group}]})['templateids'][0]
    api('item.create', {'hostid':tid, 'key_':'value', 'name':'Value', 'type':7, 'value_type':3,
                        'delay':'60s', 'history':'1h', 'trends':'1d'})
    api('trigger.create', {'description':'Policy alarm', 'expression':'last(/'+template+'/value)>0'})
    host = api('host.create', {'host':hostname, 'groups':[{'groupid':group}], 'templates':[{'templateid':tid}]})['hostids'][0]
    sibling = hostname + '.sibling'
    sibling_id = api('host.create', {'host':sibling, 'groups':[{'groupid':group}], 'templates':[{'templateid':tid}]})['hostids'][0]
    item = api('item.get', {'hostids':[host], 'output':['itemid']})[0]['itemid']
    trigger = api('trigger.get', {'hostids':[host], 'output':['triggerid']})[0]['triggerid']
    item_fields = ['itemid','key_','type','delay','history','trends','status'] + (['timeout'] if modern else [])
    trigger_fields = ['triggerid','state','value','status']
    stages, baseline = [], None
    epoch = int(time.time())-30

    def stage(label, value, expect_problem):
        nonlocal baseline
        index = len(stages)+1
        items = api('item.get', {'itemids':[item], 'output':item_fields})
        sibling_item = api('item.get', {'hostids':[sibling_id], 'output':item_fields})[0]
        sibling_trigger = api('trigger.get', {'hostids':[sibling_id], 'output':trigger_fields})[0]
        baseline = snapshot_api(docker, run, name, token, hostname+','+sibling, 'policy-'+label+'-snapshot.json', baseline)
        docker('exec',name+'-server','zabbix_server','-R','config_cache_reload')
        enabled = items[0]['status']=='0'
        def cached():
            checks = trapper({'request':'active checks','host':hostname,'version':version})
            if not isinstance(checks,list):
                return False
            keys = [c for c in checks if c['key']=='value']
            if not enabled:
                return not keys
            # 6.0 responds with seconds. Newer versions use an interval string.
            delay = items[0]['delay']
            return len(keys)==1 and str(keys[0]['delay']) in {delay,delay.removesuffix('s')}
        wait(cached,60)
        packets, native_packets, ack = [], [], None
        def history():
            rows = api('history.get', {'itemids':[item], 'history':3, 'output':['clock','ns','value']})
            return sorted(rows,key=lambda r:(int(r['clock']),int(r['ns'])))
        if value is not None:
            sample = {'host':hostname,'key':'value','id':index,'clock':epoch+index,'ns':index,'value':str(value)}
            native = dict(sample,itemid=item)
            ack = trapper({'request':'agent data','host':hostname,'version':version,'session':'0123456789abcdef0123456789abcdef','data':[native]})
            assert 'failed: 0;' in ack.get('info',''),ack
            wait(lambda:any(int(r['ns'])==index for r in history()),30)
            packets, native_packets = [[sample]], [[native]]
        def observed():
            tr = api('trigger.get', {'triggerids':[trigger], 'output':trigger_fields})[0]
            if tr['value']!=str(int(expect_problem)):
                return None
            ps = api('problem.get', {'objectids':[trigger], 'recent':True,'output':['eventid','clock','ns','name','r_eventid','r_clock','r_ns']})
            return (tr,ps) if any(p['r_eventid']=='0' for p in ps)==expect_problem else None
        tr, problems = wait(observed,30)
        stages.append({'name':label, 'config':baseline, 'host':hostname, 'packets':packets, 'native_packets':native_packets,
                       'ack':ack, 'items':items, 'history':{item:history()}, 'trigger':tr, 'problems':problems, 'exact_items':True,
                       'policy_sibling':{'host':sibling,'item':sibling_item,'trigger':sibling_trigger}})
        print('HOST_POLICY',version,label,flush=True)

    stage('inherited',5,True)
    changes = {'itemid':item,'delay':'15s','history':'2h','trends':'2d','status':1}
    api('item.update',changes)
    api('trigger.update',{'triggerid':trigger,'status':1})
    stage('disabled',None,True)
    api('item.update',{'itemid':item,'status':0})
    stage('trigger-disabled',0,True)
    api('trigger.update',{'triggerid':trigger,'status':0})
    stage('enabled',0,False)
    return {'name':'host-overrides','stages':stages}
