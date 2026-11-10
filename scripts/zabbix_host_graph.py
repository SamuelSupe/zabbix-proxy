"""Native host prototype macro inheritance, template refresh and nested hosts."""
import json,time,itertools

def capture(api,wait,docker,trapper,run,group,version,name):
    profile='.'.join(version.split('.')[:2]);modern=profile!='6.0';nested=profile=='7.4'
    for h in api('host.get',{'filter':{'host':['Zabbix server']},'output':['hostid']}):api('host.update',{'hostid':h['hostid'],'status':1})
    tg=api('templategroup.create',{'name':name+' templates'})['groupids'][0] if modern else group
    globals={'{$GLOBAL_EDGE}':'47','{$GLOBAL_ONLY}':'43'}
    for macro,value in globals.items():api('usermacro.createglobal',{'macro':macro,'value':value})
    def template(label,values):return api('template.create',{'host':label,'groups':[{'groupid':tg}],'macros':[{'macro':k,'value':v} for k,v in values.items()]})['templateids'][0]
    root_template=template('Root defaults',{'{$TEMPLATE_SCOPE}':'23'})
    shared_macros={'{$SHARED}':'11','{$TEMPLATE_SCOPE}':'31','{$GLOBAL_EDGE}':'53'}
    children={role:template('Child '+role,shared_macros) for role in ['inherit','override']}
    grand=template('Grand defaults',{'{$SHARED}':'29','{$TEMPLATE_SCOPE}':'37','{$GLOBAL_EDGE}':'61'})
    item_keys={'shared':'{$SHARED}','owner':'{$OWNER_ONLY}','template':'{$TEMPLATE_SCOPE}','global_override':'{$GLOBAL_EDGE}','global_only':'{$GLOBAL_ONLY}'}
    item_ids={}
    for tpl in list(children.values())+[grand]:
        for key,macro in item_keys.items():item_ids[tpl,key]=api('item.create',{'hostid':tpl,'name':key,'key_':key,'type':7,'value_type':3,'delay':'60s','preprocessing':[{'type':1,'params':macro,'error_handler':0,'error_handler_params':''}]})['itemids'][0]
        label=next(('Child '+r for r,id in children.items() if id==tpl),'Grand defaults')
        api('trigger.create',{'description':'Persistent problem','expression':'last(/'+label+'/shared)>0','manual_close':1})
    root_name='host.graph.root'
    root=api('host.create',{'host':root_name,'groups':[{'groupid':group}],'templates':[{'templateid':root_template}],'macros':[{'macro':'{$SHARED}','value':'7'},{'macro':'{$OWNER_ONLY}','value':'13'}]})['hostids'][0]
    params={'hostid':root,'name':'Hosts','key_':'hosts','type':7,'delay':'60s','lifetime':'1h','lld_macro_paths':[{'lld_macro':'{#NODE}','path':'$.node'}]}
    if modern:params.update(lifetime_type=1,lifetime='0',enabled_lifetime_type=2)
    rule=api('discoveryrule.create',params)['itemids'][0]
    for role,tpl in children.items():
        macros=[{'macro':'{$NODE}','value':'{#NODE}'}]
        if role=='override':macros.append({'macro':'{$SHARED}','value':'17'})
        api('hostprototype.create',{'ruleid':rule,'host':role+'-{#NODE}','groupLinks':[{'groupid':group}],'templates':[{'templateid':tpl}],'macros':macros})
        if nested:
            child_rule=api('discoveryrule.create',{'hostid':tpl,'name':'Nested hosts','key_':'children','type':23,'lifetime_type':1,'enabled_lifetime_type':2,'preprocessing':[{'type':12,'params':'$.children','error_handler':0,'error_handler_params':''}],'lld_macro_paths':[{'lld_macro':'{#LEAF}','path':'$.leaf'}]})['itemids'][0]
            api('hostprototype.create',{'ruleid':child_rule,'host':'grand-'+role+'-{#NODE}-{#LEAF}','groupLinks':[{'groupid':group}],'templates':[{'templateid':grand}],'macros':[{'macro':'{$GRAND}','value':'{#LEAF}'}]})
    templates=[root_template,*children.values(),grand]
    def export(file):(run/file).write_text(api('configuration.export',{'format':'json','options':{'hosts':[root],'templates':templates}}))
    export('host-graph-initial-export.json')
    def sync():docker('exec',name+'-server','zabbix_server','-R','config_cache_reload');time.sleep(1.5)
    counter=itertools.count(1);session='0123456789abcdef0123456789abcdef'
    def packet(host,data):return trapper({'request':'agent data','host':host,'version':version,'session':session,'data':[dict(host=host,id=next(counter),clock=int(time.time()),**v) for v in data]})
    rows=[{'node':n,'children':[{'leaf':'a','{#NODE}':n}]} for n in ['one','two']]
    def feed(value):return packet(root_name,[{'itemid':rule,'key':'hosts','value':json.dumps(value)}])
    def managed():return api('host.get',{'groupids':[group],'output':['hostid','host','status'],'selectMacros':'extend'})
    def hosts_ready(want):
        feed(rows);hosts=[h for h in managed() if h['host']!=root_name]
        (run/'host-graph-hosts-progress.json').write_text(json.dumps(hosts,indent=2))
        return hosts if len(hosts)==want else None
    sync();wait(lambda:hosts_ready(8 if nested else 4),80)
    snapshots=[];identities={};faults={}
    def observe(label,template_changed=False):
        sync();clock=int(time.time())
        def collected():
            result={};ready=True
            for h in managed():
                if h['host']==root_name:continue
                values=api('item.get',{'hostids':[h['hostid']],'output':['itemid','key_','status','lastclock','lastvalue','state','error']})
                wanted=6 if template_changed and not h['host'].startswith('grand-') else 5
                if len(values)!=wanted:ready=False
                if h['status']=='0':
                    packet(h['host'],[{'itemid':v['itemid'],'key':v['key_'],'value':'2'} for v in values])
                    if any(int(v['lastclock'])<clock or v['state']!='0' for v in values):ready=False
                for v in values:
                    k=h['host']+'/'+v['key_'];prior=identities.setdefault(k,v['itemid']);assert prior==v['itemid'],('item identity changed',k,prior,v)
                result[h['host']]={'enabled':h['status']=='0','macros':{m['macro']:m['value'] for m in h['macros']},'values':{v['key_']:v['lastvalue'] for v in values},'keys':sorted(v['key_'] for v in values)}
            (run/'host-graph-values-progress.json').write_text(json.dumps(result,indent=2))
            return result if ready else None
        result=wait(collected,65)
        problem_rows=api('problem.get',{'hostids':[h['hostid'] for h in managed() if h['host']!=root_name],'output':['eventid','objectid']})
        for p in problem_rows:
            prior=faults.setdefault(p['objectid'],p['eventid']);assert prior==p['eventid'],('problem identity changed',p)
        snapshots.append({'name':label,'hosts':result,'problems':len(problem_rows)})
        (run/'host-graph-progress.json').write_text(json.dumps(snapshots,indent=2))
    observe('initial')
    for role,tpl in children.items():
        values=dict(shared_macros,**{'{$GLOBAL_EDGE}':'59'})
        api('template.update',{'templateid':tpl,'macros':[{'macro':k,'value':v} for k,v in values.items()]})
        api('item.create',{'hostid':tpl,'name':'Extra','key_':'extra','type':7,'value_type':3,'delay':'60s'})
    export('host-graph-template-export.json');observe('template',True)
    api('host.update',{'hostid':root,'macros':[{'macro':'{$SHARED}','value':'7'},{'macro':'{$OWNER_ONLY}','value':'19'}]})
    export('host-graph-owner-export.json');observe('owner_pending',True);sync()
    def inherited():
        feed(rows);hosts=[h for h in managed() if h['host']!=root_name]
        return hosts if all(any(m['macro']=='{$OWNER_ONLY}' and m['value']=='19' for m in h['macros']) for h in hosts) else None
    wait(inherited,65);observe('owner',True)
    if modern:
        reduced=rows[:1]
        def lost():
            feed(reduced);hs={h['host']:h['status'] for h in managed()}
            return hs if hs.get('inherit-two')=='1' and hs.get('override-two')=='1' else None
        wait(lost,80);observe('lost',True)
        restored=json.loads(json.dumps(rows));restored[1]['children'][0]['leaf']='b'
        def again():
            feed(restored);hs={h['host']:h['status'] for h in managed()}
            if hs.get('inherit-two')!='0' or hs.get('override-two')!='0':return None
            if nested and not all(hs.get('grand-'+r+'-two-b')=='0' and hs.get('grand-'+r+'-two-a')=='1' for r in children):return None
            return hs
        wait(again,95);observe('rediscovered',True)
    fixture={'passed':True,'version':version,'globals':globals,'rows':rows,'snapshots':snapshots,'identities_stable':True,'problem_identities_stable':True,'nested':nested}
    (run/'host-graph.json').write_text(json.dumps(fixture,indent=2));print('HOST_GRAPH',version,'passed',flush=True)
