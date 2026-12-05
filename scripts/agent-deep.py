#!/usr/bin/env python3
"""Stateful qualification using official Agents, isolated WAL and mock DataWay."""
import argparse
import hashlib
import json
import os
import pathlib
import re
import shutil
import socket
import ssl
import struct
import subprocess
import time
import zlib

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('--versions', default='6.0,7.0,7.4')
parser.add_argument('--variants', default='agent,agent2')
parser.add_argument('--modes', default='unencrypted,psk,cert')
parser.add_argument('--host-objects', action='store_true', help='also verify automatic DataKit-compatible HOST objects')
parser.add_argument('--timeout-only', action='store_true')
parser.add_argument('--custom-intervals', action='store_true', help='verify Agent 2 active and gateway passive calendar collection')
parser.add_argument('--subnet', default='172.29.245.0/24')
args = parser.parse_args()
root = pathlib.Path(__file__).resolve().parents[1]
run = root / 'test-results' / ('agent-deep-' + time.strftime('%Y%m%d-%H%M%S'))
run.mkdir(parents=True)
for binary in ['zabbix-proxy', 'mock-dataway']:
    shutil.copy2(root / 'bin' / binary, run / binary)
name = 'zbx-deep-' + str(os.getpid())
containers, agents, checks, images = [], [], [], {}
result = {'checks': checks, 'images': images, 'started_at': time.strftime('%Y-%m-%dT%H:%M:%S%z'),
          'gateway_sha256': hashlib.sha256((run / 'zabbix-proxy').read_bytes()).hexdigest()}


def docker(*parts, check=True):
    p = subprocess.run(['docker', *map(str, parts)], capture_output=True, text=True)
    if check and p.returncode:
        raise RuntimeError(p.stderr.strip())
    return p.stdout.strip()


def launch(suffix, image, command, binary=None, port=False):
    container = name + '-' + suffix
    parts = ['run', '-d', '--name', container, '--network', name, '--network-alias', suffix,
             '-v', str(run) + ':/test', '-v', str(root) + ':/src']
    if port:
        parts += ['-p', '127.0.0.1::10051']
    if binary:
        parts += ['--entrypoint', binary]
    docker(*parts, image, *command)
    containers.append(container)
    return container


def records(host=None, key=None, kind=None):
    path = run / 'receipts.jsonl'
    values = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
    return [r for r in values if (host is None or r['host'] == host) and
            (key is None or r['item_key'] == key) and (kind is None or r['event_kind'] == kind)]


def verify_collection_correlations():
    for agent in agents:
        opened = None
        for row in records(agent['host'], agent['recovery']):
            if row['event_kind'] not in ['unsupported', 'recovered']:
                continue
            fault = re.search(r'df_fault_id=([^, ]+)', row['point'])[1]
            if row['event_kind'] == 'unsupported':
                assert opened is None or opened == fault, 'new fault replaced an unrecovered problem'
                opened = fault
            else:
                assert opened == fault, 'recovery has no preceding matching problem'
                assert 'df_status=ok,' in row['point']
                opened = None


def wait(label, fn, seconds=85):
    deadline, last = time.monotonic() + seconds, None
    while time.monotonic() < deadline:
        try:
            last = fn()
            if last:
                checks.append({'name': label, 'passed': True})
                print('PASS', label, flush=True)
                return last
        except (OSError, ValueError, RuntimeError) as exc:
            last = str(exc)
        time.sleep(1)
    raise RuntimeError(f'{label}: timed out; last result={last}')


def status():
    return json.loads(docker('exec', proxy, '/test/zabbix-proxy', 'status', '-config', '/test/proxy.json'))


def write_config():
    path = run / 'candidate.json'
    path.write_text(json.dumps(cfg))
    path.replace(run / 'proxy.json')


def message_records(host, key):
    return [r for r in records(host, key) if r['path'] == '/v1/write/logging' or r['event_kind'] == 'value']


def has_message(host, key, message):
    return any(('message=' if r['path'] == '/v1/write/logging' else 'df_message=') + json.dumps(message, ensure_ascii=False) in r['point']
               for r in message_records(host, key))


