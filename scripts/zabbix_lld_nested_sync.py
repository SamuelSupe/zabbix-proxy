"""Capture nested discovery definitions and runtime identity across native API syncs."""
import itertools
import json
import time

from zabbix_sequence_closure import snapshot_api


def capture_nested_sync(api, wait, docker, trapper, run, group, version, name, token):
    hostname, template = 'sequence.nested-sync', 'Sequence Nested'
    template_group = api('templategroup.create', {'name': name+' nested'})['groupids'][0]
    tid = api('template.create', {'host':template,'groups':[{'groupid':template_group}]})['templateids'][0]
    child_template = api('template.create', {'host':'Nested child only','groups':[{'groupid':template_group}]})['templateids'][0]
    api('item.create', {'hostid':child_template,'name':'Child ping','key_':'child.ping','type':7,'value_type':3,'delay':'1m'})
    root = api('discoveryrule.create', {'hostid':tid,'name':'Databases','key_':'nested.root','type':7,'delay':'1m'})['itemids'][0]

    def nested(owner, parent, key, path, **settings):
        return api('discoveryruleprototype.create', {'hostid':owner,'ruleid':parent,'key_':key,'name':key,'type':23,
                   'preprocessing':[{'type':12,'params':path,'error_handler':0,'error_handler_params':''}], **settings})['itemids'][0]

    def leaf(owner, parent, key, **settings):
        return api('itemprototype.create', {'hostid':owner,'ruleid':parent,'key_':key,'name':key,
                   'type':7,'value_type':3,'delay':'1m', **settings})['itemids'][0]

    first = nested(tid, root, 'nested.tables[{#DB}]', '$.tables')
    deep = nested(tid, first, 'nested.rows[{#DB},{#TABLE}]', '$.rows')
    pattern = '[{#DB},{#TABLE},{#ROW}]'
    leaf(tid, deep, 'nested.value'+pattern)
    api('triggerprototype.create', {'description':'Nested alarm {#DB}/{#TABLE}/{#ROW}', 'expression':'last(/'+template+'/nested.value'+pattern+')>0'})
    host = api('host.create', {'host':hostname,'groups':[{'groupid':group}],'templates':[{'templateid':tid}]})['hostids'][0]
    native = {r['templateid']:r['itemid'] for r in api('discoveryruleprototype.get', {'hostids':[host],'filter':{'flags':3},'output':['itemid','templateid']})}
    api('discoveryruleprototype.update', {'itemid':native[first],'lifetime_type':0,'lifetime':'1h',
        'filter':{'evaltype':1,'conditions':[{'macro':'{#TABLE}','operator':8,'value':'^keep$'}]}})
    extra_item = leaf(host, native[deep], 'nested.extra'+pattern,
                     preprocessing=[{'type':1,'params':'2','error_handler':0,'error_handler_params':''}])
    api('triggerprototype.create', {'description':'Local nested alarm {#ROW}', 'expression':'last(/'+hostname+'/nested.extra'+pattern+')>999'})
    local = nested(host, native[first], 'nested.local[{#DB},{#TABLE}]', '$.rows', overrides=[{
        'name':'Child template','step':1,'filter':{'evaltype':1,'conditions':[{'macro':'{#ROW}','operator':8,'value':'^a$'}]},
        'operations':[{'operationobject':3,'operator':2,'value':'nested-host-','optemplate':[{'templateid':child_template}]}],
    }])
    leaf(host, local, 'nested.local.value'+pattern)
    api('hostprototype.create', {'host':'nested-host-{#ROW}','ruleid':local,'groupLinks':[{'groupid':group}]})
    (run/'lld-nested-native-export.json').write_text(api('configuration.export', {'format':'json','options':{'hosts':[host],'templates':[tid]}}))
    (run/'lld-nested-native-prototypes.json').write_text(json.dumps(api('discoveryruleprototype.get', {
        'hostids':[host],'output':['itemid','key_','flags','templateid'],'selectOverrides':'extend',
    }), indent=2))

    seq = itertools.count(1)
    stages, baseline = [], None
    suffix = '[db,keep,a]'
    value_key, extra_key, local_key = ('nested.'+key+suffix for key in ('value','extra','local.value'))
    host_name = 'nested-host-a'

    def discover_rows(filtered):
        return [{'{#DB}':'db','tables':[{'{#TABLE}':table,'rows':[{'{#ROW}':'a'}]} for table in (['keep','skip'] if filtered else ['keep'])]}]

    def stage(label, *, discover=False, value=None, extras=False, restart=False, reset=False, cleared=False, filtered=False):
        nonlocal baseline
        baseline = snapshot_api(docker, run, name, token, hostname, 'lld-nested-'+label+'-snapshot.json', baseline)
        packets, native_packets = [], []
        expected = set() if cleared else {value_key,extra_key,local_key} if extras else {value_key}
        rule_keys = set() if cleared else {'nested.root','nested.tables[db]','nested.rows[db,keep]'}
        if extras:
            rule_keys.add('nested.local[db,keep]')

        def rules():
            return api('discoveryrule.get', {'hostids':[host],'output':['itemid','key_']})

        def items():
            return api('item.get', {'hostids':[host],'output':['itemid','key_','type','status']})

        def sync(keys):
            docker('exec', name+'-server', 'zabbix_server', '-R', 'config_cache_reload')
            time.sleep(1.1)
            def cached():
                checks = trapper({'request':'active checks','host':hostname,'version':version})
                return isinstance(checks,list) and {r['key'] for r in checks} == keys
            wait(cached, 55)

        def send(key, item_id, raw):
            identity = next(seq)
            sample = {'host':hostname,'key':key,'value':str(raw),'clock':int(time.time()),'ns':identity,'id':identity}
            native_sample = dict(sample, itemid=item_id)
            ack = trapper({'request':'agent data','host':hostname,'version':version,
                           'session':'0123456789abcdef0123456789abcdef','data':[native_sample]})
            assert 'failed: 0;' in ack.get('info',''), (native_sample,ack)
            packets.append([sample])
            native_packets.append([native_sample])

        next_sample = 0
        if discover:
            root_item = next(r for r in rules() if r['key_']=='nested.root')
            sync({'nested.root'} | {r['key_'] for r in items()})
            discovery_value = json.dumps(discover_rows(filtered))

        def ready():
            nonlocal next_sample
            found, found_rules = items(), rules()
            (run/'lld-nested-current.json').write_text(json.dumps([label, found, found_rules], indent=2))
            if {r['key_'] for r in found} == expected and {r['key_'] for r in found_rules} == rule_keys:
                return found, found_rules
            if discover and time.monotonic() >= next_sample:
                # The native cache needs to see newly created child rules before
                # a subsequent sample can populate all levels of the tree.
                send('nested.root', root_item['itemid'], discovery_value)
                next_sample = time.monotonic()+2

        found, found_rules = wait(ready, 50)
        ids = {r['key_']:r['itemid'] for r in found}
        if value is not None:
            sync(expected | {'nested.root'})
            if discover:
                send(value_key, ids[value_key], 0)
                time.sleep(5)
            if extras:
                send(extra_key, ids[extra_key], value)
                send(local_key, ids[local_key], value)
            send(value_key, ids[value_key], value)

        def observed():
            triggers = api('trigger.get', {'hostids':[host],'output':['triggerid','value','state','status','description']})
            children = api('host.get', {'filter':{'host':[host_name]},'output':['hostid','host']})
            histories = {row['itemid']:sorted(api('history.get', {'itemids':[row['itemid']],'history':3,'output':['clock','ns','value']}),
                                             key=lambda x:(int(x['clock']),int(x['ns']))) for row in found}
            problems = api('problem.get', {'objectids':[r['triggerid'] for r in triggers],'recent':True,
                                           'output':['eventid','clock','ns','name','r_eventid','r_clock','r_ns']}) if triggers else []
            (run/'lld-nested-current.json').write_text(json.dumps([label, found, found_rules, triggers, children, histories, problems], indent=2))
            if len(triggers) != (0 if cleared else 2 if extras else 1) or len(children) != int(extras):
                return None
            if extras:
                child_items = api('item.get', {'hostids':[children[0]['hostid']],'output':['key_']})
                if {r['key_'] for r in child_items} != {'child.ping'}:
                    return None
                children[0]['item_keys'] = ['child.ping']
            if value is not None:
                alarm = next(r for r in triggers if r['description'].startswith('Nested alarm'))
                if alarm['value'] != str(int(value>0)):
                    return None
                for key in expected:
                    history = histories[ids[key]]
                    if not history or history[-1]['value'] != str(value*(2 if key==extra_key else 1)):
                        return None
                if not problems or bool(int(problems[-1]['r_eventid'])) == bool(value):
                    return None
            return triggers, children, histories, problems

        triggers, children, histories, problems = wait(observed, 45)
        stages.append({'name':label,'config':baseline,'host':hostname,'packets':packets,'native_packets':native_packets,
                       'items':found,'history':histories,'problems':problems,'extra_triggers':triggers,'restart':restart,
                       'reset_problems':reset,'exact_items':True,'discovery_rules':found_rules,'discovered_hosts':children})
        (run/'lld-nested-progress.json').write_text(json.dumps(stages,indent=2))
        print('LLD_NESTED', version, label, flush=True)

    stage('linked', discover=True, value=5, extras=True, filtered=True)
    api('host.update', {'hostid':host,'templates':[]})
    stage('unlink-keep', value=0, extras=True, restart=True)
    api('host.update', {'hostid':host,'templates':[{'templateid':tid}]})
    stage('relink', value=6, extras=True)
    api('itemprototype.delete', [extra_item])
    api('discoveryruleprototype.delete', [local])
    stage('remove-local-branch')
    api('host.update', {'hostid':host,'templates_clear':[{'templateid':tid}]})
    stage('unlink-clear', cleared=True, reset=True)
    api('host.update', {'hostid':host,'templates':[{'templateid':tid}]})
    stage('recreate', discover=True, value=7)
    api('host.update', {'hostid':host,'templates_clear':[{'templateid':tid}]})
    api('host.update', {'hostid':host,'templates':[{'templateid':tid}]})
    stage('recreate-between-syncs', discover=True, value=8, reset=True)
    return {'name':'lld-nested-sync','stages':stages}
