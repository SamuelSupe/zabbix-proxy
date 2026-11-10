#!/usr/bin/env python3
"""Exercise lost Agent ACK, SIGKILL, downstream outage and lost DataWay response."""
import argparse, hashlib, json, os, pathlib, shutil, socket, struct, subprocess, time
parser=argparse.ArgumentParser(description=__doc__)
parser.add_argument('--subnet',default='172.29.241.0/24')
parser.add_argument('--binary-dir',type=pathlib.Path,help='directory containing the exact binaries to qualify')
parser.add_argument('--upgrade-from',type=pathlib.Path,help='previous proxy executable used to create the state before restarting')
args=parser.parse_args()
root=pathlib.Path(__file__).resolve().parents[1]
run=root/'test-results'/('wal-'+time.strftime('%Y%m%d-%H%M%S'));run.mkdir(parents=True)
for binary in ['zabbix-proxy','mock-dataway']:shutil.copy2((args.binary_dir or root/'bin')/binary,run/binary)
previous_sha=None
if args.upgrade_from:
    previous_sha=hashlib.sha256(args.upgrade_from.read_bytes()).hexdigest()
    (run/'zabbix-proxy').rename(run/'zabbix-proxy-next')
    shutil.copy2(args.upgrade_from,run/'zabbix-proxy')
name='zbx-wal-'+str(os.getpid());containers=[]
def docker(*args,check=True):
    p=subprocess.run(['docker',*map(str,args)],capture_output=True,text=True)
    if check and p.returncode:raise RuntimeError(p.stderr)
    return p.stdout.strip()
def launch(kind,command,port=False):
    container=name+'-'+kind
    args=['run','-d','--name',container,'--network',name,'--network-alias',kind,'-v',str(root)+':/src','-v',str(run)+':/test']
    if port:args+=['-p','127.0.0.1::10051']
    docker(*args,'zabbix-proxy-dev',*command);containers.append(container);return container
def wait_for(fn,seconds=45):
    deadline=time.time()+seconds;last=None
    while time.time()<deadline:
        try:
            result=fn()
            if result:return result
        except (OSError,RuntimeError,ValueError) as exc:last=exc
        time.sleep(.3)
    raise RuntimeError('condition timed out: '+str(last))
def status():
    result=json.loads(docker('exec',proxy,'/test/zabbix-proxy','status','-config','/test/proxy.json'))
    if 'configuration' not in result:raise RuntimeError('service management socket is not ready')
    return result
def exact(sock,n):
    result=b''
    while len(result)<n:
        data=sock.recv(n-len(result))
        if not data:raise RuntimeError('unexpected EOF')
        result+=data
    return result
def send(discard_ack=False,values=None):
    packet={'request':'agent data','host':'wal-host','session':'replay-session','version':'7.4.0','data':[
        {'id':1,'key':'number','clock':1700000000,'value':'7'},
        {'id':2,'key':'text','clock':1700000000,'value':'log survives restart','lastlogsize':99}]}
    if values is not None:packet['data']=values
    payload=json.dumps(packet).encode()
    with socket.create_connection(('127.0.0.1',port),timeout=5) as sock:
        sock.sendall(b'ZBXD\x01'+struct.pack('<II',len(payload),0)+payload)
        header=exact(sock,13);size=struct.unpack('<II',header[5:])[0]
        ack=json.loads(exact(sock,size))
        if discard_ack:assert ack['response']=='success',ack
        # The producer deliberately forgets the successful ACK, equivalent to
        # losing the response, and will retry this identical session/value batch.
        if not discard_ack:return ack
try:
    docker('network','create','--subnet',args.subnet,name)
    (run/'token').write_text('mock-token\n')
    config={'host_objects':{'enabled':False},'listen':'0.0.0.0:10051','admin':'127.0.0.1:10052','state_dir':'/test/state','max_pending':3,'dataway':{'url':'http://dataway:8080','token_file':'/test/token','batch':100},'hosts':[{'host':'wal-host','transport':'unencrypted','allowed_ips':['0.0.0.0/0'],'items':[{'key':'number','value_type':'uint'},{'key':'text','value_type':'text'}]}]}
    (run/'proxy.json').write_text(json.dumps(config))
    proxy=launch('proxy',['/test/zabbix-proxy','run','-config','/test/proxy.json'],True)
    wait_for(status);port=int(wait_for(lambda:docker('port',proxy,'10051/tcp')).split(':')[-1])
    send(True);wait_for(lambda:status()['outbox']==2)
    docker('kill','--signal','KILL',proxy)
    if args.upgrade_from:
        (run/'zabbix-proxy-next').replace(run/'zabbix-proxy')
    docker('start',proxy)
    wait_for(status);port=int(wait_for(lambda:docker('port',proxy,'10051/tcp')).split(':')[-1])
    ack=send();assert 'processed: 2; failed: 0' in ack['info'],ack
    before=status();assert before['inbox']==0 and before['outbox']==2,before
    overflow=[{'id':3,'key':'number','clock':1700000001,'value':'8'},{'id':4,'key':'text','clock':1700000001,'value':'retry after capacity returns'}]
    denied=send(values=overflow);assert denied['response']=='failed',denied
    saturated=status();assert saturated['inbox']==0 and saturated['outbox']==2 and saturated['history']==before['history'],saturated
    # The local mutation command must work without opening a second WAL writer.
    docker('exec',proxy,'/test/zabbix-proxy','replay-failed','-config','/test/proxy.json')
    launch('dataway',['/test/mock-dataway','-output','/test/receipts.jsonl','-drop-response-first','2'])
    wait_for(lambda:status()['outbox']==0,90)
    records=[json.loads(line) for line in (run/'receipts.jsonl').read_text().splitlines()]
    for key in ['number','text']:
        points=[r['point'] for r in records if r['item_key']==key]
        assert len(points)>=2,(key,points)
        assert len(set(points))==1,('retry changed data/event identity',key,points)
    assert {r['path'] for r in records}=={'/v1/write/metric','/v1/write/keyevent'}
    retry=send(values=overflow);assert retry['response']=='success' and 'processed: 2; failed: 0' in retry['info'],retry
    wait_for(lambda:status()['history']==before['history']+2 and status()['inbox']==0 and status()['outbox']==0,60)
    recovered=[json.loads(line) for line in (run/'receipts.jsonl').read_text().splitlines()]
    assert len(recovered)>=len(records)+2,recovered
    result={'gateway_sha256':hashlib.sha256((run/'zabbix-proxy').read_bytes()).hexdigest(),'ack_retry':ack,'after_restart':before,'after_delivery':status(),'receipts':len(recovered),'stable_retry_payloads':True,'capacity':{'limit':3,'saturated':saturated,'denied':denied,'retry':retry,'whole_batch_preserved':True}}
    if previous_sha:
        result['upgrade_from_sha256']=previous_sha
    (run/'result.json').write_text(json.dumps(result,indent=2));print(run);print(json.dumps(result,indent=2))
finally:
    for container in containers:
        p=subprocess.run(['docker','logs',container],capture_output=True,text=True)
        (run/(container+'.log')).write_text(p.stdout+p.stderr)
    for container in reversed(containers):docker('rm','-f',container,check=False)
    docker('network','rm',name,check=False)
