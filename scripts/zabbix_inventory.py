"""Native host inventory oracle used by zabbix-semantics.py."""
import json
import time


def capture(api, wait, run, group, version):
    cases = []
    for mode in [-1, 0, 1]:
        name = 'inventory.' + str(mode)
        params = {'host': name, 'groups': [{'groupid': group}], 'inventory_mode': mode}
        if mode != -1:
            params['inventory'] = {'name': 'configured', 'os': 'initial'}
        host = api('host.create', params)['hostids'][0]
        definitions = [
            {'key': 'name', 'value_type': 4, 'inventory_link': 3, 'history': '0',
             'preprocessing': [{'type': 21, 'params': 'return "processed:" + value;', 'error_handler': 0, 'error_handler_params': ''}]},
            {'key': 'os', 'value_type': 1, 'inventory_link': 5},
            {'key': 'bytes', 'value_type': 3, 'inventory_link': 14, 'units': 'B'},
            {'key': 'uptime', 'value_type': 0, 'inventory_link': 15, 'units': 'uptime'},
            {'key': 'drop', 'value_type': 4, 'inventory_link': 23,
             'preprocessing': [{'type': 21, 'params': 'return null;', 'error_handler': 0, 'error_handler_params': ''}]},
            {'key': 'check', 'value_type': 3}
        ]
        ids = {}
        for item in definitions:
            ids[item['key']] = api('item.create', dict({k: v for k, v in item.items() if k != 'key'}, hostid=host, type=2, name=item['key'], key_=item['key']))['itemids'][0]
        title = 'name={INVENTORY.NAME};os={INVENTORY.OS};bytes={INVENTORY.HARDWARE};full={INVENTORY.HARDWARE.FULL};missing={INVENTORY.ALIAS};indexed={INVENTORY.NAME1}'
        trigger = api('trigger.create', {'description': title, 'event_name': title,
                                        'expression': 'last(/' + name + '/check)>0',
                                        'tags': [{'tag': 'inventory', 'value': '{INVENTORY.NAME}/{INVENTORY.OS}'}]})['triggerids'][0]
        direct = api('trigger.create', {'description': 'direct-inventory', 'expression': 'find(/' + name + '/os,,"like","Linux")=1',
                                       'tags': [{'tag': 'direct', 'value': '{INVENTORY.OS}'}]})['triggerids'][0]
        time.sleep(3)
        steps = []
        for key, value in [('name', 'first'), ('os', 'Linux'), ('bytes', '1536'), ('uptime', '90061.4'), ('drop', 'ignored'), ('check', '1'), ('check', '0'), ('os', '界' * 300), ('name', ''), ('check', '1')]:
            clock = int(time.time())
            api('history.push', [{'itemid': ids[key], 'value': value, 'clock': clock, 'ns': len(steps) + 1}])
            if key == 'check':
                count = 1 if value == '1' else 0
                wait(lambda: (lambda rows: rows if len([r for r in rows if r['value'] == '1' and r['r_eventid'] == '0']) == count else None)(api('event.get', {'objectids': [trigger], 'source': 0, 'object': 0, 'output': ['value', 'r_eventid']})))
            else:
                # Inventory is committed asynchronously even with history=0.
                time.sleep(2)
            current = api('host.get', {'hostids': [host], 'output': ['inventory_mode'], 'selectInventory': 'extend'})[0]
            inventory = current['inventory'] if isinstance(current['inventory'], dict) else {}
            steps.append({'key': key, 'value': value, 'clock': clock, 'ns': len(steps) + 1,
                          'inventory': {k: inventory.get(k, '') for k in ['name', 'os', 'hardware', 'hardware_full', 'contact']}})
        exported = json.loads(api('configuration.export', {'format': 'json', 'options': {'hosts': [host]}}))
        rows = api('event.get', {'objectids': [trigger], 'source': 0, 'object': 0,
                               'output': ['value', 'name', 'clock', 'ns'], 'selectTags': 'extend',
                               'sortfield': 'eventid', 'sortorder': 'ASC'})
        direct_rows = api('event.get', {'objectids': [direct], 'source': 0, 'object': 0, 'output': ['value', 'name'], 'selectTags': 'extend', 'sortfield': 'eventid', 'sortorder': 'ASC'})
        cases.append({'mode': mode, 'host': name, 'definitions': definitions, 'steps': steps, 'events': rows, 'direct_events': direct_rows, 'export': exported})
        print('INVENTORY', mode, json.dumps(rows, ensure_ascii=False), flush=True)
    formats = capture_formats(api, wait, group)
    (run / 'inventory.json').write_text(json.dumps({'version': version, 'cases': cases, 'formats': formats}, ensure_ascii=False, indent=2))


def capture_formats(api, wait, group):
    host = api('host.create', {'host': 'inventory.formats', 'groups': [{'groupid': group}], 'inventory_mode': 1})['hostids'][0]
    mappings = [{'type': 5, 'newvalue': 'Fallback'}, {'value': '1', 'newvalue': 'Equal'},
                {'type': 1, 'value': '100', 'newvalue': 'Large'}, {'type': 2, 'value': '-100', 'newvalue': 'Small'},
                {'type': 3, 'value': '-20--10,1e-3-1e-2,2K-3K', 'newvalue': 'Range'},
                {'type': 4, 'value': '^hello', 'newvalue': 'Regex'}]
    valuemap = api('valuemap.create', {'hostid': host, 'name': 'Inventory map', 'mappings': mappings})['valuemapids'][0]
    vectors = []
    for unit in ['', 'B', 'Bps', 'bps', '%', 'ms', '!B', 'uptime', 's', 'unixtime']:
        for value in ['0', '1.23456', '-90061.5', '1536', '31539661.1234']:
            vectors.append({'units': unit, 'value': value, 'value_type': 0})
    for value in ['1', '1.0000001', '101', '-101', '-15', '.005', '2500', '42']:
        vectors.append({'value': value, 'value_type': 0, 'valuemapid': valuemap})
    for value in ['hello world', '1', '42']:
        vectors.append({'value': value, 'value_type': 1, 'valuemapid': valuemap})
    vectors += [{'value': '18446744073709551615', 'value_type': 3}, {'value': '1700000000', 'value_type': 3, 'units': 'unixtime'}]
    # A distinct inventory field per vector permits a single bounded native batch.
    for i, vector in enumerate(vectors):
        definition = {k: v for k, v in vector.items() if k != 'value'}
        vector['link'] = i + 1
        vector['itemid'] = api('item.create', dict(definition, hostid=host, key_='format[' + str(i) + ']', name='format', type=2, inventory_link=i + 1))['itemids'][0]
    time.sleep(3)
    clock = int(time.time())
    api('history.push', [{'itemid': v['itemid'], 'value': v['value'], 'clock': clock, 'ns': i+1} for i, v in enumerate(vectors)])
    def result():
        values = api('host.get', {'hostids': [host], 'output': ['hostid'], 'selectInventory': 'extend'})[0]['inventory']
        # All vectors produce nonempty display text; 63 fields are linked.
        return values if len([v for k, v in values.items() if k not in ['hostid', 'inventory_mode'] and v != '']) == len(vectors) else None
    expected = wait(result)
    return {'vectors': vectors, 'mappings': mappings, 'inventory': expected}
