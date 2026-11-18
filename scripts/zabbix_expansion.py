"""Native oracles for interface recovery, macro ties, JS reuse and nested LLD."""
import json,time,threading,pathlib,tempfile

def capture(api,wait,docker,trapper,launch_snmp,run,group,version,name,containers,token):
    template_group=group if version.startswith("6.0.") else api("templategroup.create",{"name":name+"-templates"})["groupids"][0]
    templates=[]
    for label,value in [('low','11'),('high','22')]:
        ident=api('template.create',{'host':'macro.'+label,'groups':[{'groupid':template_group}],'macros':[{'macro':'{$CHOICE}','value':value}]})['templateids'][0]
        templates.append({'name':'macro.'+label,'id':ident,'value':value})
    host=api('host.create',{'host':'macro.native','groups':[{'groupid':group}],'templates':[{'templateid':t['id']} for t in reversed(templates)]})['hostids'][0]
    item=api('item.create',{'hostid':host,'key_':'choice','name':'choice','type':15,'value_type':3,'delay':'1s','params':'{$CHOICE}'})['itemids'][0]
    expected=min(templates,key=lambda t:int(t['id']))['value']
    wait(lambda:api('item.get',{'itemids':[item],'output':['lastvalue','state']})[0]['lastvalue']==expected)
    macro={'templates':templates,'value':expected}
    # Exercise the gateway API reader against the live official API, including
    # host TLS flags and source template IDs absent from configuration.export.
    with tempfile.NamedTemporaryFile(mode='w',dir=run,prefix='.native-api-') as secret:
        secret.write(token)
        secret.flush()
        cfg={'host_objects':{'enabled':False},'dataway':{'url':'http://127.0.0.1:9'},'zabbix_api':{'url':'http://web:8080/api_jsonrpc.php','token_file':'/evidence/'+pathlib.Path(secret.name).name,'hosts':['macro.native']},'hosts':[{'host':'macro.native','allowed_ips':['127.0.0.1']}]}
        (run/'api-proxy.json').write_text(json.dumps(cfg))
        root=pathlib.Path(__file__).resolve().parents[1]
        report=docker('run','--rm','--network',name,'-v',str(root)+':/src','-v',str(run)+':/evidence','-v',str(pathlib.Path.home()/'go/pkg/mod')+':/go/pkg/mod','-v','zabbix-proxy-go-build:/root/.cache/go-build','zabbix-proxy-dev','go','run','./cmd/zabbix-proxy','compatibility-report','-config','/evidence/api-proxy.json')
    decoded=json.loads(report);assert decoded['status']=='ready' and decoded['graph_validation']=='passed',decoded
    (run/'api-report.json').write_text(json.dumps(decoded,indent=2))
    launch_snmp();peer=name+'-snmp'
    address=json.loads(docker('inspect',peer))[0]['NetworkSettings']['Networks'][name]['IPAddress']
    docker('stop',peer)
    host=api('host.create',{'host':'snmp.native','groups':[{'groupid':group}],'interfaces':[{'type':2,'main':1,'useip':1,'ip':address,'dns':'','port':'161','details':{'version':2,'community':'semantic-public','bulk':0}}]})['hostids'][0]
    iface=api('hostinterface.get',{'hostids':[host],'output':['interfaceid']})[0]['interfaceid']
    api('item.create',{'hostid':host,'name':'uptime','key_':'uptime','type':20,'interfaceid':iface,'snmp_oid':'1.3.6.1.2.1.1.3.0','value_type':3,'delay':'1s'})
    available=api('item.create',{'hostid':host,'name':'available','key_':'zabbix[host,snmp,available]','type':5,'value_type':3,'delay':'1s'})['itemids'][0]
    trace=[];stop=threading.Event();errors=[]
    def status(value):return api('hostinterface.get',{'interfaceids':[iface],'output':['available']})[0]['available']==str(value)
    def watch():
        try:
            while not stop.is_set():
                raw=docker('exec',name+'-db','psql','-U','zabbix','-d','zabbix','-At','-c','select available,errors_from,disable_until from interface where interfaceid='+iface).strip()
                if raw:
                    a,b,c=map(int,raw.split('|'));row={'available':{0:2,1:1,2:0}[a],'errors_from':b,'disable_until':c}
                    if not trace or any(trace[-1][k]!=v for k,v in row.items()):trace.append(dict(row,seen=int(time.time())))
                stop.wait(.15)
        except Exception as error:errors.append(str(error))
    thread=threading.Thread(target=watch,daemon=True);thread.start()
    try:
        wait(lambda:status(2),40);docker('start',peer);wait(lambda:status(1),25)
        docker('stop',peer);wait(lambda:status(2),40);docker('start',peer);wait(lambda:status(1),25)
        wait(lambda:api('item.get',{'itemids':[available],'output':['lastvalue']})[0]['lastvalue']=='1',20)
    finally:stop.set();thread.join(10)
    assert not errors,errors
    snmp={'trace':trace,'policy':{'unreachable_period':'4s','unreachable_delay':'1s','unavailable_delay':'2s'}}
    host=api('host.create',{'host':'javascript.native','groups':[{'groupid':group}]})['hostids'][0]
    code="if(typeof expansion_counter==='undefined')expansion_counter=0;expansion_counter++;if(value.charAt(0)==='!')throw 'failure-'+value;return expansion_counter;"
    item=api('item.create',{'hostid':host,'name':'counter','key_':'counter','type':2,'value_type':3,'preprocessing':[{'type':21,'params':code,'error_handler':0,'error_handler_params':''}]})['itemids'][0]
    steps=[]
    for seq,value in enumerate(['ok','ok','!1','ok','!2','!3','!4','ok','!5','!6','!7','!8','ok']):
        clock=int(time.time())
        def push():
            response=api('history.push',[{'itemid':item,'value':value,'clock':clock,'ns':seq+1}])
            return response if 'failed: 0;' in response.get('info','') or response.get('data') and not any('error' in row for row in response['data']) else None
        wait(push,25)
        def result():
            row=api('item.get',{'itemids':[item],'output':['state','error','lastvalue','lastclock']})[0]
            (run/'javascript-progress.json').write_text(json.dumps({'seq':seq,'steps':steps,'row':row},indent=2))
            if value.startswith('!'):return row if row['state']=='1' and 'failure-'+value in row['error'] else None
            return row if row['state']=='0' and int(row['lastclock'])>=clock else None
        # Distinct successful expected values prevent seeing the previous sample
        # when two pushes occur in the same native history second.
        if value=='ok':
            previous=steps[-1].get('result') if steps else None
            row=wait(lambda:(r if (r:=result()) and (previous is None or r['lastvalue']!=previous) else None),25)
        else:row=wait(result,25)
        steps.append({'input':value,'error':value.startswith('!'),'result':None if value.startswith('!') else row['lastvalue']})
    nested=None
    if version.startswith('7.4.'):
        host=api('host.create',{'host':'nested.native','groups':[{'groupid':group}]})['hostids'][0]
        rule=api('discoveryrule.create',{'hostid':host,'name':'databases','key_':'databases','type':7,'delay':'60s','lifetime_type':2,'enabled_lifetime_type':2,'lld_macro_paths':[{'lld_macro':'{#DB}','path':'$.database'}]})['itemids'][0]
        child=api('discoveryruleprototype.create',{'hostid':host,'ruleid':rule,'name':'tables {#DB}','key_':'tables[{#DB}]','type':23,'lifetime_type':2,'enabled_lifetime_type':2,'preprocessing':[{'type':12,'params':'$.tables','error_handler':0,'error_handler_params':''}],'lld_macro_paths':[{'lld_macro':'{#TABLE}','path':'$.name'}]})['itemids'][0]
        api('itemprototype.create',{'hostid':host,'ruleid':child,'name':'table {#DB}/{#TABLE}','key_':'table[{#DB},{#TABLE}]','type':7,'delay':'60s','value_type':3})
        export=api('configuration.export',{'format':'json','options':{'hosts':[host]}});(run/'nested-export.json').write_text(export)
        samples=[{'database':'one','tables':[{'name':'a'},{'name':'b'}]},{'database':'two','tables':[{'name':'c'}]}]
        serial=__import__('itertools').count(1)
        def feed(data):return trapper({'request':'agent data','host':'nested.native','session':'abcdef0123456789abcdef0123456789','version':version,'data':[{'host':'nested.native','itemid':rule,'id':next(serial),'key':'databases','value':json.dumps(data),'clock':int(time.time())}]})
        wait(lambda:'processed: 1;' in feed(samples).get('info',''),25)
        expected={'table[one,a]','table[one,b]','table[two,c]'}
        def discovered():
            rows=api('item.get',{'hostids':[host],'output':['key_','state','error'],'filter':{'flags':4}})
            (run/'nested-progress.json').write_text(json.dumps({'items':rows,'rules':api('discoveryrule.get',{'hostids':[host],'output':['key_','state','error']})},indent=2))
            return {row['key_'] for row in rows}
        def ready():
            if expected<=discovered():return True
            feed(samples)
            return False
        wait(ready,40)
        nested={'samples':samples,'keys':sorted(expected),'passed':True}
        wait(lambda:'processed: 1;' in feed([]).get('info',''),25)
        wait(lambda:not discovered(),30);nested['deletion_cascade']=True
    result={'passed':True,'version':version,'macro':macro,'snmp':snmp,'javascript':{'code':code,'steps':steps},'nested':nested}
    (run/'expansion.json').write_text(json.dumps(result,indent=2));print('EXPANSION',version,'passed',flush=True)
