"""Capture host-local overrides on prototypes inherited from a Zabbix template."""
import itertools
import json
import time

from zabbix_sequence_closure import snapshot_api


def capture_lld_prototype_policy(api, wait, docker, trapper, run, group, version, name, token):
    hostname, template = 'sequence.prototype-policy', 'Sequence Prototype Policy'
    tg = group if version.startswith('6.0.') else api('templategroup.create', {'name':name+' prototype policy'})['groupids'][0]
    tid = api('template.create', {'host':template,'groups':[{'groupid':tg}]})['templateids'][0]
    root = api('discoveryrule.create', {'hostid':tid,'name':'Discovery','key_':'discover','type':7,'delay':'1m'})['itemids'][0]
    for key in ('value','disabled','suppressed'):
        api('itemprototype.create', {'hostid':tid,'ruleid':root,'name':key,'key_':key+'[{#ROW}]','type':7,'value_type':3,'delay':'1m'})
    for label, limit in [('Alarm',0), ('Silent',10), ('Suppressed',20)]:
        api('triggerprototype.create', {'description':label+' {#ROW}','expression':f'last(/{template}/value[{{#ROW}}])>{limit}'})
    for prefix in ('prototype-disabled','prototype-hidden'):
        api('hostprototype.create', {'host':prefix+'-{#ROW}','ruleid':root,'groupLinks':[{'groupid':group}]})

    host = api('host.create', {'host':hostname,'groups':[{'groupid':group}],'templates':[{'templateid':tid}]})['hostids'][0]
    api('item.create', {'hostid':host,'name':'Guard','key_':'guard','type':7,'value_type':3,'delay':'1m'})
    guard = api('trigger.create', {'description':'Guard','expression':f'last(/{hostname}/guard)>0'})['triggerids'][0]
    rules = api('discoveryrule.get', {'hostids':[host],'output':['itemid','key_']})
    selector = {'discoveryids':[rules[0]['itemid']]}
    items = {r['key_']:r['itemid'] for r in api('itemprototype.get', dict(selector,output=['itemid','key_']))}
    triggers = {r['description']:r['triggerid'] for r in api('triggerprototype.get', dict(selector,output=['triggerid','description']))}
    children = {r['host']:r['hostid'] for r in api('hostprototype.get', dict(selector,output=['hostid','host']))}
    tags = [{'tag':'scope','value':'host-{#ROW}'}]
    api('itemprototype.update', {'itemid':items['value[{#ROW}]'],'delay':'13s','history':'1h','trends':'2d','tags':tags})
    api('itemprototype.update', {'itemid':items['disabled[{#ROW}]'],'status':1})
    api('itemprototype.update', {'itemid':items['suppressed[{#ROW}]'],'discover':1})
    api('triggerprototype.update', {'triggerid':triggers['Alarm {#ROW}'],'priority':4,'type':1,
                                   'event_name':'Host alarm {#ROW}','tags':tags,'dependencies':[{'triggerid':guard}]})
    api('triggerprototype.update', {'triggerid':triggers['Silent {#ROW}'],'status':1})
    api('triggerprototype.update', {'triggerid':triggers['Suppressed {#ROW}'],'discover':1})
    api('hostprototype.update', {'hostid':children['prototype-disabled-{#ROW}'],'status':1})
    api('hostprototype.update', {'hostid':children['prototype-hidden-{#ROW}'],'discover':1})
    snapshot = snapshot_api(docker, run, name, token, hostname, 'lld-prototype-policy-snapshot.json', None)
    packets, native_packets = [], []
    seq = itertools.count(1)

    def send(key, itemid, value):
        ns = next(seq)
        sample = {'host':hostname,'key':key,'value':value,'id':ns,'ns':ns,'clock':int(time.time())}
        native = dict(sample,itemid=itemid)
        response = trapper({'request':'agent data','host':hostname,'version':version,
                            'session':'0123456789abcdef0123456789abcdef','data':[native]})
        assert 'failed: 0;' in response.get('info', ''), (native,response)
        packets.append([sample])
        native_packets.append([native])

    def sync(keys):
        docker('exec', name+'-server', 'zabbix_server', '-R', 'config_cache_reload')
        def cached():
            checks = trapper({'request':'active checks','host':hostname,'version':version})
            return isinstance(checks,list) and {r['key'] for r in checks} == keys
        wait(cached, 40)

    def discovered():
        rows = api('item.get', {'hostids':[host],'output':['itemid','key_','type','status','delay','history','trends'],
                                'selectTags':['tag','value']})
        if {r['key_'] for r in rows} == {'value[a]','disabled[a]','guard'}:
            return rows

    sync({'discover','guard'})
    guard_id = api('item.get', {'hostids':[host],'filter':{'key_':'guard'},'output':['itemid']})[0]['itemid']
    send('guard', guard_id, '0')
    wait(lambda: api('history.get', {'itemids':[guard_id],'history':3,'output':['value']}), 35)
    send('discover', rules[0]['itemid'], json.dumps([{'{#ROW}':'a'}]))
    rows = wait(discovered, 40)
    by_key = {r['key_']:r['itemid'] for r in rows}
    sync({'discover','guard','value[a]'})
    send('value[a]', by_key['value[a]'], '0')
    wait(lambda: api('history.get', {'itemids':[by_key['value[a]']],'history':3,'output':['value']}), 35)
    time.sleep(6)

    def observed(count, problem_count, recovered):
        alarms = api('trigger.get', {'hostids':[host],'output':['triggerid','description','state','value','status','type','priority','event_name'],
                                     'selectTags':['tag','value'],'selectDependencies':['triggerid']})
        hosts = api('host.get', {'filter':{'host':['prototype-disabled-a','prototype-hidden-a']},
                                 'output':['hostid','host','status']})
        history = {r['itemid']:sorted(api('history.get', {'itemids':[r['itemid']],'history':3,'output':['clock','ns','value']}),
                                      key=lambda v:(int(v['clock']),int(v['ns']))) for r in rows}
        problems = api('problem.get', {'objectids':[r['triggerid'] for r in alarms],'recent':True,
                                       'output':['eventid','clock','ns','name','r_eventid','r_clock','r_ns']}) if alarms else []
        (run/'lld-prototype-policy-current.json').write_text(json.dumps([rows,alarms,hosts,history,problems],indent=2))
        states = {r['description']:r['value'] for r in alarms}
        if states != {'Alarm a':'0' if recovered else '1','Guard':'0','Silent a':'0'} or len(hosts)!=1 or hosts[0]['status']!='1':
            return None
        if len(history[by_key['value[a]']])!=count or len(problems)!=problem_count or any(bool(int(p['r_eventid']))!=recovered for p in problems):
            return None
        return alarms,hosts,history,problems

    send('value[a]', by_key['value[a]'], '5')
    wait(lambda:observed(2,1,False), 35)
    time.sleep(1)
    send('value[a]', by_key['value[a]'], '6')
    wait(lambda:observed(3,2,False), 35)
    time.sleep(1)
    send('value[a]', by_key['value[a]'], '0')
    alarms, hosts, history, problems = wait(lambda:observed(4,2,True), 35)
    stage = {'name':'host-overrides','config':snapshot,'host':hostname,'packets':packets,'native_packets':native_packets,
             'items':rows,'history':history,'problems':problems,'extra_triggers':alarms,
             'exact_items':True,'discovery_rules':rules,'discovered_hosts':hosts}
    print('LLD_PROTOTYPE_POLICY', version, 'passed', flush=True)
    return {'name':'lld-prototype-policy','stages':[stage]}
