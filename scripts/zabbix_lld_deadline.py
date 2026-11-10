"""Capture native lost-resource deadlines without waiting for long retention periods."""
import itertools
import json
import time

from zabbix_sequence_closure import snapshot_api


def capture_lld_deadline(api, wait, docker, trapper, run, group, version, name, token):
    hostname = 'sequence.lld-deadline'
    modern = not version.startswith('6.0.')
    host = api('host.create', {'host':hostname,'groups':[{'groupid':group}]})['hostids'][0]
    lifetime = {'lifetime':'2h'}
    if modern:
        lifetime.update(lifetime_type=0, enabled_lifetime_type=0, enabled_lifetime='1h')
    rule = api('discoveryrule.create', {'hostid':host,'name':'Discover','key_':'discover','type':7,
        'delay':'1m',**lifetime})['itemids'][0]
    api('itemprototype.create', {'hostid':host,'ruleid':rule,'name':'Value {#ID}','key_':'value[{#ID}]',
        'type':7,'value_type':3,'delay':'1m'})
    api('triggerprototype.create', {'description':'Alarm {#ID}', 'expression':f'last(/{hostname}/value[{{#ID}}])>0'})
    api('hostprototype.create', {'host':'deadline-child-{#ID}','ruleid':rule,'groupLinks':[{'groupid':group}]})
    snapshot = snapshot_api(docker, run, name, token, hostname, 'lld-deadline-snapshot.json', None)
    sequence = itertools.count(1)

    docker('exec', name+'-server', 'zabbix_server', '-R', 'config_cache_reload')
    def cached():
        checks = trapper({'request':'active checks','host':hostname,'version':version})
        return isinstance(checks,list) and any(r['key']=='discover' for r in checks)
    wait(cached,45)

    def observed():
        items = api('item.get', {'hostids':[host],'output':['itemid','key_','status','type']})
        triggers = api('trigger.get', {'hostids':[host],'output':['triggerid','description','status','value','state']})
        hosts = api('host.get', {'filter':{'host':['deadline-child-a','deadline-child-b']},'output':['hostid','host','status']})
        if all(len(values)==2 for values in (items,triggers,hosts)):
            return items,triggers,hosts

    def clocks(objects):
        result = {}
        for table, key, label, values in zip(('item_discovery','trigger_discovery','host_discovery'),
            ('itemid','triggerid','hostid'),('key_','description','host'),objects):
            for row in values:
                columns = 'lastcheck,ts_delete,ts_disable' if modern else 'lastcheck,ts_delete,0'
                raw = docker('exec',name+'-db','psql','-U','zabbix','-d','zabbix','-At','-c',
                    f'SELECT {columns} FROM {table} WHERE {key}={int(row[key])}')
                result[row[label]] = list(map(int,raw.split('|')))
        return result

    def stage(label, rows):
        serial = next(sequence)
        sample = {'host':hostname,'key':'discover','value':json.dumps([{'{#ID}':x} for x in rows]),
                  'id':serial,'ns':serial,'clock':int(time.time())-3600}
        native = dict(sample,itemid=rule)
        response = trapper({'request':'agent data','host':hostname,'version':version,
            'session':'0123456789abcdef0123456789abcdef','data':[native]})
        assert 'failed: 0;' in response.get('info',''), response
        items,triggers,hosts = wait(observed,45)
        result = {'name':label,'config':snapshot,'host':hostname,'packets':[[sample]],'native_packets':[[native]],
                  'items':items,'extra_triggers':triggers,'discovered_hosts':hosts,
                  'discovery_rules':[{'itemid':rule,'key_':'discover'}],'exact_items':True}
        return result,(items,triggers,hosts)

    started = int(time.time())
    found, objects = stage('found','ab')
    found_clocks = clocks(objects)
    assert all(stamp>=started-1 and not delete and not disable for stamp,delete,disable in found_clocks.values()),found_clocks
    found['record_lld_check'] = True
    time.sleep(3.1)
    lost, _ = stage('lost','b')
    def deadlines():
        result = clocks(objects)
        if all(result[key][1]>0 for key in ('value[a]','Alarm a','deadline-child-a')) and all(
            result[key][0]>found_clocks[key][0] for key in ('value[b]','Alarm b','deadline-child-b')
        ):
            return result
    lost_clocks = wait(deadlines,45)
    for label, (last, delete, disable) in lost_clocks.items():
        first = found_clocks[label][0]
        if label.endswith(('[a]',' a','-a')):
            assert (last,delete,disable)==(first,first+7200,first+3600 if modern else 0),(label,first,last,delete,disable)
        else:
            assert last>first and not delete and not disable,(label,last,delete,disable)
    lost['lld_deadline'] = {'delete_after':lost_clocks['value[a]'][1]-found_clocks['value[a]'][0],
                            'disable_after':lost_clocks['value[a]'][2]-found_clocks['value[a]'][0] if modern else -1}
    (run/'lld-deadline-native.json').write_text(json.dumps({'found':found_clocks,'lost':lost_clocks},indent=2))
    print('LLD_DEADLINE',version,'passed',flush=True)
    return {'name':'lld-deadline','stages':[found,lost]}