def packet(request, compressed=False):
    payload = json.dumps(request).encode()
    raw_size = len(payload) if compressed else 0
    if compressed:
        payload = zlib.compress(payload)
    return b'ZBXD' + bytes([3 if compressed else 1]) + struct.pack('<II', len(payload), raw_size) + payload


def decode_ack(b):
    assert b[:5] == b'ZBXD\x01', b[:13]
    size = struct.unpack('<I', b[5:9])[0]
    return json.loads(b[13:13 + size])


def request(value, cert=None, compressed=False):
    port = int(docker('port', proxy, '10051/tcp').split(':')[-1])
    conn = socket.create_connection(('127.0.0.1', port), timeout=5)
    if cert:
        context = ssl.create_default_context(cafile=str(run / 'ca.crt'))
        context.check_hostname = False
        if cert != 'no-client-certificate':
            context.load_cert_chain(str(run / (cert + '.crt')), str(run / (cert + '.key')))
        conn = context.wrap_socket(conn, server_hostname='proxy')
    with conn:
        conn.sendall(packet(value, compressed))
        data = b''
        while len(data) < 13 or len(data) < 13 + struct.unpack('<I', data[5:9])[0]:
            b = conn.recv(65536)
            if not b:
                raise RuntimeError('unexpected EOF')
            data += b
        return decode_ack(data)


def protocol_boundaries():
    for a in agents:
        if not a['host'].endswith('unencrypted'):
            assert request({'request': 'active checks', 'host': a['host']})['response'] == 'failed'
    checks.append({'name': 'encrypted hosts reject plaintext downgrade', 'passed': True})
    cert_hosts = [a for a in agents if a['host'].endswith('-cert')]
    for a in cert_hosts:
        assert request({'request': 'active checks', 'host': a['host']}, cert='wrong')['response'] == 'failed'
        assert request({'request': 'active checks', 'host': a['host']}, cert='agent')['response'] == 'success'
    if cert_hosts:
        checks.append({'name': 'certificate subject binding rejects wrong trusted identity', 'passed': True})
        for cert in ['untrusted', 'no-client-certificate']:
            try:
                request({'request': 'active checks', 'host': cert_hosts[0]['host']}, cert=cert)
            except (ssl.SSLError, ConnectionError, RuntimeError):
                pass
            else:
                raise AssertionError(cert + ' passed TLS authentication')
        checks.append({'name': 'untrusted and missing client certificates rejected during TLS', 'passed': True})
    psk_hosts = [a for a in agents if a['host'].endswith('-psk')]
    if psk_hosts:
        for protocol in ['-tls1_2', '-tls1_3']:
            command = ['docker', 'run', '--rm', '-i', '--network', name, 'zabbix-proxy-dev',
                       'openssl', 's_client', '-quiet', '-connect', 'proxy:10051', protocol,
                       '-cipher', 'PSK-AES128-GCM-SHA256',
                       '-ciphersuites', 'TLS_AES_128_GCM_SHA256',
                       '-psk', 'a3' * 32, '-psk_identity', 'deep-key']
            p = subprocess.run(command, input=packet({'request': 'active checks', 'host': psk_hosts[0]['host']}), capture_output=True, timeout=15)
            assert b'"success"' in p.stdout, 'valid PSK identity rejected: ' + protocol + ': ' + p.stderr.decode(errors='replace')
            command[-1] = 'wrong-identity'
            p = subprocess.run(command, input=packet({'request': 'active checks', 'host': psk_hosts[0]['host']}), capture_output=True, timeout=15)
            assert b'"success"' not in p.stdout and p.returncode != 0, 'wrong PSK identity accepted'
            command[command.index('a3' * 32)] = 'a4' * 32
            command[-1] = 'deep-key'
            p = subprocess.run(command, input=packet({'request': 'active checks', 'host': psk_hosts[0]['host']}), capture_output=True, timeout=15)
            assert b'"success"' not in p.stdout and p.returncode != 0, 'wrong PSK secret accepted'
            checks.append({'name': protocol + ' rejects unknown PSK identity and incorrect secret', 'passed': True})
    plain = next((a for a in agents if a['host'].endswith('unencrypted')), None)
    if plain:
        a = plain
        first = request({'request': 'active checks', 'host': a['host'], 'version': '7.4.16', 'variant': 2})
        unchanged = request({'request': 'active checks', 'host': a['host'], 'config_revision': first['config_revision']})
        assert unchanged['response'] == 'success' and 'data' not in unchanged
        assert request({'request': 'active check heartbeat', 'host': a['host'], 'heartbeat_freq': 1})['response'] == 'success'
        payload = {'request': 'agent data', 'host': a['host'], 'session': 'deep-boundary', 'data': [
            {'id': 1, 'key': a['content'], 'value': 'boundary-1', 'clock': 1700000000},
            {'id': 2, 'key': a['content'], 'value': 'boundary-2', 'clock': 1700000000},
            {'id': 3, 'key': 'agent.ping', 'value': '1'},
            {'id': 4, 'key': 'unknown', 'value': '1'},
            {'id': 5, 'key': a['content'], 'host': 'other-host', 'value': '1'}]}
        for _ in range(2):
            ack = request(payload, compressed=True)
            assert ack['response'] == 'success' and 'processed: 2; failed: 3; total: 5;' in ack['info'], ack
        wait('compressed mixed batch accepts valid samples and deduplicates retry', lambda: all(
            sum('df_message=' + json.dumps(message) in r['point'] for r in records(a['host'], a['content'], 'value')) == 1
            for message in ['boundary-1', 'boundary-2']), 15)
        checks.append({'name': 'revision no-op, heartbeat and distinct same-timestamp samples', 'passed': True})
        metadata = {'request': 'agent data', 'host': a['host'], 'session': 'deep-metadata', 'data': [
            {'id': 1, 'key': a['log'], 'value': 'metadata-value', 'clock': 1700000000, 'ns': 123,
             'source': 'synthetic-provider', 'severity': 4, 'eventid': 1234, 'timestamp': 1699999999}]}
        assert request(metadata)['response'] == 'success'
        wait('log metadata survives WAL and DataWay serialization', lambda: any(
            all(s in r['point'] for s in ['zabbix_log_source="synthetic-provider"', 'zabbix_severity=4i',
                'zabbix_logeventid=1234i', 'zabbix_log_timestamp=1699999999i', '1700000000000000123'])
            for r in records(a['host'], a['log']) if r['path'] == '/v1/write/logging'), 15)


