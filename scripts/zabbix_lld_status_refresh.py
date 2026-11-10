"""Capture status and identity across rediscovery, configuration changes, and expiry."""
import itertools
import json
import time

from zabbix_sequence_closure import snapshot_api


def capture_lld_status_refresh(api, wait, docker, trapper, run, group, version, name, token):
    hostname = 'sequence.lld-status-refresh'
    host = api('host.create', {'host':hostname,'groups':[{'groupid':group}]})['hostids'][0]
    modern = not version.startswith('6.0.')
    lifetime = {'lifetime':'1h'}
    if modern:
        lifetime.update(lifetime_type=0, enabled_lifetime_type=2)
    root = api('discoveryrule.create', {'hostid':host,'name':'Discover','key_':'discover','type':7,
        'delay':'1m',**lifetime})['itemids'][0]
    item = api('itemprototype.create', {'hostid':host,'ruleid':root,'name':'Value {#ID}','key_':'value[{#ID}]',
        'type':7,'value_type':3,'delay':'1m'})['itemids'][0]
    trigger = api('triggerprototype.create', {'description':'Alarm {#ID}',
        'expression':f'last(/{hostname}/value[{{#ID}}])>0'})['triggerids'][0]
    child = api('hostprototype.create', {'host':'status-child-{#ID}','ruleid':root,
        'groupLinks':[{'groupid':group}]})['hostids'][0]
    sequence = itertools.count(1)
    stages, baseline = [], None
    packets, native_packets = [], []

    def send(key, item_id, raw):
        serial = next(sequence)
        sample = {'host':hostname,'key':key,'value':raw,'id':serial,'ns':serial,'clock':int(time.time())}
        native = dict(sample,itemid=item_id)
        ack = trapper({'request':'agent data','host':hostname,'version':version,
            'session':'0123456789abcdef0123456789abcdef','data':[native]})
        assert 'failed: 0;' in ack.get('info', ''), (native,ack)
        packets.append([sample])
        native_packets.append([native])

    def sync(keys):
        docker('exec', name+'-server', 'zabbix_server', '-R', 'config_cache_reload')
        time.sleep(1.1)
        def cached():
            checks = trapper({'request':'active checks','host':hostname,'version':version})
            return isinstance(checks,list) and {r['key'] for r in checks} == keys
        wait(cached, 45)

    def rows():
        return (
            api('item.get', {'hostids':[host],'output':['itemid','key_','status','type','delay']}),
            api('trigger.get', {'hostids':[host],'output':['triggerid','description','status','priority','value','state']}),
            api('host.get', {'filter':{'host':[f'status-child-{x}' for x in 'abcde']},'output':['hostid','host','status']}),
        )

    def update(status, delay, priority):
        api('itemprototype.update', {'itemid':item,'status':status,'delay':delay})
        api('triggerprototype.update', {'triggerid':trigger,'status':status,'priority':priority})
        api('hostprototype.update', {'hostid':child,'status':status})

    def stage(label, present, active, delay, priority, *, discovery=None, value=None, manual=(), expire=False, restart=False):
        nonlocal baseline
        baseline = snapshot_api(docker, run, name, token, hostname, 'lld-status-'+label+'-snapshot.json', baseline)
        packets.clear()
        native_packets.clear()
        before_items, _, _ = rows()
        if discovery is not None:
            sync({'discover'} | {r['key_'] for r in before_items if r['status']=='0'})
            send('discover', root, json.dumps([{'{#ID}':x} for x in discovery]))

        def instances():
            items, triggers, hosts = rows()
            (run/'lld-status-current.json').write_text(json.dumps([label,items,triggers,hosts],indent=2))
            if {r['key_']:r['status'] for r in items} != {f'value[{x}]':'0' if x in active else '1' for x in present}:
                return None
            if {r['description']:r['status'] for r in triggers} != {f'Alarm {x}':'0' if x in active else '1' for x in present}:
                return None
            if {r['host']:r['status'] for r in hosts} != {f'status-child-{x}':'0' if x in active else '1' for x in present}:
                return None
            if any(r['delay']!=delay for r in items) or any(r['priority']!=str(priority) for r in triggers):
                return None
            return items,triggers,hosts

        items,triggers,hosts = wait(instances, 50)
        if value is not None:
            sync({'discover'} | {r['key_'] for r in items if r['status']=='0'})
            monitored = next(r['itemid'] for r in items if r['key_']=='value[a]')
            if not stages:
                send('value[a]', monitored, '0')
                wait(lambda:api('history.get', {'itemids':[monitored],'history':3,'output':['value']}), 30)
                time.sleep(6)
            send('value[a]', monitored, value)

        def observed():
            items,triggers,hosts = rows()
            history = {r['itemid']:sorted(api('history.get', {'itemids':[r['itemid']],'history':3,'output':['clock','ns','value']}),
                                         key=lambda v:(int(v['clock']),int(v['ns']))) for r in items}
            events = api('problem.get', {'objectids':[r['triggerid'] for r in triggers],'recent':True,
                'output':['eventid','clock','ns','name','r_eventid','r_clock','r_ns']}) if triggers else []
            if value is not None:
                alarm = next(r for r in triggers if r['description']=='Alarm a')
                values = history[monitored]
                if not values or values[-1]['value']!=value or alarm['value']!=str(int(value!='0')) or len(events)!=1:
                    return None
                if bool(int(events[0]['r_eventid']))!=(value=='0'):
                    return None
            return items,triggers,hosts,history,events

        items,triggers,hosts,history,events = wait(observed, 40)
        stages.append({'name':label,'config':baseline,'host':hostname,'packets':list(packets),'native_packets':list(native_packets),
            'items':items,'extra_triggers':triggers,'history':history,'problems':events,'discovery_rules':[{'itemid':root,'key_':'discover'}],
            'discovered_hosts':hosts,'exact_items':True,'manual':manual,'expire':expire,'restart':restart,
            'reset_problems':label=='delete-lost'})
        (run/'lld-status-progress.json').write_text(json.dumps(stages,indent=2))
        print('LLD_STATUS', version, label, flush=True)

    stage('initial', 'ab', 'ab', '1m', 0, discovery='ab', value='5')
    before_items,before_triggers,before_hosts = rows()
    api('item.update', {'itemid':next(r['itemid'] for r in before_items if r['key_']=='value[b]'),'status':1})
    api('trigger.update', {'triggerid':next(r['triggerid'] for r in before_triggers if r['description']=='Alarm b'),'status':1})
    api('host.update', {'hostid':next(r['hostid'] for r in before_hosts if r['host']=='status-child-b'),'status':1})
    update(1, '14s', 4)
    stage('publish', 'ab', 'a', '1m', 0, manual=[
        {'host':hostname,'item':'value[b]'}, {'host':hostname,'TriggerName':'Alarm b'}, {'host':'status-child-b'},
    ])
    stage('disabled-prototypes', 'abc', 'a', '14s', 4, discovery='abc', value='0')
    update(0, '17s', 3)
    stage('enabled-prototypes', 'abcd', 'ad', '17s', 3, discovery='abcd')
    stage('lost', 'abcd', '' if modern else 'ad', '17s', 3, discovery='', expire=True)
    update(1, '17s', 3)
    stage('returned', 'abcde', 'ad', '17s', 3, discovery='abcde', restart=True)

    api('trigger.update', {'triggerid':next(r['triggerid'] for r in rows()[1] if r['description']=='Alarm d'),'status':1})
    api('discoveryrule.update', {'itemid':root, **({'lifetime_type':2} if modern else {'lifetime':'0'})})
    stage('delete-lost', 'bce' if modern else '', '', '17s', 3, discovery='', expire=True,
          manual=[{'host':hostname,'TriggerName':'Alarm d'}])
    return {'name':'lld-status-refresh','stages':stages}
