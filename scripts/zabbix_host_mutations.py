"""Capture native rename, template unlink/relink and host override transitions."""
import itertools,json,time

def capture(api,wait,docker,trapper,run,group,version,name):
    modern=not version.startswith('6.0.');nested=version.startswith('7.4.')
    for h in api('host.get',{'filter':{'host':['Zabbix server']},'output':['hostid']}):api('host.update',{'hostid':h['hostid'],'status':1})
    tg=api('templategroup.create',{'name':name+' templates'})['groupids'][0] if modern else group
    def template(label):return api('template.create',{'host':label,'groups':[{'groupid':tg}]})['templateids'][0]
    owner=template('Mutation owner');base=template('Mutation base');remove=template('Mutation removable');extra=template('Mutation extra')
    templates=[owner,base,remove,extra]
    for tid,key in [(base,'base'),(remove,'removable'),(extra,'extra')]:
        api('item.create',{'hostid':tid,'name':key,'key_':key,'type':7,'value_type':3,'delay':'60s'})
        label={base:'Mutation base',remove:'Mutation removable',extra:'Mutation extra'}[tid]
        api('trigger.create',{'description':key,'event_name':key+' {HOST.HOST}','expression':'last(/'+label+'/'+key+')>0','manual_close':1})
    params={'hostid':owner,'name':'Hosts','key_':'hosts','type':7,'delay':'60s','lifetime':'1h','lld_macro_paths':[{'lld_macro':'{#ID}','path':'$.id'},{'lld_macro':'{#ROLE}','path':'$.role'},{'lld_macro':'{#LABEL}','path':'$.label'}]}
    if modern:params.update(lifetime_type=1,lifetime='0',enabled_lifetime_type=2)
    def override(label,step,role,stop,operations):return {'name':label,'step':step,'stop':stop,'filter':{'evaltype':0,'conditions':[{'macro':'{#ROLE}','value':role,'operator':8}]},'operations':operations}
    def operation(**values):return dict(operationobject=3,operator=2,value='',**values)
    overrides=[override('hide',1,'hide',1,[operation(opdiscover={'discover':1})]),override('blue',2,'blue',0,[operation(opstatus={'status':1},optemplate=[{'templateid':extra}],opinventory={'inventory_mode':1},optag=[{'tag':'route','value':'blue'},{'tag':'row','value':'{#ID}'}])]),override('stop',3,'stop',1,[operation(opinventory={'inventory_mode':0},optag=[{'tag':'route','value':'stop'}])]),override('fallback',4,'.*',0,[operation(optag=[{'tag':'route','value':'fallback'}])])]
    params['overrides']=overrides
    rule_template=api('discoveryrule.create',params)['itemids'][0]
    prototype=api('hostprototype.create',{'ruleid':rule_template,'host':'node-{#ID}','name':'Node {#LABEL}','groupLinks':[{'groupid':group}],'templates':[{'templateid':base},{'templateid':remove}],'macros':[{'macro':'{$ROW}','value':'{#ID}'}],'tags':[{'tag':'prototype','value':'yes'}]})['hostids'][0]
    if nested:
        grand=template('Mutation grand');templates.append(grand)
        api('item.create',{'hostid':grand,'name':'grand','key_':'grand','type':7,'value_type':3,'delay':'60s'})
        api('trigger.create',{'description':'grand','event_name':'grand {HOST.HOST}','expression':'last(/Mutation grand/grand)>0','manual_close':1})
        children=api('discoveryrule.create',{'hostid':remove,'name':'Children','key_':'children','type':23,'lifetime_type':1,'enabled_lifetime_type':2,'preprocessing':[{'type':12,'params':'$.children','error_handler':0,'error_handler_params':''}],'lld_macro_paths':[{'lld_macro':'{#LEAF}','path':'$.leaf'}]})['itemids'][0]
        api('hostprototype.create',{'ruleid':children,'host':'grand-{#ID}-{#LEAF}','groupLinks':[{'groupid':group}],'templates':[{'templateid':grand}],'macros':[{'macro':'{$ROW}','value':'grand-{#ID}-{#LEAF}'}]})
    root_name='mutations.root';root=api('host.create',{'host':root_name,'groups':[{'groupid':group}],'templates':[{'templateid':owner}]})['hostids'][0]
    rule=api('discoveryrule.get',{'hostids':[root],'output':['itemid','key_']})[0]['itemid']
    def sync():docker('exec',name+'-server','zabbix_server','-R','config_cache_reload');time.sleep(1.5)
    sequence=itertools.count(1)
    def packet(host,data):return trapper({'request':'agent data','host':host,'version':version,'session':'0123456789abcdef0123456789abcdef','data':[dict(host=host,id=next(sequence),clock=int(time.time()),**v) for v in data]})
    def feed(rows):return packet(root_name,[{'itemid':rule,'key':'hosts','value':json.dumps(rows)}])
    def managed():return [h for h in api('host.get',{'groupids':[group],'output':['hostid','host','name','status','inventory_mode'],'selectMacros':'extend','selectTags':'extend','selectParentTemplates':['host']}) if any(m['macro']=='{$ROW}' for m in h['macros'])]
    rows=[{'id':'a','role':'blue','label':'A'},{'id':'b','role':'base','label':'B'},{'id':'c','role':'stop','label':'C'}]
    for row in rows:row['children']=[{'leaf':'x','{#ID}':row['id']}]
    snapshots=[];configs=[];expected_keys={};ever_active=set();remove_linked=True;grand_expected=set()
    def export(label,static=None):
        file='mutation-'+label+'-export.json';(run/file).write_text(api('configuration.export',{'format':'json','options':{'hosts':[root]+([static] if static else []),'templates':templates}}));configs.append(file);return file
    def observe(label,config=None,input_rows=None,expected=None):
        sync()
        if input_rows is not None:
            for row in input_rows:
                if row['role']!='hide':expected_keys[row['id']]={'base'}|({'removable'} if remove_linked else set())|({'extra'} if row['role']=='blue' else set())
            if nested:
                if remove_linked:grand_expected.update('grand-'+r['id']+'-x' for r in input_rows if r['id'] in ever_active)
                else:grand_expected.clear()
                if not snapshots:grand_expected.update(['grand-b-x','grand-c-x'])
            def applied():
                feed(input_rows);hs=managed();view={next(m['value'] for m in h['macros'] if m['macro']=='{$ROW}'):h for h in hs}
                if expected and not all(row in view and all(view[row].get(k)==v for k,v in fields.items()) for row,fields in expected.items()):return None
                return view if set(view)==set(expected_keys)|grand_expected else None
            wait(applied,85)
        clock=int(time.time())
        def collected():
            result={};problems={};ready=True
            for h in managed():
                row=next(m['value'] for m in h['macros'] if m['macro']=='{$ROW}')
                items=api('item.get',{'hostids':[h['hostid']],'output':['itemid','key_','state','lastclock','lastvalue']})
                ready=ready and {i['key_'] for i in items}==expected_keys.get(row,{'grand'})
                if h['status']=='0' and items:
                    ever_active.add(row)
                    packet(h['host'],[{'itemid':i['itemid'],'key':i['key_'],'value':'2'} for i in items])
                    ready=ready and all(int(i['lastclock'])>=clock and i['state']=='0' for i in items)
                result[row]={'host':h['host'],'name':h['name'],'enabled':h['status']=='0','inventory_mode':h['inventory_mode'],'templates':sorted(t['host'] for t in h['parentTemplates']),'tags':sorted(h['tags'],key=lambda t:(t['tag'],t['value'])),'items':{i['key_']:i['itemid'] for i in items},'hostid':h['hostid']}
                live={t['triggerid']:t['description'] for t in api('trigger.get',{'hostids':[h['hostid']],'output':['triggerid','description']})}
                ps=api('problem.get',{'hostids':[h['hostid']],'output':['eventid','objectid','name']})
                problems[row]={live[p['objectid']]:{'id':p['eventid'],'name':p['name']} for p in ps if p['objectid'] in live}
                if row in ever_active:ready=ready and set(problems[row])==expected_keys.get(row,{'grand'})
            (run/'host-mutations-current.json').write_text(json.dumps({'hosts':result,'problems':problems},indent=2))
            return (result,problems) if ready else None
        hs,ps=wait(collected,65)
        snapshots.append({'name':label,'config':config,'rows':json.loads(json.dumps(input_rows)),'hosts':hs,'problems':ps})
        (run/'host-mutations-progress.json').write_text(json.dumps(snapshots,indent=2))
        print('HOST_MUTATION',version,label,flush=True)
    observe('initial',export('initial'),rows,{'a':{'status':'1'},'b':{'status':'0'},'c':{'status':'0'}})
    changed=[dict(r) for r in rows];changed[0]['role']='base';changed[1]['role']='blue';changed[2]['role']='hide'
    observe('overrides',input_rows=changed,expected={'a':{'status':'1'},'b':{'status':'0'},'c':{'status':'1' if modern else '0'}})
    changed[1]['label']='New B';observe('visible-name',input_rows=changed,expected={'b':{'name':'Node New B'}})
    api('hostprototype.update',{'hostid':prototype,'host':'renamed-{#ID}','name':'Renamed {#LABEL}'})
    observe('rename-pending',export('rename'))
    observe('rename',input_rows=changed,expected={'a':{'host':'renamed-a'},'b':{'host':'renamed-b'}})
    blocked=api('host.create',{'host':'blocked-b','groups':[{'groupid':group}]})['hostids'][0]
    api('hostprototype.update',{'hostid':prototype,'host':'blocked-{#ID}'})
    observe('rename-collision',export('collision',blocked),changed,{'a':{'host':'blocked-a'},'b':{'host':'renamed-b'}})
    api('host.delete',[blocked]);observe('collision-release',export('released'),changed,{'b':{'host':'blocked-b'}})
    remove_linked=False
    api('hostprototype.update',{'hostid':prototype,'templates':[{'templateid':base}]})
    observe('unlink-pending',export('unlink'))
    restored=[dict(r,role='base') for r in changed]
    observe('unlink',input_rows=restored,expected={'c':{'host':'blocked-c','status':'0'}})
    # The removed template's items must be new objects on a later relink.
    remove_linked=True
    api('hostprototype.update',{'hostid':prototype,'templates':[{'templateid':base},{'templateid':remove}]})
    observe('relink-pending',export('relink'))
    observe('relink',input_rows=restored)
    api('hostprototype.update',{'hostid':prototype,'status':1})
    observe('create-disabled-pending',export('disabled'))
    observe('create-disabled-existing',input_rows=restored)
    lost=[dict(r) for r in restored];lost[1]['role']='hide'
    observe('lost-disabled-prototype',input_rows=lost,expected={'b':{'status':'1' if modern else '0'}})
    observe('restore-disabled-prototype',input_rows=restored,expected={'b':{'status':'0'}})
    new=restored+[{'id':'d','role':'base','label':'D','children':[{'leaf':'x','{#ID}':'d'}]}]
    observe('new-disabled-host',input_rows=new,expected={'d':{'host':'blocked-d','status':'1'}})
    paths=params['lld_macro_paths']+[{'lld_macro':'{#ALIAS}','path':'$.alias'}]
    api('discoveryrule.update',{'itemid':rule_template,'lld_macro_paths':paths})
    api('hostprototype.update',{'hostid':prototype,'host':'{#ALIAS}'})
    aliased=[dict(r,alias='alias-'+r['id']) for r in new]
    observe('alias-rename',export('alias'),aliased,{'b':{'host':'alias-b'}})
    reused=aliased+[{'id':'e','role':'base','label':'E','alias':'node-b','children':[{'leaf':'x','{#ID}':'e'}]}]
    observe('reused-original-name',input_rows=reused,expected={'e':{'host':'node-b','status':'1'}})
    api('host.update',{'hostid':root,'macros':[{'macro':'{$UNUSED}','value':'1'}]})
    observe('reused-name-publish',export('reused'))
    for before,after in zip(snapshots,snapshots[1:]):
        for row,h in before['hosts'].items():
            if row not in after['hosts']:continue
            assert after['hosts'][row]['hostid']==h['hostid'],('renamed host recreated',before['name'],after['name'],row)
    (run/'host-mutations.json').write_text(json.dumps({'passed':True,'version':version,'root':root_name,'snapshots':snapshots,'configs':configs},indent=2))