def capture_lld_reclamation(api, wait, docker, trapper, run, group, version, name, token):
    hostname = 'sequence.lld-reclamation'
    modern = not version.startswith('6.0.')
    host = api('host.create', {'host':hostname,'groups':[{'groupid':group}]})['hostids'][0]
    lifetime = {'lifetime':'2h'}
    if modern:
        lifetime.update(lifetime_type=0, enabled_lifetime_type=0, enabled_lifetime='1h')
    rule = api('discoveryrule.create', {'hostid':host,'name':'Discover','key_':'discover','type':7,
        'delay':'1m',**lifetime})['itemids'][0]
    other = api('discoveryrule.create', {'hostid':host,'name':'Other','key_':'other','type':7,'delay':'1m'})['itemids'][0]
    api('itemprototype.create', {'hostid':host,'ruleid':rule,'name':'Value {#ID}','key_':'value[{#ID}]',
        'type':7,'value_type':3,'delay':'1m'})
    api('itemprototype.create', {'hostid':host,'ruleid':other,'name':'Other {#ID}','key_':'other.value[{#ID}]',
        'type':7,'value_type':3,'delay':'1m'})
    api('triggerprototype.create', {'description':'Alarm {#ID}', 'expression':f'last(/{hostname}/value[{{#ID}}])>0'})
    api('hostprototype.create', {'host':'reclaim-child-{#ID}','ruleid':rule,'groupLinks':[{'groupid':group}]})
    snapshot = snapshot_api(docker, run, name, token, hostname, 'lld-reclamation-snapshot.json', None)
    server = name+'-server'
    docker('exec',server,'zabbix_server','-R','config_cache_reload')
    def cached():
        checks = trapper({'request':'active checks','host':hostname,'version':version})
        return isinstance(checks,list) and {'discover','other'} <= {r['key'] for r in checks}
    wait(cached,45)

    stages, evidence = [], {}
    sequence = itertools.count(1)
    cap = 2145916800
    first_delay = 3600 if modern else 7200
    labels_a = ('value[a]','Alarm a','reclaim-child-a')
    labels_b = ('value[b]','Alarm b','reclaim-child-b')

    def observed():
        return (
            api('item.get', {'hostids':[host],'output':['itemid','key_','status','type']}),
            api('trigger.get', {'hostids':[host],'output':['triggerid','description','status','value','state']}),
            api('host.get', {'filter':{'host':['reclaim-child-a','reclaim-child-b']},'output':['hostid','host','status']}),
        )

    def clocks(objects):
        columns = 'lastcheck,ts_delete,ts_disable' if modern else 'lastcheck,ts_delete,0'
        query = []
        for table, key, label, values in zip(('item_discovery','trigger_discovery','host_discovery'),
            ('itemid','triggerid','hostid'),('key_','description','host'),objects):
            for row in values:
                query.append(f"SELECT '{row[label]}',{columns} FROM {table} WHERE {key}={int(row[key])}")
        raw = docker('exec',name+'-db','psql','-U','zabbix','-d','zabbix','-At','-c',' UNION ALL '.join(query))
        return {label: list(map(int,values)) for label,*values in (line.split('|') for line in raw.splitlines())}

    def stage(label, clock, expected, rows=None, *, key='discover', invalid=False, prune=False, delete_at=None):
        marker = run/'lld-clock'/'next'
        marker.write_text(str(clock))
        marker.replace(run/'lld-clock'/'clock')
        packets, native_packets = [], []
        if prune:
            before = docker('logs',server).count('housekeeper [deleted')
            docker('exec',server,'zabbix_server','-R','housekeeper_execute')
            wait(lambda:docker('logs',server).count('housekeeper [deleted')>before,30)
        if rows is not None:
            serial = next(sequence)
            value = 'invalid JSON' if invalid else json.dumps([{'{#ID}':x} for x in rows])
            sample = {'host':hostname,'key':key,'value':value,'id':serial,'ns':serial,'clock':int(time.time())-3600}
            native = dict(sample,itemid=rule if key=='discover' else other)
            response = trapper({'request':'agent data','host':hostname,'version':version,
                'session':'0123456789abcdef0123456789abcdef','data':[native]})
            assert 'failed: 0;' in response.get('info',''),response
            packets, native_packets = [[sample]], [[native]]
        if invalid:
            wait(lambda:api('discoveryrule.get',{'itemids':[rule],'output':['state']})[0]['state']=='1',30)

        def ready():
            objects = observed()
            statuses = {row[name]:row['status'] for name,group in zip(('key_','description','host'),objects) for row in group}
            if any(statuses.get(label)!=expected for label in labels_a):
                return
            if key=='other' and statuses.get('other.value[x]')!='0':
                return
            stamps = clocks(objects)
            if rows is not None and not invalid and key=='discover' and any(stamps.get(label,[0])[0]!=clock for label in labels_b):
                return
            if delete_at is not None and any(stamps[label][1]!=delete_at for label in labels_a):
                return
            return objects,stamps

        (items,triggers,hosts),stamps = wait(ready,30)
        stages.append({'name':label,'config':snapshot,'host':hostname,'packets':packets,'native_packets':native_packets,
            'items':items,'extra_triggers':triggers,'discovered_hosts':hosts,'discovery_rules':[
                {'itemid':rule,'key_':'discover'},{'itemid':other,'key_':'other'}],
            'exact_items':True,'lld_checked_at':clock,'prune':prune})
        evidence[label] = {'checked_at':clock,'clocks':stamps,'item_ids':{row['key_']:row['itemid'] for row in items}}
        print('LLD_RECLAMATION',version,label,flush=True)
        return stamps

    base = int(time.time())-3*7200
    stage('found',base,'0','ab')
    stage('first-miss',base+1,'0','b')
    late = base+7201
    stage('housekeeping',late,'0',prune=True)
    stage('invalid-own-rule',late,'0','',invalid=True)
    stage('unrelated-rule',late,'0','x',key='other')
    stage('late-rediscovery',late,'0','ab')
    assert evidence['found']['item_ids']['value[a]']==evidence['late-rediscovery']['item_ids']['value[a]']
    stage('exact-first-deadline',late+first_delay,'0','b')
    stage('after-first-deadline',late+first_delay+1,'1' if modern else None,'b')
    stage('exact-delete-deadline',late+7200,'1' if modern else None,'b')
    stage('after-delete-deadline',late+7201,None,'b')
    stage('found-near-2038',cap-300,'0','ab')
    capped = stage('at-2038-cap',cap,'0','b')
    for label in labels_a:
        assert capped[label]==[cap-300,cap,cap if modern else 0],(label,capped[label])
    stage('after-2038-cap',cap+1,None,'b')
    api('discoveryrule.update', {'itemid':rule,**({'lifetime_type':2} if modern else {'lifetime':'0'})})
    snapshot = snapshot_api(docker,run,name,token,hostname,'lld-reclamation-zero-snapshot.json',snapshot)
    docker('exec',server,'zabbix_server','-R','config_cache_reload')
    time.sleep(1.1)
    zero = late+10000
    stage('zero-found',zero,'0','ab')
    stage('zero-same-second',zero,None if modern else '0','b',delete_at=None if modern else zero)
    stage('zero-next-second',zero+1,None,'b')
    (run/'lld-reclamation-native.json').write_text(json.dumps(evidence,indent=2))
    return {'name':'lld-reclamation','stages':stages}
