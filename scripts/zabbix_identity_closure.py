"""Native source identity, configured host rename and template deletion oracle."""
import itertools,json,time,pathlib,subprocess

def capture(api,wait,docker,trapper,run,group,version,name,token):
    modern=not version.startswith('6.0.')
    for h in api('host.get',{'filter':{'host':['Zabbix server']},'output':['hostid']}):api('host.update',{'hostid':h['hostid'],'status':1})
    baseline=None
    sequence=itertools.count(1);stages=[];repo=pathlib.Path(__file__).resolve().parents[1]
    def host(label):return api('host.create',{'host':label,'groups':[{'groupid':group}]})['hostids'][0]
    def sync():docker('exec',name+'-server','zabbix_server','-R','config_cache_reload');time.sleep(1.1)
    def packet(owner,entries):return trapper({'request':'agent data','host':owner,'version':version,'session':'abcdef0123456789abcdef0123456789','data':[dict(host=owner,id=next(sequence),clock=int(time.time()),**entry) for entry in entries]})
    def snapshot(label,names):
        nonlocal baseline
        names=["identity.source" if n=="identity.renamed" else n for n in names]
        file='identity-'+label+'-snapshot.json';secret=run/'.native-api-token';secret.write_text(token);secret.chmod(0o600)
        port=docker('port',name+'-web','8080/tcp').split(':')[-1]
        env={'ZABBIX_NATIVE_API_URL':'http://host.docker.internal:'+port+'/api_jsonrpc.php','ZABBIX_NATIVE_API_HOSTS':','.join(names),'ZABBIX_NATIVE_API_TOKEN':'/src/'+str(secret.relative_to(repo)),'ZABBIX_NATIVE_API_SNAPSHOT':'/src/'+str((run/file).relative_to(repo))}
        if baseline:env['ZABBIX_NATIVE_API_BASELINE']='/src/'+str((run/baseline).relative_to(repo))
        cmd=['docker','run','--rm','-v',str(repo)+':/src','-v',str(pathlib.Path.home()/'go/pkg/mod')+':/go/pkg/mod','-v','zabbix-proxy-go-build:/root/.cache/go-build']
        for k,v in env.items():cmd+=['-e',k+'='+v]
        try:
            p=subprocess.run(cmd+['zabbix-proxy-dev','go','test','./internal/config','-run','^TestNativeAPIConfigurationSnapshot$','-count=1','-v'],capture_output=True,text=True);(run/(label+'-api.log')).write_text(p.stdout+p.stderr)
            if p.returncode:raise RuntimeError(p.stdout+p.stderr)
        finally:secret.unlink(missing_ok=True)
        baseline=file
        return file
    def view(ids):
        result={};problems={};observed_items=[]
        for h in api('host.get',{'hostids':ids,'output':['hostid','host','name','status'],'selectMacros':'extend'}):
            items=api('item.get',{'hostids':[h['hostid']],'output':['hostid','itemid','key_','name','status','lastvalue','lastclock','type','delay','state'],'selectPreprocessing':'extend'})
            observed_items.extend(items)
            active=api('trigger.get',{'hostids':[h['hostid']],'output':['triggerid','description','status']});descriptions={t['triggerid']:t['description'] for t in active}
            result[h['hostid']]={'host':h['host'],'name':h['name'],'enabled':h['status']=='0','macros':{m['macro']:m['value'] for m in h['macros']},'items':{i['key_']:{'id':i['itemid'],'name':i['name'],'enabled':i['status']=='0','delay':i['delay'],'value':i['lastvalue'],'state':i['state']} for i in items},'triggers':{t['description']:t['status']=='0' for t in active}}
            problems[h['hostid']]={descriptions[p['objectid']]:{'id':p['eventid'],'name':p['name']} for p in api('problem.get',{'hostids':[h['hostid']],'output':['eventid','objectid','name']}) if p['objectid'] in descriptions}
        return result,problems,observed_items
    root_name='identity.items';root=host(root_name)
    api('usermacro.create',{'hostid':root,'macro':'{$THRESHOLD}','value':'1'})
    rule=api('discoveryrule.create',{'hostid':root,'name':'Direct items','key_':'discover','type':7,'delay':'60s','lifetime':'1h'})['itemids'][0]
    main=api('itemprototype.create',{'hostid':root,'ruleid':rule,'name':'Value {#ID}','key_':'value[{#ID}]','type':7,'value_type':3,'delay':'60s','preprocessing':[{'type':1,'params':'2','error_handler':0,'error_handler_params':''}]})['itemids'][0]
    extra=api('itemprototype.create',{'hostid':root,'ruleid':rule,'name':'Extra {#ID}','key_':'extra[{#ID}]','type':7,'value_type':3,'delay':'60s'})['itemids'][0]
    trigger=api('triggerprototype.create',{'description':'Direct {#ID}','event_name':'Direct {#ID} {ITEM.KEY}','expression':'last(/'+root_name+'/value[{#ID}])>{$THRESHOLD}','manual_close':1})['triggerids'][0]
    (run/'identity-native-prototypes.json').write_text(json.dumps(api('triggerprototype.get',{'discoveryids':[rule],'output':['triggerid','description','expression','recovery_expression'],'selectFunctions':'extend','selectItems':['itemid','hostid','key_'],'selectDiscoveryRule':['itemid']}),indent=2))
    (run/'identity-native-export.json').write_text(api('configuration.export',{'format':'json','options':{'hosts':[root]}}))
    rows=[{'{#ID}':'a'},{'{#ID}':'b'}]
    def stage(label,roots,ids,feed=False,rule_key='discover',owner=root_name,problems_expected=None,manual=None,before_samples=None):
        file=snapshot(label,roots);sync()
        if feed:
            packet(owner,[{'itemid':rule,'key':rule_key,'value':json.dumps(rows)}]);time.sleep(1);sync()
        clock=int(time.time())
        def sampled():
            if feed:packet(owner,[{'itemid':rule,'key':rule_key,'value':json.dumps(rows)}])
            for h in api('host.get',{'hostids':ids,'output':['hostid','host','status']}):
                if h['status']=='1':continue
                items=api('item.get',{'hostids':[h['hostid']],'output':['itemid','key_','type','status','lastclock','lastvalue'],'selectPreprocessing':'extend'})
                packet(h['host'],[{'itemid':i['itemid'],'key':i['key_'],'value':'2'} for i in items if i['type']=='7' and i['status']=='0'])
            v,p,items=view(ids);(run/'identity-current.json').write_text(json.dumps([v,p],indent=2))
            if not all(h['items'] for h in v.values()):return None
            if label=='trigger-name' and not all(n.startswith('Renamed ') for ps in p.values() for n in ps):return None
            # Check exactly the rows recorded in this stage. A later query can
            # already see a completed sample while the captured value is stale.
            def ready(i):
                if not v[i['hostid']]['enabled'] or i['status']=='1':return True
                if i['type']=='15' and label in ['static-rename','static-item-disabled','static-host-disabled']:return i['state']=='1'
                return i['state']=='0' and int(i['lastclock'])>=clock and i['lastvalue']==str(2*int(i['preprocessing'][0]['params']) if i['preprocessing'] else 2)
            if not all(ready(i) for i in items):return None
            return (v,p) if problems_expected is None or sum(map(len,p.values()))==problems_expected else None
        v,p=wait(sampled,70)
        stages.append({'group':'configured','name':label,'snapshot':True,'config':file,'root':owner,'rule':rule_key,'rows':rows if feed else None,'hosts':v,'problems':p,'manual':manual or [],'BeforeSamples':before_samples or []})
        (run/'identity-progress.json').write_text(json.dumps(stages,indent=2));print('IDENTITY',version,label,flush=True)
    stage('direct-initial',[root_name],[root],True,problems_expected=2)
    api('triggerprototype.update',{'triggerid':trigger,'description':'Renamed {#ID}'})
    stage('trigger-name-pending',[root_name],[root],False,problems_expected=2)
    stage('trigger-name',[root_name],[root],True,problems_expected=2)
    discovered=api('item.get',{'hostids':[root],'filter':{'key_':['value[a]']},'output':['itemid']})[0]['itemid']
    api('item.update',{'itemid':discovered,'status':1})
    stage('manual-disable',[root_name],[root],False,problems_expected=2,manual=[{'Host':root_name,'Item':'value[a]','Enabled':False}])
    stage('manual-disable-rediscovery',[root_name],[root],True,problems_expected=2)
    api('item.update',{'itemid':discovered,'status':0})
    stage('manual-enable',[root_name],[root],True,problems_expected=2,manual=[{'Host':root_name,'Item':'value[a]','Enabled':True}])
    discovered_trigger=api('trigger.get',{'hostids':[root],'filter':{'description':['Renamed a']},'output':['triggerid']})[0]['triggerid']
    api('trigger.update',{'triggerid':discovered_trigger,'status':1})
    stage('manual-trigger-disable',[root_name],[root],True,problems_expected=2,manual=[{'Host':root_name,'TriggerName':'Renamed a','Enabled':False}])
    stage('manual-trigger-rediscovery',[root_name],[root],True,problems_expected=2)
    api('trigger.update',{'triggerid':discovered_trigger,'status':0})
    stage('manual-trigger-enable',[root_name],[root],True,problems_expected=2,manual=[{'Host':root_name,'TriggerName':'Renamed a','Enabled':True}])
    api('itemprototype.update',{'itemid':main,'key_':'renamed[{#ID}]'})
    stage('item-key',[root_name],[root],True,problems_expected=2)
    api('discoveryrule.update',{'itemid':rule,'key_':'discover.renamed'})
    stage('rule-key',[root_name],[root],True,rule_key='discover.renamed',problems_expected=2)
    api('itemprototype.delete',[extra]);stage('prototype-delete',[root_name],[root],False,rule_key='discover.renamed',problems_expected=2)
    api('itemprototype.create',{'hostid':root,'ruleid':rule,'name':'Extra {#ID}','key_':'extra[{#ID}]','type':7,'value_type':3,'delay':'60s'})
    stage('prototype-recreate',[root_name],[root],True,rule_key='discover.renamed',problems_expected=2)
    api('triggerprototype.delete',[trigger]);stage('trigger-delete',[root_name],[root],False,rule_key='discover.renamed',problems_expected=0)
    api('triggerprototype.create',{'description':'Renamed {#ID}','event_name':'Direct {#ID} {ITEM.KEY}','expression':'last(/'+root_name+'/renamed[{#ID}])>{$THRESHOLD}','manual_close':1})
    stage('trigger-recreate',[root_name],[root],True,rule_key='discover.renamed',problems_expected=2)
    source_name='identity.source';source=host(source_name);observer_name='identity.observer';observer=host(observer_name)
    api('item.create',{'hostid':source,'key_':'value','name':'value','type':7,'value_type':3,'delay':'60s'})
    source_trigger=api('trigger.create',{'description':'Static problem','event_name':'Static {HOST.HOST}','expression':'last(/'+source_name+'/value)>0','manual_close':1})['triggerids'][0]
    cross=api('item.create',{'hostid':observer,'key_':'cross','name':'cross','type':15,'value_type':0,'delay':'1s','params':'last(/'+source_name+'/value)'})['itemids'][0]
    stage('static-initial',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=1)
    api('trigger.update',{'triggerid':source_trigger,'event_name':'Static {HOST.HOST} {?last(/identity.source/value)}'})
    stage('event-expression-config',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=1)
    api('host.update',{'hostid':source,'host':'identity.renamed','name':'Renamed source'});source_name='identity.renamed'
    stage('static-rename',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=1)
    api('item.update',{'itemid':cross,'params':'last(/'+source_name+'/value)'})
    stage('calculation-repair',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=1)
    reused=host('identity.source')
    api('item.create',{'hostid':reused,'key_':'value','name':'value','type':7,'value_type':3,'delay':'60s'})
    stage('selector-name-reuse',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=1)
    value_item=api('item.get',{'hostids':[source],'filter':{'key_':['value']},'output':['itemid']})[0]['itemid']
    def recovered():
        response=packet(source_name,[{'itemid':value_item,'key':'value','value':'0'}])
        current=api('item.get',{'hostids':[source],'output':['key_','lastvalue','lastclock','state','error']})
        triggers=api('trigger.get',{'hostids':[source],'output':['triggerid','description','value','state','error']})
        problems=api('problem.get',{'hostids':[source],'output':['eventid','r_eventid','name']})
        (run/'identity-recovery-debug.json').write_text(json.dumps({'ack':response,'items':current,'triggers':triggers,'problems':problems},indent=2))
        return not any(p['r_eventid']=='0' for p in problems)
    wait(recovered,35)
    stage('renamed-new-problem',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=1,before_samples=[{'Host':source_name,'Key':'value','Value':'0'}])
    tg=api('templategroup.create',{'name':name+' identity templates'})['groupids'][0] if modern else group
    def template():
        tid=api('template.create',{'host':'Identity removable','groups':[{'groupid':tg}]})['templateids'][0]
        api('item.create',{'hostid':tid,'key_':'template.value','name':'template.value','type':7,'value_type':3,'delay':'60s'})
        api('trigger.create',{'description':'Template problem','expression':'last(/Identity removable/template.value)>0','manual_close':1})
        api('host.update',{'hostid':source,'templates':[{'templateid':tid}]});return tid
    tid=template();stage('template-link',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=2)
    api('template.delete',[tid]);stage('template-delete',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=1)
    template();stage('template-recreate',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=2)
    static_item=api('item.get',{'hostids':[source],'filter':{'key_':['value']},'output':['itemid']})[0]['itemid']
    static_trigger=api('trigger.get',{'hostids':[source],'filter':{'description':['Static problem']},'output':['triggerid']})[0]['triggerid']
    api('item.update',{'itemid':static_item,'status':1})
    stage('static-item-disabled',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=2)
    api('item.update',{'itemid':static_item,'status':0})
    stage('static-item-enabled',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=2)
    api('trigger.update',{'triggerid':static_trigger,'status':1})
    stage('static-trigger-disabled',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=2)
    api('trigger.update',{'triggerid':static_trigger,'status':0})
    stage('static-trigger-enabled',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=2)
    api('host.update',{'hostid':source,'status':1})
    stage('static-host-disabled',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=2)
    api('host.update',{'hostid':source,'status':0})
    stage('static-host-enabled',[source_name,observer_name],[source,observer],False,owner=source_name,problems_expected=2)
    (run/'identity-closure.json').write_text(json.dumps({'passed':True,'version':version,'stages':stages,'graphs':[]},indent=2))
