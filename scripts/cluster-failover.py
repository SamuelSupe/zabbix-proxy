#!/usr/bin/env python3
"""Exercise independent WAL disks, an arbitrary HAProxy ingress and fenced promotion in OrbStack."""
import argparse
import collections
import concurrent.futures
import contextlib
import http.client
import json
import math
import os
import pathlib
import re
import secrets
import shutil
import socket
import ssl
import struct
import subprocess
import threading
import time
import urllib.request

parser = argparse.ArgumentParser()
parser.add_argument('--binary-dir', type=pathlib.Path, required=True)
parser.add_argument('--subnet', default='172.29.245.0/24')
parser.add_argument('--load-seconds', type=float, default=0, help='run four-domain load and failover instead of protocol qualification')
parser.add_argument('--clients-per-domain', type=int, default=4)
parser.add_argument('--samples-per-request', type=int, default=8)
parser.add_argument('--legacy-lb', action='store_true', help='retain the previous LB failure handling for a baseline run')
parser.add_argument('--steady-only', action='store_true', help='measure steady ACKs and skip fault injection and reconciliation')
args = parser.parse_args()
if args.steady_only and not args.load_seconds:
    parser.error('--steady-only requires --load-seconds')
if args.load_seconds and not (2 <= args.load_seconds <= 120 and 1 <= args.clients_per_domain <= 16 and 2 <= args.samples_per_request <= 64):
    parser.error('load requires 2–120 seconds, 1–16 clients per domain and 2–64 samples per request')
root = pathlib.Path(__file__).resolve().parents[1]
run = root/'test-results'/f"cluster-ha-{time.strftime('%Y%m%d-%H%M%S')}-{os.getpid()}"
run.mkdir(parents=True)
fixtures = run/'fixtures'
fixtures.mkdir()
for binname in ('zabbix-proxy', 'mock-dataway'):
    shutil.copy2(args.binary_dir/binname, fixtures/binname)
states = {node: run/f'state-{node}' for node in 'abc'}
for path in states.values():
    path.mkdir()
tag = f'zbx-ha-{os.getpid()}'
network = tag
agent_image = 'zabbix/zabbix-agent2@sha256:054154f37eab0645586430d861c5e7e2582fb0b305c380e47e939405551dba7b'
dev = 'zabbix-proxy-dev'
containers = set()
prefix = args.subnet.split('/')[0].rsplit('.', 1)[0]
addresses = {n: f'{prefix}.{i}' for n, i in zip('abclbd', (11, 12, 13, 14, 15, 16))}
phases = []
load_domains = [f'load-{i}' for i in range(4)]


def docker(*parts, check=True):
    p = subprocess.run(['docker','--context','orbstack',*map(str, parts)], capture_output=True, text=True, timeout=150)
    if check and p.returncode:
        raise RuntimeError(p.stderr.strip() or p.stdout.strip())
    return (p.stdout+p.stderr if parts[0]=='logs' else p.stdout).strip()


def launch(node, image, command, extra=(), ip=None):
    name = tag+'-'+node
    options = ['--ip', ip] if ip else []
    docker('run','-d','--name',name,'--network',network,'--network-alias',node,*options,*extra,image,*command)
    containers.add(name)
    return name


def remove(node, kill=False):
    name = tag+'-'+node
    if kill:
        docker('kill','-s','KILL',name)
    (run/f'{node}-{len(phases)}.log').write_text(docker('logs',name,check=False))
    docker('rm','-f',name)
    containers.discard(name)


def port(name, target):
    return int(docker('port',name,str(target)+'/tcp').splitlines()[0].rsplit(':',1)[1])


def wait(fn, timeout=40):
    end = time.monotonic()+timeout
    last = None
    while time.monotonic()<end:
        try:
            result = fn()
            if result:
                return result
        except (OSError, ValueError, RuntimeError, EOFError) as err:
            last = str(err)
        time.sleep(.2)
    raise RuntimeError(f'timed out: {last}')


def record(name, **details):
    phases.append(dict(name=name, **details))
    (run/'progress.json').write_text(json.dumps(phases, indent=2))
    print(name, details, flush=True)


def put(name, data):
    (fixtures/name).write_text(json.dumps(data))


