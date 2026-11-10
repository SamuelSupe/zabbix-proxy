"""Capture interacting LLD filters, overrides, macros and dependent prototypes."""
import itertools,json,time,os

def capture(api,wait,docker,trapper,run,group,version,name):
    for host in api('host.get',{'filter':{'host':['Zabbix server']},'output':['hostid']}):
        api('host.update',{'hostid':host['hostid'],'status':1})
    sequence=itertools.count(1);cases=[]
    rows=[{'{#ID}':'a','{#FLAG}':'yes'},{'{#ID}':'b','{#FLAG}':'no'},{'{#ID}':'c','{#FLAG}':'yes','{#MISSING}':'yes'}]
    def condition(macro,value='',operator=8,formulaid=None):
        return dict(macro=macro,value=value,operator=operator,**({'formulaid':formulaid} if formulaid else {}))
    def formula(text):
        conditions=[condition('{#MISSING}','yes',formulaid='A')]
        if 'B' in text:conditions.append(condition('{#FLAG}','yes',formulaid='B'))
        return {'evaltype':3,'formula':text,'conditions':conditions}
    def operation(**actions):return dict(operationobject=0,operator=2,value='',**actions)
    def override(label,step,operations,stop=0,filter=None):
        return dict(name=label,step=step,stop=stop,filter=filter or {'evaltype':1,'conditions':[condition('{#ID}',operator=12)]},operations=operations)
    definitions=[
        ('not-missing',formula('not A'),[],False),
        ('unknown-or-true',formula('A or B'),[],False),
        ('unknown-and-true',formula('A and B'),[],False),
        ('not-unknown-and-false',formula('not A and B'),[],False),
        ('not-unknown-or-false',formula('not A or B'),[],False),
        ('explicit-not-exists',{'evaltype':1,'conditions':[condition('{#MISSING}',operator=13)]},[],False),
        ('grouped-missing',{'evaltype':0,'conditions':[condition('{#MISSING}','yes'),condition('{#MISSING}',operator=13),condition('{#FLAG}','yes')]},[],False),
        ('override-missing-negation',None,[override('unknown-stop',1,[operation(opdiscover={'discover':1})],1,formula('not A')),override('later',2,[operation(opperiod={'delay':'17s'})])],False),
        ('override-priority',None,[override('first',1,[operation(opperiod={'delay':'11s'},ophistory={'history':'2d'},optrends={'trends':'3d'},optag=[{'tag':'layer','value':'first'}]),{'operationobject':1,'operator':2,'value':'','opseverity':{'severity':2}}]),override('last',2,[operation(opperiod={'delay':'19s'},ophistory={'history':'4d'},optrends={'trends':'5d'},optag=[{'tag':'layer','value':'last'}]),{'operationobject':1,'operator':2,'value':'','opseverity':{'severity':4}}])],False),
        ('override-stop-no-operation',None,[override('stop',1,[dict(operationobject=0,operator=0,value='unmatched',opperiod={'delay':'11s'})],1),override('ignored',2,[operation(opperiod={'delay':'19s'},opstatus={'status':1})])],False),
        ('override-expanded-name',None,[override('expanded',1,[dict(operationobject=0,operator=0,value='Value a',opperiod={'delay':'13s'}),dict(operationobject=1,operator=0,value='Alarm a',opseverity={'severity':5})])],False),
        ('override-unexpanded-name',None,[override('raw',1,[dict(operationobject=0,operator=0,value='Value {#ID}',opperiod={'delay':'23s'}),dict(operationobject=1,operator=0,value='Alarm {#ID}',opseverity={'severity':3})])],False),
        ('macro-dependent-chain',None,[],True),
        ('static-key-collision',None,[],False),
        ('static-key-dependent-collision',None,[],True),
        ('duplicate-dependent-rows',None,[],True),
        ('duplicate-rows',None,[],False),
        ('jsonpath-object-macro',{'evaltype':1,'conditions':[condition('{#MAPPED}',operator=12)]},[],False),
        ('direct-composite-name',{'evaltype':1,'conditions':[condition('{#MAPPED}',operator=12)]},[],False),
        ('jsonpath-composite-name',{'evaltype':1,'conditions':[condition('{#MAPPED}',operator=12)]},[],False),
        ('direct-composite-macro',{'evaltype':1,'conditions':[condition('{#MAPPED}',operator=12)]},[],False),
        ('jsonpath-scalar-macro',{'evaltype':1,'conditions':[condition('{#MAPPED}','^(true|17|text)$')]},[],False),
        ('unknown-or-short-circuit',formula('A or B'),[],False),
        ('unknown-and-short-circuit',formula('not A and B'),[],False),
    ]
    if version.startswith('7.4.'):
        definitions.append(('nested-filter-overrides',None,[],False))
    selected={s for s in os.environ.get('ZABBIX_COMPLEX_CASES','').split(',') if s}
    if selected-set(d[0] for d in definitions):raise RuntimeError('unknown complex case selection')
    for label,filter,overrides,dependent in definitions:
        if selected and label not in selected:continue
        hostname='complex.'+label
        nested=label=='nested-filter-overrides'
        case_rows=json.loads(json.dumps(rows))
        if label in ('duplicate-rows','duplicate-dependent-rows'):case_rows += [case_rows[0]]
        if label.startswith('jsonpath-') or label.startswith('direct-composite-'):
            case_rows=[{'{#ID}':str(i),'{#MAPPED}' if label.startswith('direct-composite-') else 'value':v} for i,v in enumerate([{'x':1},['x'],None,True,17,'text'])]
        if label=='unknown-or-short-circuit':case_rows=[{'{#ID}':'a','{#FLAG}':'yes'}]
        if label=='unknown-and-short-circuit':case_rows=[{'{#ID}':'a','{#FLAG}':'no'}]
        if nested:
            case_rows=[{'{#P}':'a','children':[{'{#ID}':'x','{#FLAG}':'yes'},{'{#ID}':'unknown','{#FLAG}':'no'},{'{#ID}':'z','{#MISSING}':'no','{#FLAG}':'no'}]},{'{#P}':'b','children':[{'{#ID}':'x','{#FLAG}':'yes'}]}]
            overrides=[override('skip-b',1,[dict(operationobject=4,operator=0,value='Children b',opdiscover={'discover':1})],1,{'evaltype':1,'conditions':[condition('{#P}','^b$')]})]
        macros=[{'macro':'{$SCALE}','value':'2'},{'macro':'{$SCALE:"a"}','value':'3'},{'macro':'{$SCALE:regex:"^[bc]$"}','value':'4'},{'macro':'{$LIMIT}','value':'10' if dependent else '1'}]
        host=api('host.create',{'host':hostname,'groups':[{'groupid':group}],'macros':macros})['hostids'][0]
        if label in ('static-key-collision','static-key-dependent-collision'):
            api('item.create',{'hostid':host,'name':'Existing a','key_':'value[a]','type':7,'value_type':3,'delay':'60s','history':'7d','trends':'30d'})
        rule=api('discoveryrule.create',{'hostid':host,'name':'Rows','key_':'discover','type':7,'delay':'60s','lifetime':'1h',**({'filter':filter} if filter else {}),**({'overrides':overrides} if overrides else {}),**({'lld_macro_paths':[{'lld_macro':'{#MAPPED}','path':'$.value'}]} if label.startswith('jsonpath-') else {})})['itemids'][0]
        prototype_rule=rule
        scope='{#P},{#ID}' if nested else '{#ID}'
        title='{#P}/{#ID}' if nested else '{#ID}'
        if nested:
            prototype_rule=api('discoveryruleprototype.create',{'hostid':host,'ruleid':rule,'name':'Children {#P}','key_':'children[{#P}]','type':23,'lifetime':'1h','filter':formula('not A or B'),'preprocessing':[{'type':12,'params':'$.children','error_handler':0,'error_handler_params':''}]})['itemids'][0]
        main=api('itemprototype.create',{'hostid':host,'ruleid':prototype_rule,'name':'Value {#MAPPED}' if label.endswith('composite-name') else 'Value '+title,'key_':'value['+scope+']','type':7,'value_type':3,'delay':'60s','history':'7d','trends':'30d','tags':[{'tag':'base','value':'{#ID}'}]})['itemids'][0]
        key='value['+scope+']'
        if dependent:
            main=api('itemprototype.create',{'hostid':host,'ruleid':rule,'name':'Scaled {#ID}','key_':'scaled[{#ID}]','type':18,'master_itemid':main,'value_type':3,'preprocessing':[{'type':1,'params':'{$SCALE:"{#ID}"}','error_handler':0,'error_handler_params':''}]})['itemids'][0]
            api('itemprototype.create',{'hostid':host,'ruleid':rule,'name':'Chained {#ID}','key_':'chained[{#ID}]','type':18,'master_itemid':main,'value_type':3,'preprocessing':[{'type':1,'params':'2','error_handler':0,'error_handler_params':''}]})
            key='chained[{#ID}]'
        parent=api('triggerprototype.create',{'description':'Alarm '+title,'event_name':'Alarm '+title+' {ITEM.VALUE}','expression':'last(/'+hostname+'/'+key+')>{$LIMIT}','priority':1})['triggerids'][0]
        if dependent:
            api('triggerprototype.create',{'description':'Child {#ID}','expression':'last(/'+hostname+'/'+key+')>0','dependencies':[{'triggerid':parent}]})
        file=label+'-export.json';(run/file).write_text(api('configuration.export',{'format':'json','options':{'hosts':[host]}}))
        docker('exec',name+'-server','zabbix_server','-R','config_cache_reload');time.sleep(1.2)
        def send(entries):
            return trapper({'request':'agent data','host':hostname,'version':version,'session':'abcdef0123456789abcdef0123456789','data':[dict(host=hostname,id=next(sequence),clock=int(time.time()),**e) for e in entries]})
        def cached():
            checks=trapper({'request':'active checks','host':hostname,'version':version})
            return isinstance(checks,list) and any(c.get('key')=='discover' for c in checks)
        wait(cached,60)
        discovery_started=time.monotonic()
        def discovered():
            send([{'itemid':rule,'key':'discover','value':json.dumps(case_rows)}])
            if label in ('not-missing','not-unknown-and-false'):
                return bool(api('discoveryrule.get',{'itemids':[rule],'output':['error']})[0]['error'])
            if label=='unknown-and-short-circuit':return time.monotonic()-discovery_started>3
            return bool(api('trigger.get',{'hostids':[host],'output':['triggerid']}))
        wait(discovered,60)
        items=api('item.get',{'hostids':[host],'output':['itemid','key_','type','status'],'selectTags':'extend'})
        docker('exec',name+'-server','zabbix_server','-R','config_cache_reload');time.sleep(1.1)
        steps=[]
        for value in (['2','0','1','2'] if dependent else ['2']):
            entries=[{'itemid':it['itemid'],'key':it['key_'],'value':value} for it in items if it['type']=='7' and it['status']=='0']
            before=int(time.time());send(entries)
            if entries:
                wait(lambda:(send(entries),all(int(i['lastclock'])>=before for i in api('item.get',{'itemids':[i['itemid'] for i in entries],'output':['lastclock']})))[1],30)
            def settled():
                if entries:send(entries)
                values={i['key_']:i for i in api('item.get',{'hostids':[host],'output':['key_','lastvalue','lastclock']})}
                alarms=api('trigger.get',{'hostids':[host],'output':['description','value']})
                for alarm in alarms:
                    if not alarm['description'].startswith('Alarm '):continue
                    ident=alarm['description'][6:]
                    if nested:ident=ident.replace('/',',')
                    item=values.get(('chained' if dependent else 'value')+'['+ident+']')
                    if item is None or int(item['lastclock'])<before:return False
                    expected=float(item['lastvalue'])>(10 if dependent else 1)
                    if (alarm['value']=='1')!=expected:return False
                return True
            wait(settled,40)
            time.sleep(1)
            current=api('item.get',{'hostids':[host],'output':['itemid','key_','name','status','delay','history','trends','lastvalue','lastclock','state','error'],'selectTags':'extend'})
            triggers=api('trigger.get',{'hostids':[host],'output':['triggerid','description','status','priority','value','state'],'selectTags':'extend','selectDependencies':['triggerid','description']})
            problems=api('problem.get',{'hostids':[host],'output':['objectid','name'],'selectTags':'extend'})
            rule_state=api('discoveryrule.get',{'itemids':[rule],'output':['error','state']})[0]
            steps.append({'value':value,'items':current,'triggers':triggers,'problems':problems,'rule':rule_state,'rules':api('discoveryrule.get',{'hostids':[host],'output':['key_','error','state']})})
        case={'name':label,'host':hostname,'config':file,'rows':case_rows,'steps':steps}
        cases.append(case);(run/'complex-combinations.json').write_text(json.dumps({'version':version,'cases':cases},indent=2))
        print('COMPLEX',version,label,len(items),'items',flush=True)
