"""Native host policy and discovered resource lifetime from an inherited LLD rule."""
import json
import time
from zabbix_sequence_closure import snapshot_api


def capture_lld_host_policy(api, wait, docker, trapper, run, group, version, name, token):
    hostname = 'sequence.lld-policy'
    sibling = hostname + '.sibling'
    modern = not version.startswith('6.0.')
    template_group = api('templategroup.create', {'name': name+' LLD'})['groupids'][0] if modern else group
    tid = api('template.create', {'host':'Sequence LLD', 'groups':[{'groupid':template_group}]})['templateids'][0]
    rule_spec = {'hostid':tid, 'name':'Discover', 'key_':'discover', 'type':7, 'delay':'60s', 'lifetime':'1h',
                 'filter':{'evaltype':0, 'conditions':[{'macro':'{#ID}', 'operator':8, 'value':'^a$'}]}}
    if modern:
        rule_spec['enabled_lifetime_type'] = 1
    rule = api('discoveryrule.create', rule_spec)['itemids'][0]
    api('itemprototype.create', {'hostid':tid, 'ruleid':rule, 'name':'Value {#ID}', 'key_':'value[{#ID}]',
                                 'type':7, 'value_type':3, 'delay':'60s'})

    def new_host(technical_name):
        return api('host.create', {'host':technical_name, 'groups':[{'groupid':group}],
                                   'templates':[{'templateid':tid}]})['hostids'][0]
    host = new_host(hostname)
    sibling_id = new_host(sibling)
    rule_id = api('discoveryrule.get', {'hostids':[host], 'output':['itemid']})[0]['itemid']
    rule_fields = ['itemid','key_','delay','status','lifetime']
    if modern:
        rule_fields.extend(['lifetime_type','enabled_lifetime','enabled_lifetime_type'])

    def get_rule(host_id):
        return api('discoveryrule.get', {'hostids':[host_id], 'output':rule_fields, 'selectFilter':'extend'})[0]

    stages = []
    baseline = None
    rows = [{'{#ID}':'a','{#ALLOW}':'yes'}, {'{#ID}':'b','{#ALLOW}':'yes'}, {'{#ID}':'c'}]

    def stage(label, keys, feed, accepted_rows):
        nonlocal baseline
        index = len(stages)+1
        native_rule = get_rule(host)
        sibling_rule = get_rule(sibling_id)
        baseline = snapshot_api(docker, run, name, token, hostname+','+sibling, 'lld-'+label+'-snapshot.json', baseline)
        docker('exec', name+'-server', 'zabbix_server', '-R', 'config_cache_reload')

        def cached():
            response = trapper({'request':'active checks', 'host':hostname, 'version':version})
            if not isinstance(response, list):
                return False
            checks = [row for row in response if row['key']=='discover']
            if native_rule['status']=='1':
                return not checks
            delay = native_rule['delay']
            return len(checks)==1 and str(checks[0]['delay']) in {delay,delay.removesuffix('s')}

        wait(cached, 60)
        packets, native_packets, ack = [], [], None
        if feed:
            payload = [dict(row, **{'{#ROUND}':str(index)}) for row in rows]
            sample = {'id':index, 'host':hostname, 'key':'discover', 'value':json.dumps(payload), 'clock':int(time.time()), 'ns':index}
            native = dict(sample, itemid=rule_id)
            ack = trapper({'request':'agent data', 'host':hostname, 'version':version,
                           'session':'0123456789abcdef0123456789abcdef', 'data':[native]})
            assert 'failed: 0;' in ack.get('info',''), ack
            packets, native_packets = [[sample]], [[native]]

        def items():
            result = api('item.get', {'hostids':[host], 'output':['itemid','key_','type','status']})
            (run/'lld-policy-current.json').write_text(json.dumps({'stage':label, 'rule':native_rule, 'items':result}, indent=2))
            return result if {v['key_'] for v in result}==set(keys) else None

        found = wait(items, 35)
        stages.append({'name':label, 'config':baseline, 'host':hostname, 'packets':packets, 'native_packets':native_packets,
                       'ack':ack, 'items':found, 'history':{}, 'problems':[], 'exact_items':True,
                       'lld_policy':{'rule':native_rule, 'rows':rows, 'matches':accepted_rows,
                                     'sibling_host':sibling, 'sibling_rule':sibling_rule}})
        print('LLD_HOST_POLICY', version, label, flush=True)

    stage('template', ['value[a]'], True, [True,False,False])
    change = {'itemid':rule_id, 'status':1, 'delay':'15s', 'lifetime':'2h',
              'filter':{'evaltype':3, 'formula':'A and B',
                        'conditions':[{'formulaid':'A','macro':'{#ID}','operator':8,'value':'^[bc]$'},
                                      {'formulaid':'B','macro':'{#ALLOW}','operator':12,'value':''}]}}
    if modern:
        change.update(enabled_lifetime_type=0, enabled_lifetime='1h')
    api('discoveryrule.update', change)
    stage('disabled', ['value[a]'], False, [False,True,False])
    api('discoveryrule.update', {'itemid':rule_id,'status':0})
    stage('host-filter', ['value[a]','value[b]'], True, [False,True,False])
    api('discoveryrule.update', {'itemid':rule_id,'filter':{'evaltype':0,'conditions':[]}})
    stage('clear-filter', ['value[a]','value[b]','value[c]'], True, [True,True,True])
    return {'name':'lld-host-policy', 'stages':stages}