def topology(node, promoted=False):
    cluster = {
        'node':node, 'listen':':10051', 'internal_listen':':10443', 'workers':4,
        'internal_tls':{'ca':'ca.crt','cert':node+'.crt','key':node+'.key'},
        'agent_tls':{'ca':'ca.crt','cert':'gateway.crt','key':'gateway.key'},
        'proxy_from':[addresses['l']+'/32'],
        'nodes':{n:f'https://{n}:10443' for n in 'abc'},
        'domains':{
            'linux':{'config':'linux.json','primary':'b' if promoted else 'a','standby':'c' if promoted else 'b','epoch':2 if promoted else 1},
            'network':{'config':'network.json','primary':'b','standby':'c','epoch':1},
        },
    }
    if args.load_seconds:
        cluster['workers'] = 64
        cluster['domains'] = {
            name: {'config':name+'.json', 'primary':('b' if promoted else 'a') if i < 2 else 'c',
                'standby':'c' if promoted and i < 2 else 'b', 'epoch':2 if promoted and i < 2 else 1}
            for i, name in enumerate(load_domains)
        }
    put(node+'.json', cluster)


def node(node_id):
    admin_ports = range(10060,10064) if args.load_seconds else (10052,10053)
    return launch(node_id, dev, ['/test/zabbix-proxy','run-cluster','-config',f'/test/{node_id}.json'],
        ['-v',f'{fixtures}:/test:ro','-v',f'{states[node_id]}:/state',
         '-p','127.0.0.1::10443',*[v for p in admin_ports for v in ('-p',f'127.0.0.1::{p}')]], addresses[node_id])


def exact(sock, n):
    data = bytearray()
    while len(data)<n:
        part = sock.recv(n-len(data))
        if not part:
            raise EOFError('connection closed before a complete Agent response')
        data.extend(part)
    return bytes(data)


def frame(request, padding=0):
    payload = b' '*padding + json.dumps(request).encode()
    return b'ZBXD\x01'+struct.pack('<II',len(payload),0)+payload


def exchange(p, request, cert=False, padding=0, timeout=10):
    with socket.create_connection(('127.0.0.1',p), timeout=timeout) as tcp:
        tcp.settimeout(timeout)
        if cert:
            context = ssl.create_default_context(cafile=str(fixtures/'ca.crt'))
            context.load_cert_chain(fixtures/'client.crt', fixtures/'client.key')
            sock = context.wrap_socket(tcp, server_hostname='gateway')
        else:
            sock = tcp
        try:
            sock.sendall(frame(request,padding))
            header = exact(sock,13)
            assert header[:5]==b'ZBXD\x01',header
            return json.loads(exact(sock,struct.unpack('<II',header[5:])[0]))
        finally:
            if cert:
                sock.close()


def checks(p, host='sample', cert=False):
    r = exchange(p, {'request':'active checks','host':host,'version':'7.4.16','variant':2}, cert)
    if r.get('response')!='success':
        raise RuntimeError(r.get('info','active checks failed'))
    return {x['key']:x for x in r.get('data',[])}


def upload(p, host, values, cert=False, legacy=False):
    return exchange(p, {'request':'agent data','host':host,'session':sessions[host],
        'version':'6.0.49' if legacy else '7.4.16','variant':1 if legacy else 2,'data':values}, cert)


def ack(r, count):
    assert r.get('response')=='success' and f'processed: {count}; failed: 0;' in r.get('info',''),r


def rejected(p, host, values):
    try:
        r = upload(p,host,values)
    except (OSError, EOFError):
        return True
    return r.get('response')!='success'


def receipts():
    p = run/'receipts.jsonl'
    return [json.loads(line) for line in p.read_text().splitlines() if line] if p.exists() else []


def has_agent2():
    return any(r['host']=='agent2' and r['path']=='/v1/write/metric' for r in receipts())