try:
    docker('network', 'create', '--subnet', args.subnet, name)
    docker('run', '--rm', '-v', str(run) + ':/test', 'zabbix-proxy-dev', 'sh', '-c', '''set -eu
openssl req -x509 -newkey rsa:2048 -nodes -keyout /test/ca.key -out /test/ca.crt -days 2 -subj /CN=deep-ca \
  -addext 'basicConstraints=critical,CA:TRUE' -addext 'keyUsage=critical,keyCertSign,cRLSign'
for target in proxy agent wrong; do
openssl req -newkey rsa:2048 -nodes -keyout /test/$target.key -out /test/$target.csr -subj /CN=$target
openssl x509 -req -in /test/$target.csr -CA /test/ca.crt -CAkey /test/ca.key -CAcreateserial -out /test/$target.crt -days 2
done
chmod 644 /test/*.key
openssl req -x509 -newkey rsa:2048 -nodes -keyout /test/untrusted.key -out /test/untrusted.crt -days 2 -subj /CN=agent
''')
    (run / 'token').write_text('mock-token\n')
    (run / 'agent.psk').write_text('a3' * 32 + '\n')
    (run / 'logs').mkdir()
    hosts = []
    for version in args.versions.split(','):
        for variant in args.variants.split(','):
            image = f'zabbix/zabbix-{variant}:alpine-{version}-latest'
            images[image] = {'digests': json.loads(docker('image', 'inspect', image))[0]['RepoDigests']}
            binary = '/usr/sbin/zabbix_' + ('agentd' if variant == 'agent' else 'agent2')
            images[image]['version'] = docker('run', '--rm', '--entrypoint', binary, image, '-V')
            for mode in args.modes.split(','):
                host = f'{variant}-{version.replace(".", "-")}-{mode}'
                log = f'log[/test/logs/{host}.log,,,100,all]'
                logrt = f'logrt["/test/logs/{host}-rotate[.]log([.][0-9]+)?$",,,100,all]'
                global_log = f'log[/test/logs/{host}-global.log,@GatewayLogs,,100,all]'
                content = f'vfs.file.contents[/test/current-{host}]'
                recovery = f'vfs.file.contents[/test/recovery-{host}]'
                for path in [f'logs/{host}.log', f'logs/{host}-rotate.log']:
                    (run / path).write_text('initial-' + host + '\n')
                (run / f'logs/{host}-global.log').write_text('allowed-' + host + '\nignored-' + host + '\nallowed-forbidden-' + host + '\n')
                (run / ('current-' + host)).write_text('initial-value')
                items = [{'key': 'system.uptime', 'value_type': 'uint'},
                         {'key': content, 'value_type': 'text'},
                         {'key': log, 'value_type': 'log', 'source': 'agent_application', 'service': 'qualification'}, {'key': logrt, 'value_type': 'log', 'source': 'agent_application', 'service': 'qualification'},
                         {'key': global_log, 'value_type': 'log'},
                         {'key': 'agent.ping', 'mode': 'passive', 'value_type': 'uint'},
                         {'key': 'deep.json', 'mode': 'passive', 'value_type': 'text'},
                         {'key': 'deep.slow', 'mode': 'passive', 'value_type': 'uint', 'timeout': '4s'},
                         {'key': recovery, 'mode': 'passive', 'value_type': 'text'}]
                for item in items:
                    item.setdefault('mode', 'active')
                    item['delay'] = '2s'
                    if args.custom_intervals and (item['key']=='system.uptime' and variant=='agent2' or item['key']=='agent.ping'):
                        item['delay']='0;s/2'
                entry = {'host': host, 'address': host + ':10050', 'transport': mode,
                         'allowed_ips': ['0.0.0.0/0'], 'items': items}
                if mode == 'psk':
                    entry.update(psk_identity='deep-key', psk_file='/test/agent.psk')
                if mode == 'cert':
                    entry.update(subject='CN=agent', issuer='CN=deep-ca')
                hosts.append(entry)
                agent_config = f'''LogType=console
Server=proxy
ServerActive=proxy
Hostname={host}
PidFile=/tmp/{host}.pid
RefreshActiveChecks=60
BufferSend=1
Timeout={4 if version == '6.0' else 1}
TLSConnect={mode}
TLSAccept={mode}
UserParameter=deep.slow,sleep 2; echo 42
UserParameter=deep.json,printf '%s' '{{"data":[{{"error":"application error"}}],"value":"雪"}}'
'''
                if version != '6.0':
                    agent_config += 'HeartbeatFrequency=1\n'
                if variant == 'agent':
                    agent_config += 'StartAgents=6\n'
                if mode == 'psk':
                    agent_config += 'TLSPSKIdentity=deep-key\nTLSPSKFile=/test/agent.psk\n'
                if mode == 'cert':
                    agent_config += 'TLSCAFile=/test/ca.crt\nTLSCertFile=/test/agent.crt\nTLSKeyFile=/test/agent.key\nTLSServerCertSubject=CN=proxy\n'
                (run / (host + '.conf')).write_text(agent_config)
                agents.append({'host': host, 'image': image, 'binary': binary, 'log': log,
                               'logrt': logrt, 'global_log': global_log, 'content': content, 'recovery': recovery})
    if args.host_objects:
        for agent in agents:
            profile = json.loads(json.dumps(next(host for host in hosts if host['host'] == agent['host'])))
            profile['host'] = agent['host'] + '-passive-object'
            profile['items'] = [{'key': 'agent.ping', 'mode': 'passive', 'value_type': 'uint', 'delay': '2s'}]
            hosts.append(profile)
    cfg = {'host_objects': {'enabled': args.host_objects, 'interval': '10s'}, 'listen': '0.0.0.0:10051', 'admin': '0.0.0.0:10052', 'state_dir': '/test/state',
           'workers': 64, 'tls': {'ca': '/test/ca.crt', 'cert': '/test/proxy.crt', 'key': '/test/proxy.key'},
           'dataway': {'url': 'http://dataway:8080', 'token_file': '/test/token', 'batch': 100},
           'regular_expressions': {'GatewayLogs': [
               {'expression': '^allowed-', 'expression_type': 3},
               {'expression': 'forbidden', 'expression_type': 2}]}, 'hosts': hosts}
    write_config()
    dataway = launch('dataway', 'zabbix-proxy-dev', ['/test/mock-dataway', '-output', '/test/receipts.jsonl'])
    proxy = launch('proxy', 'zabbix-proxy-dev', ['/test/zabbix-proxy', 'run', '-config', '/test/proxy.json'], port=True)
    wait('gateway ready', lambda: 'configuration' in status(), 20)
    for a in agents:
        a['container'] = launch(a['host'], a['image'], ['-f', '-c', '/test/' + a['host'] + '.conf'], a['binary'])
    print('RUNNING', run, flush=True)
    wait('per-item passive timeout overrides Agent 7.x Timeout=1', lambda: all(
        any(r.get('uint_fields',{}).get('deep.slow')==42 for r in records(a['host'], 'deep.slow')) for a in agents), 35)
    if args.custom_intervals:
        scheduled=[a for a in agents if a['host'].startswith('agent2-')]
        def clocks(a,key):return sorted({int(r['point'].rsplit(' ',1)[1])//1000000000 for r in records(a['host'],key) if r['path']=='/v1/write/metric'})
        wait('Agent 2 native calendar collects three aligned samples',lambda:all(len(clocks(a,'system.uptime'))>=3 for a in scheduled),20)
        assert all(all(clock%2==0 for clock in clocks(a,'system.uptime')) for a in scheduled), 'Agent 2 calendar samples were not aligned'
        # The first connection/protocol probe may complete after its scheduled second.
        # Preserve that observed timestamp and check subsequent steady samples.
        wait('gateway passive calendar collects three steady aligned samples',lambda:all(len(clocks(a,'agent.ping'))>=4 for a in agents),20)
        result['passive_calendar_initial_clocks']={a['host']:clocks(a,'agent.ping')[0] for a in agents}
        assert all(all(clock%2==0 for clock in clocks(a,'agent.ping')[1:]) for a in agents), 'steady passive calendar samples were not aligned'
    if not args.timeout_only:
        wait('active values, log and logrt plus passive JSON preserved', lambda: all(
            has_message(a['host'], a['content'], 'initial-value') and
            has_message(a['host'], a['log'], 'initial-' + a['host']) and
            has_message(a['host'], a['logrt'], 'initial-' + a['host']) and
            has_message(a['host'], 'deep.json', '{"data":[{"error":"application error"}],"value":"雪"}')
            for a in agents))
        wait('unsupported file reported', lambda: all(
            records(a['host'], a['recovery'], 'unsupported') for a in agents), 20)
        wait('global regular expression groups filter real Agent logs', lambda: all(
            has_message(a['host'], a['global_log'], 'allowed-' + a['host']) for a in agents))
        assert all(len(message_records(a['host'], a['global_log'])) == 1 for a in agents), 'global regex AND filter leaked unmatched logs'
        error_counts = {a['host']: len(records(a['host'], a['recovery'], 'unsupported')) for a in agents}
        time.sleep(5)
        assert all(len(records(a['host'], a['recovery'], 'unsupported')) == error_counts[a['host']] for a in agents), 'unchanged errors repeated'
        checks.append({'name': 'unchanged unsupported errors do not repeat', 'passed': True})
        protocol_boundaries()
        for a in agents:
            (run / ('recovery-' + a['host'])).write_text('recovered')
            p = run / 'logs' / (a['host'] + '-rotate.log')
            p.rename(p.with_suffix('.log.1'))
            p.write_text('rotated-' + a['host'] + '\n')
            with (run / 'logs' / (a['host'] + '.log')).open('a') as f:
                f.write('appended-' + a['host'] + '\n')
        wait('log append, rename rotation and unsupported recovery', lambda: all(
            has_message(a['host'], a['log'], 'appended-' + a['host']) and
            has_message(a['host'], a['logrt'], 'rotated-' + a['host']) and
            has_message(a['host'], a['recovery'], 'recovered') and
            records(a['host'], a['recovery'], 'recovered') for a in agents))
        verify_collection_correlations()
        checks.append({'name': 'collection recovery correlates original fault identity', 'passed': True})
        for h in hosts:
            h['items'][0]['enabled'] = False
            h['items'].append({'key': 'agent.version', 'mode': 'active', 'value_type': 'text', 'delay': '2s'})
        write_config()
        wait('live Agent config refresh adds and disables checks', lambda: all(records(a['host'], 'agent.version', 'value') for a in agents))
        before = {a['host']: len(records(a['host'], 'system.uptime')) for a in agents}
        time.sleep(6)
        assert all(len(records(h, 'system.uptime')) == n for h, n in before.items()), 'disabled active item still produces samples'
        checks.append({'name': 'disabled checks remain stopped', 'passed': True})
        docker('pause', dataway)
        docker('kill', '--signal', 'KILL', proxy)
        for a in agents:
            with (run / 'logs' / (a['host'] + '.log')).open('a') as f:
                f.write('offline-' + a['host'] + '\n')
        time.sleep(6)
        docker('start', proxy)
        wait('WAL restart while downstream unavailable', lambda: status().get('outbox', 0) > 0, 30)
        docker('unpause', dataway)
        wait('real Agent buffered log reconnect', lambda: all(has_message(a['host'], a['log'], 'offline-' + a['host']) for a in agents), 100)
        for a in agents:
            docker('restart', a['container'])
        time.sleep(5)
        for a in agents:
            with (run / 'logs' / (a['host'] + '.log')).open('a') as f:
                f.write('restarted-' + a['host'] + '\n')
        wait('durable log cursor after Agent and gateway restart', lambda: all(
            has_message(a['host'], a['log'], 'restarted-' + a['host']) for a in agents))
        for a in agents:
            for key, messages in [(a['log'], ['initial-', 'appended-', 'offline-', 'restarted-']),
                                  (a['logrt'], ['initial-', 'rotated-'])]:
                for prefix in messages:
                    count = sum('message=' + json.dumps(prefix + a['host']) in r['point'] for r in records(a['host'], key) if r['path'] == '/v1/write/logging')
                    assert count == 1, (a['host'], key, prefix, count)
        checks.append({'name': 'no missing or duplicate log lines across rotation and restarts', 'passed': True})
        verify_collection_correlations()
        assert all(r['measurement'] == 'agent_application' and r['service'] == 'qualification' for a in agents for key in [a['log'], a['logrt']] for r in records(a['host'], key) if r['path'] == '/v1/write/logging')
        checks.append({'name': 'log source and service match configured application', 'passed': True})
        result['log_lines_checked'] = len(agents) * 6
    if args.host_objects:
        def compatible_host_object(host):
            candidates = [r for r in records(host) if r['path'] == '/v1/write/object' and r['measurement'] == 'HOST']
            for row in reversed(candidates):
                encoded = re.search(r'(?: |,)message=("(?:[^"\\]|\\.)*")', row['point'])
                if not encoded:
                    continue
                message = json.loads(json.loads(encoded[1]))
                meta = message['host']['meta']
                memory = message['host']['mem']
                if meta.get('host_name') == host and meta.get('os') == 'linux' and meta.get('arch') and memory.get('memory_total', 0) > 0 and all(name + '=' in row['point'] for name in ['num_cpu', 'start_time', 'cpu_usage', 'mem_used_percent']):
                    return row
            return None
        object_hosts = [a['host'] + suffix for a in agents for suffix in ['', '-passive-object']]
        wait('automatic HOST inventory from active and passive stock Agents', lambda: all(compatible_host_object(h) for h in object_hosts), 120)
        result['host_objects'] = {'active': len(agents), 'passive': len(agents), 'compatible_fields_and_message': True}
        (run / 'host-object-receipts.json').write_text(json.dumps([compatible_host_object(h) for h in object_hosts], indent=2))
    result['agents'] = len(agents)
    result['receipts'] = len(records())
    result['passed'] = True
except Exception as exc:
    result.update(passed=False, error=str(exc))
    raise
finally:
    result['completed_at'] = time.strftime('%Y-%m-%dT%H:%M:%S%z')
    (run / 'result.json').write_text(json.dumps(result, indent=2))
    for container in containers:
        p = subprocess.run(['docker', 'logs', container], capture_output=True, text=True)
        (run / (container + '.log')).write_text(p.stdout + p.stderr)
    for container in reversed(containers):
        docker('rm', '-f', container, check=False)
    docker('network', 'rm', name, check=False)
    print(json.dumps({'run': str(run), 'passed': result.get('passed'), 'checks': checks, 'error': result.get('error')}, indent=2), flush=True)
