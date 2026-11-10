"""Compare live discovery and history across template unlink, relink and clear."""
import itertools
import json
import time

from zabbix_sequence_closure import snapshot_api


def capture_lld_unlink(api, wait, docker, trapper, run, group, version, name, token):
    template = 'Sequence LLD identity'
    hostname = 'sequence.lld-unlink'
    template_group = group if version.startswith('6.0.') else api('templategroup.create', {'name': name+' LLD identity'})['groupids'][0]
    tid = api('template.create', {'host':template, 'groups':[{'groupid':template_group}]})['templateids'][0]
    child_template = api('template.create', {'host':'LLD child only', 'groups':[{'groupid':template_group}]})['templateids'][0]
    api('item.create', {'hostid':child_template, 'name':'Child ping', 'key_':'child.ping', 'type':7, 'value_type':3, 'delay':'60s'})
    rule = api('discoveryrule.create', {'hostid':tid, 'name':'Discover', 'key_':'discover', 'type':7, 'delay':'60s', 'lifetime':'1h'})['itemids'][0]
    item = api('itemprototype.create', {'hostid':tid, 'ruleid':rule, 'name':'Value {#ID}', 'key_':'value[{#ID}]',
                                       'type':7, 'value_type':3, 'delay':'60s'})['itemids'][0]
    api('triggerprototype.create', {'description':'Alarm {#ID}', 'expression':'last(/'+template+'/value[{#ID}])>0', 'manual_close':1})
    api('hostprototype.create', {'host':'template-child-{#ID}', 'ruleid':rule, 'groupLinks':[{'groupid':group}]})
    host = api('host.create', {'host':hostname, 'groups':[{'groupid':group}], 'templates':[{'templateid':tid}]})['hostids'][0]
    host_rule = api('discoveryrule.get', {'hostids':[host], 'output':['itemid']})[0]['itemid']
    api('itemprototype.create', {'hostid':host, 'ruleid':host_rule, 'name':'Local {#ID}', 'key_':'local[{#ID}]',
                                 'type':7, 'value_type':3, 'delay':'60s',
                                 'preprocessing':[{'type':1, 'params':'2', 'error_handler':0, 'error_handler_params':''}]})
    api('triggerprototype.create', {'description':'Local alarm {#ID}', 'expression':'last(/'+hostname+'/local[{#ID}])>100'})
    api('hostprototype.create', {'host':'local-child-{#ID}', 'ruleid':host_rule, 'groupLinks':[{'groupid':group}],
                                 'templates':[{'templateid':child_template}]})
    (run/'lld-unlink-native-export.json').write_text(api('configuration.export', {'format':'json', 'options':{'hosts':[host], 'templates':[tid]}}))

    stages, baseline = [], None
    seq = itertools.count(1)

    def send(key, native_id, value):
        identity = next(seq)
        sample = {'host':hostname, 'key':key, 'value':value, 'clock':int(time.time()), 'ns':identity, 'id':identity}
        native = dict(sample, itemid=native_id)
        ack = trapper({'request':'agent data', 'host':hostname, 'version':version,
                       'session':'0123456789abcdef0123456789abcdef', 'data':[native]})
        assert 'failed: 0;' in ack.get('info', ''), (native, ack)
        return sample, native

    def stage(label, key, *, discover=False, value=None, restart=False, reset=False, local=True):
        nonlocal baseline
        expected = {key, 'local[a]'} if key and local else {key} if key else set()
        rules = api('discoveryrule.get', {'hostids':[host], 'output':['itemid','key_']})
        baseline = snapshot_api(docker, run, name, token, hostname, 'lld-unlink-'+label+'-snapshot.json', baseline)
        packets, native_packets = [], []

        def sync(keys):
            docker('exec', name+'-server', 'zabbix_server', '-R', 'config_cache_reload')
            time.sleep(1.1)
            def cached():
                checks = trapper({'request':'active checks', 'host':hostname, 'version':version})
                return isinstance(checks,list) and {row['key'] for row in checks}==keys
            wait(cached, 60)

        def items():
            return api('item.get', {'hostids':[host], 'output':['itemid','key_','type','status']})

        def push(key, native_id, value):
            sample, native = send(key,native_id,value)
            packets.append([sample])
            native_packets.append([native])

        def ready_items():
            rows = items()
            return {'rows':rows} if {row['key_'] for row in rows}==expected else None

        rule_keys = {row['key_'] for row in rules}
        if discover:
            sync(rule_keys | {row['key_'] for row in items()})
            push(rules[0]['key_'], rules[0]['itemid'], json.dumps([{ '{#ID}':'a', '{#ROUND}':len(stages)+1 }]))
        rows = wait(ready_items, 35)['rows']
        sync(rule_keys | expected)
        by_key = {row['key_']:row['itemid'] for row in rows}
        if value is not None:
            if discover and value > 0:
                push(key, by_key[key], '0')
                time.sleep(5)
            if local:
                push('local[a]', by_key['local[a]'], str(value))
            push(key, by_key[key], str(value))

        def history(item_id):
            values = api('history.get', {'itemids':[item_id], 'history':3, 'output':['clock','ns','value']})
            return sorted(values,key=lambda row:(int(row['clock']),int(row['ns'])))

        def observed():
            histories = {row['itemid']:history(row['itemid']) for row in rows}
            triggers = api('trigger.get', {'hostids':[host], 'output':['triggerid','value','state','status','description','flags','error','lastchange'], 'expandExpression':True})
            by_name = {tr['description']:tr for tr in triggers}
            children = api('host.get', {'filter':{'host':['template-child-a','local-child-a']}, 'output':['hostid','host']})
            child_items = api('item.get', {'hostids':[child['hostid'] for child in children if child['host']=='local-child-a'], 'output':['key_']}) if local and key else []
            problems = api('problem.get', {'objectids':[row['triggerid'] for row in triggers], 'recent':True,
                                           'output':['eventid','clock','ns','name','r_eventid','r_clock','r_ns']}) if triggers else []
            (run/'lld-unlink-current.json').write_text(json.dumps([label,rows,histories,triggers,problems,children],indent=2))
            if set(by_name)!=({'Alarm a','Local alarm a'} if key and local else {'Alarm a'} if key else set()):
                return None
            expected_children = {'template-child-a','local-child-a'} if key and local else {'template-child-a'} if key else set()
            if {child['host'] for child in children}!=expected_children or (key and local and {it['key_'] for it in child_items}!={'child.ping'}):
                return None
            if value is not None:
                if by_name['Alarm a']['value']!=str(int(value>0)):
                    return None
                for item_key, multiplier in [(key,1), ('local[a]',2)] if local else [(key,1)]:
                    if not histories[by_key[item_key]] or histories[by_key[item_key]][-1]['value']!=str(value*multiplier):
                        return None
            return histories,by_name,problems,children

        history_rows, triggers, problems, children = wait(observed, 35)
        stages.append({'name':label, 'config':baseline, 'host':hostname, 'packets':packets, 'native_packets':native_packets,
                       'items':rows, 'history':history_rows, 'problems':problems, 'trigger':triggers.get('Alarm a'),
                       'extra_triggers':[triggers['Local alarm a']] if 'Local alarm a' in triggers else [],
                       'restart':restart, 'reset_problems':reset, 'exact_items':True, 'discovery_rules':rules, 'discovered_hosts':children})
        (run/'lld-unlink-progress.json').write_text(json.dumps(stages,indent=2))
        print('LLD_UNLINK', version, label, flush=True)

    stage('linked', 'value[a]', discover=True, value=5)
    api('host.update', {'hostid':host, 'templates':[]})
    stage('unlink-keep', 'value[a]', value=0, restart=True)
    api('host.update', {'hostid':host, 'templates':[{'templateid':tid}]})
    stage('relink', 'value[a]', value=6)
    api('itemprototype.update', {'itemid':item, 'key_':'renamed[{#ID}]'})
    stage('prototype-rename', 'renamed[a]', discover=True, value=0)
    api('host.update', {'hostid':host, 'templates_clear':[{'templateid':tid}]})
    stage('unlink-clear', None, reset=True)
    api('host.update', {'hostid':host, 'templates':[{'templateid':tid}]})
    stage('recreate', 'renamed[a]', discover=True, value=7, local=False)
    api('host.update', {'hostid':host, 'templates_clear':[{'templateid':tid}]})
    api('host.update', {'hostid':host, 'templates':[{'templateid':tid}]})
    stage('recreate-between-syncs', 'renamed[a]', discover=True, value=8, local=False, reset=True)
    return {'name':'lld-unlink', 'stages':stages}