def load_and_failover(entry):
    width = args.samples_per_request
    items = {h:wait(lambda h=h:checks(entry,h)) for h in load_domains}
    stop = threading.Event()
    started = time.monotonic()
    rows = []
    failed = collections.Counter()
    lock = threading.Lock()

    def worker(host, client):
        session = secrets.token_hex(16)
        first = (client+1)*10_000_000
        while not stop.is_set():
            now = time.time_ns()
            data = []
            for offset in range(width):
                seq = first+offset
                key = 'sequence' if offset < width-1 else 'log[/tmp/load]'
                data.append(dict(id=seq,itemid=items[host][key]['itemid'],value=str(seq) if offset < width-1 else f'load-id={seq}',
                    clock=now//1_000_000_000,ns=now%1_000_000_000))
            before = time.monotonic()
            try:
                reply = exchange(entry, {'request':'agent data','host':host,'session':session,'version':'7.4.16','variant':2,'data':data},timeout=3)
                ack(reply,width)
            except (OSError, EOFError, AssertionError) as err:
                with lock:
                    failed[host,type(err).__name__] += 1
                stop.wait(.04)
                continue
            after = time.monotonic()
            with lock:
                rows.append((host,first,before-started,after-started,(after-before)*1000))
            first += width

    def queue_sizes():
        result = {}
        for i, host in enumerate(load_domains):
            owner = 'a' if i < 2 else 'c'
            try:
                p = port(tag+'-'+owner,10060+i)
                with urllib.request.urlopen(f'http://127.0.0.1:{p}/metrics',timeout=2) as f:
                    result[host] = {k:int(v) for k,v in re.findall(r'^zabbix_proxy_(inbox|outbox|history|wal_sequence) (\d+)$',f.read().decode(),re.M)}
            except OSError:
                result[host] = None
        return result

    def summarize(selected, duration):
        stats = {}
        for host in (*load_domains, 'all'):
            latencies = sorted(r[4] for r in selected if host == 'all' or r[0] == host)
            stats[host] = {'acks':len(latencies),'samples_per_second':round(len(latencies)*width/duration,1),
                'latency_ms':{f'p{p}':round(latencies[math.ceil(len(latencies)*p/100)-1],2) for p in (50,95,99)} if latencies else {}}
        return stats

    def start_sink():
        launch('dataway',dev,['/test/mock-dataway','-listen',':8080','-output','/out/receipts.jsonl','-drop-response-first','1'],
            ['-v',f'{fixtures}:/test:ro','-v',f'{run}:/out'])

    start_sink()
    boundaries = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=len(load_domains)*args.clients_per_domain) as pool:
        jobs = [pool.submit(worker,h,i) for h in load_domains for i in range(args.clients_per_domain)]
        try:
            stop.wait(2)
            warm = time.monotonic()-started
            stop.wait(args.load_seconds)
            steady_end = time.monotonic()-started
            with lock:
                steady = summarize([r for r in rows if r[2]>=warm and r[3]<=steady_end], steady_end-warm)
            assert all(steady[h]['acks'] for h in load_domains),steady
            queues = queue_sizes()
            record('four domains under concurrent load', steady=steady, queues=queues)
            if args.steady_only:
                (run/'result.json').write_text(json.dumps({'mode':'steady-only','clients_per_domain':args.clients_per_domain,
                    'samples_per_request':width,'steady_seconds':args.load_seconds,'phases':phases},indent=2))
                print(run, flush=True)
                return
            remove('dataway')
            sink_offline = time.monotonic()-started
            stop.wait(.75)
            with lock:
                assert any(r[0] in load_domains[:2] and r[2]>=sink_offline for r in rows), 'no affected-domain ACK while DataWay was offline'
            boundaries['kill'] = time.monotonic()-started
            remove('a',kill=True)
            states['a'].rename(run/'original-primary-offline')
            boundaries['original_removed'] = time.monotonic()-started
            # Keep the surviving domains under load through one client retry.
            stop.wait(5)
            boundaries['restart'] = time.monotonic()-started
            remove('b')
            remove('c')
            boundaries['copy_start'] = time.monotonic()-started
            for host in load_domains[:2]:
                shutil.copytree(states['b']/host,states['c']/host,ignore=shutil.ignore_patterns('control.sock'))
            boundaries['copy_end'] = time.monotonic()-started
            for n in 'bc':
                topology(n,promoted=True)
                node(n)
            boundaries['containers_started'] = time.monotonic()-started
            def all_resumed():
                with lock:
                    return all(any(r[0]==h and r[2]>=boundaries['copy_end'] for r in rows) for h in load_domains)
            wait(all_resumed,45)
            stop.wait(2)
        finally:
            stop.set()
            for job in jobs:
                job.result()
    start_sink()

    healthy = [sum(r[0]==h and boundaries['original_removed'] <= r[3] < boundaries['restart'] for r in rows) for h in load_domains[2:]]
    assert not any(r[0] in load_domains[:2] and boundaries['original_removed'] <= r[2] and r[3] < boundaries['restart'] for r in rows)
    resume = {h:round(min(r[3] for r in rows if r[0]==h and r[2]>=boundaries['copy_end'])-boundaries['kill'],3) for h in load_domains}
    record('loaded failover resumed every domain', seconds_to_ack=resume, boundaries=boundaries, healthy_acks_while_old_primary_offline=healthy)

    expected = {(host,'log' if off==width-1 else 'metric',first+off) for host,first,*_ in rows for off in range(width)}
    with (run/'acks.jsonl').open('w') as ledger:
        for host,first,before,after,latency in rows:
            ledger.write(json.dumps(dict(host=host,first=first,count=width,started=before,ack=after,ms=latency))+'\n')
    observed = collections.Counter()
    with (run/'receipts.jsonl').open() as receipt_file:
        def reconciled():
            while True:
                offset = receipt_file.tell()
                line = receipt_file.readline()
                if not line.endswith('\n'):
                    receipt_file.seek(offset)
                    break
                receipt = json.loads(line)
                host = receipt['host']
                if receipt['path']=='/v1/write/logging':
                    kind = 'log'
                    match = re.search(r'load-id=(\d+)', receipt['point'])
                    value = int(match.group(1)) if match else None
                else:
                    kind = 'metric'
                    value = receipt.get('uint_fields',{}).get('sequence')
                if host in items and value is not None:
                    observed[host,kind,value] += 1
            return expected <= observed.keys()
        drain = time.monotonic()
        try:
            wait(reconciled,240)
        finally:
            missing = sorted(expected-observed.keys())
            record('acknowledged sample reconciliation', acknowledged=len(expected), missing=len(missing),
                missing_examples=missing[:20], downstream_duplicates=sum(max(0,observed[key]-1) for key in expected),
                drain_seconds=round(time.monotonic()-drain,3), attempts_without_success={h:{kind:n for (host,kind),n in failed.items() if host==h} for h in load_domains})
    if not args.legacy_lb:
        assert all(healthy), healthy
    (run/'result.json').write_text(json.dumps({'passed':True,'phases':phases,'clients_per_domain':args.clients_per_domain,
        'samples_per_request':width,'steady_seconds':args.load_seconds,'legacy_lb':args.legacy_lb},indent=2))
    print(run, flush=True)


try:
    if not args.load_seconds and not docker('image','inspect',agent_image,check=False):
        docker('pull',agent_image)
    docker('network','create','--subnet',args.subnet,network)
    certs = r'''
set -eu
openssl req -x509 -newkey rsa:2048 -nodes -keyout /test/ca.key -out /test/ca.crt -days 2 -subj /CN=zbx-ha-ca \
  -addext 'basicConstraints=critical,CA:TRUE' -addext 'keyUsage=critical,keyCertSign,cRLSign'
for id in a b c gateway client; do
  openssl req -newkey rsa:2048 -nodes -keyout /test/$id.key -out /test/$id.csr -subj /CN=$id
  printf 'subjectAltName=DNS:%s\nextendedKeyUsage=serverAuth,clientAuth\n' "$id" >/tmp/ext
  openssl x509 -req -in /test/$id.csr -CA /test/ca.crt -CAkey /test/ca.key -CAcreateserial -days 2 -extfile /tmp/ext -out /test/$id.crt
done
'''
    docker('run','--rm','--network','none','-v',f'{fixtures}:/test',dev,'sh','-ec',certs)
    (fixtures/'token').write_text('local-test-token\n')
    (fixtures/'agent.psk').write_text(secrets.token_hex(32)+'\n')
    (fixtures/'invalid.psk').write_text('invalid hex key\n')
    os.mkfifo(fixtures/'blocked.psk', 0o600)
    item = lambda key, kind='uint': {'key':key,'mode':'active','value_type':kind,'delay':'2s'}
    base = {'host_objects':{'enabled':False},'dataway':{'url':'http://dataway:8080','token_file':'/test/token','batch':20},
        'tls':{'ca':'/test/ca.crt','cert':'/test/gateway.crt','key':'/test/gateway.key'}}
    put('linux.json', {**base,'admin':'0.0.0.0:10052','state_dir':'/state/linux','hosts':[
        {'host':'sample','allowed_ips':['0.0.0.0/0'],'items':[item('sensor'),item('log[/tmp/fixture]','log')],
         'triggers':[{'id':'high','name':'High sensor','expression':'last(//sensor)>10','severity':2}]},
        {'host':'sample-cert','transport':'cert','issuer':'CN=zbx-ha-ca','subject':'CN=client','items':[item('sensor')]},
        {'host':'agent2','transport':'psk','psk_identity':'fixture-agent','psk_file':'/test/agent.psk','items':[item('system.uptime')]},
        {'host':'bad-psk','transport':'psk','psk_identity':'invalid-agent','psk_file':'/test/invalid.psk','items':[item('sensor')]},
        {'host':'fifo-psk','transport':'psk','psk_identity':'fifo-agent','psk_file':'/test/blocked.psk','items':[item('sensor')]},
        {'host':'delta','allowed_ips':['0.0.0.0/0'],'items':[
            {**item('counter'),'preprocessing':[{'type':'SIMPLE_CHANGE'}]}]},
    ]})
    put('network.json', {**base,'admin':'0.0.0.0:10053','state_dir':'/state/network','max_frame':1024,
        'hosts':[{'host':'other','allowed_ips':['0.0.0.0/0'],'items':[item('sensor')]}]})
    if args.load_seconds:
        for i, name in enumerate(load_domains):
            put(name+'.json',{**base,'admin':f'0.0.0.0:{10060+i}','state_dir':f'/state/{name}',
                'dataway':{**base['dataway'],'batch':256},
                'hosts':[{'host':name,'allowed_ips':['0.0.0.0/0'],'items':[item('sequence'),item('log[/tmp/load]','log')]}]})
    for n in 'abc':
        topology(n)
        node(n)
    # Separate test frontends prove each node can receive connections. The
    # production frontend uses the same backend configuration with round-robin.
    frontends = {10051:'any_node', 10061:'only_a', 10062:'only_b', 10063:'only_c'}
    lb = 'global\n  maxconn 256\ndefaults\n  mode tcp\n  timeout connect 2s\n  timeout client 15s\n  timeout server 15s\n'
    for p, backend in frontends.items():
        lb += f'frontend on_{p}\n  bind :{p}\n  default_backend {backend}\n'
        nodes = 'abc' if backend=='any_node' else backend[-1]
        lb += f'backend {backend}\n  balance roundrobin\n'
        if not args.legacy_lb:
            lb += '  option redispatch 1\n  default-server fall 2 rise 1 on-marked-down shutdown-sessions\n'
        lb += ''.join(f'  server {n} {addresses[n]}:10051 check inter 500ms send-proxy\n' for n in nodes)
    (fixtures/'haproxy.cfg').write_text(lb)
    proxy = launch('lb','haproxy:3.0-alpine',[],
        ['-v',f'{fixtures}/haproxy.cfg:/usr/local/etc/haproxy/haproxy.cfg:ro']+
        [v for p in frontends for v in ('-p',f'127.0.0.1::{p}')], addresses['l'])
    entry, a, b, c = (port(proxy,p) for p in frontends)
    if args.load_seconds:
        load_and_failover(entry)
        raise SystemExit(0)
    sessions = {h:secrets.token_hex(16) for h in ('sample','sample-cert','other','delta')}
    active = [wait(lambda p=p:checks(p)) for p in (a,b,c)]
    assert active[0]==active[1]==active[2],active
    item_id, log_id = active[0]['sensor']['itemid'],active[0]['log[/tmp/fixture]']['itemid']
    record('three independent ingresses returned the same active configuration', item_id=item_id)
    now = int(time.time())-10
    def value(id, text, itemid=item_id, **fields):
        return dict(id=id,itemid=itemid,value=str(text),clock=now+id,ns=id,**fields)
    first, second = value(1,5),value(2,25)
    log = value(3,'replicated log before failure',log_id,lastlogsize=345,mtime=now,source='fixture')
    ack(upload(a,'sample',[first]),1)
    ack(upload(b,'sample',[second]),1)
    ack(upload(c,'sample',[log]),1)
    ack(upload(entry,'sample',[first,second,log]),3)
    cert_active = wait(lambda:checks(c,'sample-cert',True))
    ack(upload(c,'sample-cert',[value(1,71,cert_active['sensor']['itemid'])],cert=True),1)
    assert exchange(c,{'request':'active checks','host':'sample','version':'7.4.16'},cert=True)['response']=='failed'
    other = wait(lambda:checks(c,'other'))
    ack(upload(c,'other',[dict(id=1,host='other',key='sensor',value='801',clock=now,ns=1)],legacy=True),1)
    docker('pause',tag+'-a')
    try:
        with contextlib.ExitStack() as burst:
            request = frame({'request':'active checks','host':'sample','version':'7.4.16'})
            for _ in range(4):
                tcp = burst.enter_context(socket.create_connection(('127.0.0.1',c),timeout=1))
                tcp.sendall(request)
            time.sleep(.3)  # The stalled relays still hold their dispatch slots.
            start = time.monotonic()
            ack(upload(c,'other',[dict(id=3,host='other',key='sensor',value='803',clock=now+2,ns=3)],legacy=True),1)
            elapsed = time.monotonic()-start
            assert elapsed < 2, elapsed
    finally:
        docker('unpause',tag+'-a')
    record('healthy domain accepted through the same ingress under a stalled-domain burst', elapsed_ms=round(elapsed*1000))
    padded = {'request':'active checks','host':'other','version':'7.4.16'}
    for port_number in (b,c):
        assert exchange(port_number,padded,padding=1024)['response']=='failed', 'oversized frame was accepted'
    record('local and forwarded ingress enforce the original Agent frame size')
    delta_id = wait(lambda:checks(a,'delta'))['counter']['itemid']
    def delta_admitted():
        reply = upload(c,'delta',[value(1,10,delta_id)])
        if reply.get('info')=='domain ingress busy':
            return False  # The earlier burst can still be releasing its slots.
        ack(reply,1)
        return True
    wait(delta_admitted)
    agent = launch('agent2',agent_image,[],
        ['-v',f'{fixtures}/agent.psk:/var/lib/zabbix/agent.psk:ro',
         '-e','ZBX_SERVER_HOST=lb','-e','ZBX_HOSTNAME=agent2',
         '-e','ZBX_REFRESHACTIVECHECKS=1','-e','ZBX_BUFFERSEND=1',
         '-e','ZBX_TLSCONNECT=psk','-e','ZBX_TLSPSKIDENTITY=fixture-agent','-e','ZBX_TLSPSKFILE=/var/lib/zabbix/agent.psk'])
    primary_admin = port(tag+'-a',10052)
    def drained():
        with urllib.request.urlopen(f'http://127.0.0.1:{primary_admin}/metrics',timeout=2) as f:
            metrics = dict(re.findall(r'^zabbix_proxy_(\w+) (\d+)$',f.read().decode(),re.M))
            return metrics.get('inbox')=='0' and int(metrics.get('outbox','0'))>=5
    wait(drained)
    record('agent ACKs received before primary loss', distinct_sample_ids=[1,2,3], log_cursor=345)
    docker('pause',tag+'-b')
    try:
        assert rejected(c,'sample',[value(90,55)]), 'primary acknowledged a new value while standby was unavailable'
    finally:
        docker('unpause',tag+'-b')
    wait(lambda:checks(a))
    record('live primary refused a new ACK while its standby was paused')
    ack(upload(c,'delta',[value(2,35,delta_id)]),1)
    wait(drained)
    remove('a',kill=True)
    states['a'].rename(run/'original-primary-offline')
    assert rejected(c,'sample',[value(4,99)])
    ack(upload(c,'other',[dict(id=2,host='other',key='sensor',value='802',clock=now+1,ns=2)],legacy=True),1)
    record('primary killed and original disk removed from service', unaffected_domain='network')
    remove('b')
    remove('c')
    shutil.copytree(states['b']/'linux',states['c']/'linux')
    stale = json.loads((fixtures/'linux.json').read_text())
    stale['hosts'][0]['items'] = [item('local.old')]
    del stale['hosts'][0]['triggers']
    put('linux.json',stale)
    for n in 'bc':
        topology(n,promoted=True)
    node('b')
    assert rejected(b,'sample',[value(4,99)])
    record('promotion withheld success until a new synchronous standby was available')
    node('c')
    resumed = wait(lambda:checks(c))
    wait(lambda:checks(b))
    assert resumed['sensor']['itemid']==item_id and resumed['log[/tmp/fixture]']['lastlogsize']==345,resumed
    # Use the valid new primary certificate with a stale epoch. The receiver
    # must reject it independently of the mTLS peer identity.
    context = ssl.create_default_context(cafile=str(fixtures/'ca.crt'))
    context.load_cert_chain(fixtures/'b.crt', fixtures/'b.key')
    peer_port = port(tag+'-c',10443)
    with socket.create_connection(('127.0.0.1',peer_port),timeout=5) as tcp:
        with context.wrap_socket(tcp,server_hostname='c') as peer:
            body = json.dumps({'Assignment':{'domain':'linux','epoch':1,'primary':'a','standby':'b'},
                'Sequence':1,'Previous':'stale','Tx':{}}).encode()
            peer.sendall(f'POST /domains/linux/wal HTTP/1.1\r\nHost: c\r\nContent-Length: {len(body)}\r\nConnection: close\r\n\r\n'.encode()+body)
            assert b'409' in exact(peer,12),'stale epoch was not rejected'
    ack(upload(c,'sample',[first,second,log]),3)
    ack(upload(b,'sample',[value(4,0)]),1)
    record('standby promoted with preserved cursor and deduplication', item_id=item_id, log_cursor=345, stale_local_yaml_ignored=True)
    launch('dataway',dev,['/test/mock-dataway','-listen',':8080','-output','/out/receipts.jsonl','-drop-response-first','1'],
        ['-v',f'{fixtures}:/test:ro','-v',f'{run}:/out'])

    def delivered():
        rows = receipts()
        values = collections.Counter()
        problems, recovered = set(),set()
        seen_log = False
        for row in rows:
            point = row['point']
            if row['host']=='sample':
                if row['path']=='/v1/write/metric':
                    value = row.get('uint_fields',{}).get('sensor')
                    if value is not None:
                        values[value]+=1
                if row['path']=='/v1/write/logging':
                    seen_log |= 'replicated log before failure' in point
                if row['event_kind'] in ('trigger_problem','trigger_recovery'):
                    fault = re.search(r'df_fault_id=([^, ]+)',point)
                    if fault:
                        (problems if row['event_kind']=='trigger_problem' else recovered).add(fault.group(1))
        certificate = any(r['host']=='sample-cert' and r.get('uint_fields',{}).get('sensor')==71 for r in rows)
        unaffected = all(any(r['host']=='other' and r.get('uint_fields',{}).get('sensor')==n for r in rows) for n in (801,802,803))
        if all(values[n] for n in (0,5,25)) and seen_log and problems and problems==recovered and certificate and unaffected:
            assert 99 not in values,values
            return {'values':dict(values),'problem_recovery_pairs':len(problems),'log':seen_log}

    data = wait(delivered,65)
    wait(has_agent2,70)
    assert any(r['host']=='delta' and r['item_key']=='counter' and r.get('uint_fields',{}).get('counter')==25
        for r in receipts()), 'difference preprocessing lost its baseline after a transient standby outage'
    record('difference preprocessing retained its baseline after standby reconnect', delta=25)
    record('mock DataWay recovered every acknowledged sample and correlated problem/recovery', **data,
        real_agent2_psk=True, malformed_psk_isolated=True, fifo_psk_isolated=True)
    (run/'result.json').write_text(json.dumps({'passed':True,'phases':phases,'real_agent_image':agent_image,
        'haproxy_image':json.loads(docker('image','inspect','haproxy:3.0-alpine'))[0]['RepoDigests']},indent=2))
    print(run, flush=True)
finally:
    for name in sorted(containers):
        (run/(name+'.log')).write_text(docker('logs',name,check=False))
        docker('rm','-f',name,check=False)
    docker('network','rm',network,check=False)
