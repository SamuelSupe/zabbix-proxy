#!/usr/bin/env python3
"""Run real Linux Agents against the gateway and a durable mock DataWay."""
import argparse, hashlib, json, os, pathlib, secrets, shutil, subprocess, time
parser=argparse.ArgumentParser()
parser.add_argument('--directional',action='store_true',help='use different active and passive TLS modes')
parser.add_argument('--semantics',action='store_true',help='also verify gateway dependent and calculated outputs')
parser.add_argument('--subnet',default='172.29.240.0/24')
parser.add_argument('--seconds',type=int,default=90)
parser.add_argument('--versions',default='6.0,7.0,7.4')
parser.add_argument('--variants',default='agent,agent2')
parser.add_argument('--modes',default='unencrypted,psk,cert')
parser.add_argument('--tls13',action='store_true',help='require real Agent logs to show TLS 1.3 PSK in both directions')
parser.add_argument('--psk13-suite',default='TLS_AES_128_GCM_SHA256')
parser.add_argument('--binary-dir',type=pathlib.Path,help='directory containing the exact binaries to qualify')
parser.add_argument('--image-manifest',type=pathlib.Path,help='reuse Agent image digests from an earlier result.json')
args=parser.parse_args()
if args.directional and args.tls13:parser.error('--directional and --tls13 must be qualified separately')
root=pathlib.Path(__file__).resolve().parents[1]
pinned=json.loads(args.image_manifest.read_text())['images'] if args.image_manifest else None
run=root/'test-results'/('matrix-'+time.strftime('%Y%m%d-%H%M%S')+'-'+str(os.getpid()))
run.mkdir(parents=True)
for binary in ['zabbix-proxy','mock-dataway']:shutil.copy2((args.binary_dir or root/'bin')/binary,run/binary)
name='zbx-it-'+str(os.getpid()); network=name
containers=[]
def docker(*parts,check=True):
    r=subprocess.run(['docker',*map(str,parts)],capture_output=True,text=True)
    if check and r.returncode:raise RuntimeError(r.stderr.strip())
    return r.stdout.strip()
def launch(suffix,image,command,env=(),mount=True,entrypoint=None):
    container=name+'-'+suffix
    cmd=['run','-d','--name',container,'--network',network,'--network-alias',suffix]
    if mount:cmd+=['-v',str(run)+':/test']
    for e in env:cmd+=['-e',e]
    if entrypoint:cmd+=['--entrypoint',entrypoint]
    cmd += [image,*command]
    docker(*cmd);containers.append(container);return container
try:
    docker('network','create','--internal','--subnet',args.subnet,network)
    cert_script='''set -eu
openssl req -x509 -newkey rsa:2048 -nodes -keyout /test/ca.key -out /test/ca.crt -days 2 -subj /CN=test-ca
for target in proxy agent; do
openssl req -newkey rsa:2048 -nodes -keyout /test/$target.key -out /test/$target.csr -subj /CN=$target
openssl x509 -req -in /test/$target.csr -CA /test/ca.crt -CAkey /test/ca.key -CAcreateserial -out /test/$target.crt -days 2
done
chmod 644 /test/agent.key /test/proxy.key
'''
    docker('run','--rm','-v',str(run)+':/test','zabbix-proxy-dev','sh','-c',cert_script)
    (run/'token').write_text('mock-token\n')
    psk=secrets.token_hex(32);(run/'agent.psk').write_text(psk+'\n')
    hosts=[];agents=[];images={}
    for version in args.versions.split(','):
        for variant in args.variants.split(','):
            tag=f'zabbix/zabbix-{variant}:alpine-{version}-latest'
            images[tag]=pinned[tag] if pinned is not None else json.loads(docker('image','inspect',tag))[0]['RepoDigests']
            image=images[tag][0]
            # Pull before the gateway starts polling, so a cold image cache cannot
            # put an unstarted Agent into the production availability backoff.
            if not docker('image','inspect',image,check=False):
                docker('pull',image)
            for mode in args.modes.split(','):
                host=f'{variant}-{version.replace(".","-")}-{mode}'
                entry={'host':host,'transport':mode,'address':host+':10050','allowed_ips':['0.0.0.0/0'],'items':[
                    {'key':'system.uptime','mode':'active','value_type':'uint','delay':'2s'},
                    {'key':'agent.version','mode':'active','value_type':'text','delay':'2s'},
                    {'key':'agent.ping','mode':'passive','value_type':'uint','delay':'2s'}]}
                if args.semantics:
                    entry['items'] += [
                        {'key':'gateway.uptime_double','mode':'dependent','master':'system.uptime','value_type':'uint','preprocessing':[{'type':'MULTIPLIER','parameters':['2']}]},
                        {'key':'gateway.uptime_plus','mode':'calculated','formula':'last(//system.uptime)+1','value_type':'uint','delay':'2s'}]
                if args.directional:
                    entry['tls_connect']={'unencrypted':'psk','psk':'cert','cert':'unencrypted'}[mode]
                    entry['tls_accept']=[mode]
                if mode=='psk' or entry.get('tls_connect')=='psk':entry.update(psk_identity='matrix-key',psk_file='/test/agent.psk')
                if mode=='cert' or entry.get('tls_connect')=='cert':entry.update(subject='CN=agent',issuer='CN=test-ca')
                hosts.append(entry);agents.append((host,image,mode))
    cfg={'host_objects':{'enabled':False},'listen':'0.0.0.0:10051','admin':'0.0.0.0:10052','state_dir':'/test/state','workers':32,'tls':{'ca':'/test/ca.crt','cert':'/test/proxy.crt','key':'/test/proxy.key'},'dataway':{'url':'http://dataway:8080','token_file':'/test/token','batch':100},'hosts':hosts}
    (run/'proxy.json').write_text(json.dumps(cfg))
    def gateway_launch(suffix,cmd):
        container=name+'-'+suffix
        docker('run','-d','--name',container,'--network',network,'--network-alias',suffix,'-v',str(root)+':/src','-v',str(run)+':/test','zabbix-proxy-dev',*cmd)
        containers.append(container);return container
    gateway_launch('dataway',['/test/mock-dataway','-output','/test/receipts.jsonl','-fail-first','2'])
    gateway_launch('proxy',['/test/zabbix-proxy','run','-config','/test/proxy.json'])
    for host,image,mode in agents:
        passive={'unencrypted':'psk','psk':'cert','cert':'unencrypted'}[mode] if args.directional else mode
        env=['ZBX_HOSTNAME='+host,'ZBX_SERVER_HOST=proxy','ZBX_REFRESHACTIVECHECKS=60','ZBX_BUFFERSEND=1','ZBX_TLSCONNECT='+mode,'ZBX_TLSACCEPT='+passive]
        if mode=='psk' or passive=='psk':
            env+=['ZBX_TLSPSKIDENTITY=matrix-key','ZBX_TLSPSKFILE=/test/agent.psk']
            if args.tls13:env+=['ZBX_DEBUGLEVEL=4','ZBX_TLSCIPHERPSK13='+args.psk13_suite]
        if mode=='cert' or passive=='cert':env+=['ZBX_TLSCAFILE=/test/ca.crt','ZBX_TLSCERTFILE=/test/agent.crt','ZBX_TLSKEYFILE=/test/agent.key','ZBX_TLSSERVERCERTSUBJECT=CN=proxy']
        if mode=='psk' and args.tls13:
            binary='/usr/sbin/zabbix_'+('agent2' if host.startswith('agent2-') else 'agentd')
            lines=['LogType=console','DebugLevel=4','Server=proxy','ServerActive=proxy',
                'Hostname='+host,'PidFile=/tmp/agent.pid','RefreshActiveChecks=60','BufferSend=1',
                'TLSConnect=psk','TLSAccept=psk','TLSPSKIdentity=matrix-key','TLSPSKFile=/test/agent.psk']
            # Agent 2 6.0 rejects this option; its default negotiates ChaCha20.
            if host!='agent2-6-0-psk':lines+=['TLSCipherPSK13='+args.psk13_suite]
            (run/(host+'.conf')).write_text('\n'.join(lines)+'\n')
            launch(host,image,['-f','-c','/test/'+host+'.conf'],entrypoint=binary)
        else:launch(host,image,[],env)
    print('RUNNING',run,flush=True)
    deadline=time.time()+args.seconds
    expected={(h['host'],item['key']) for h in hosts for item in h['items']}
    found=set()
    while time.time()<deadline:
        time.sleep(2)
        f=run/'receipts.jsonl'
        if f.exists():
            records=[json.loads(line) for line in f.read_text().splitlines(keepends=True) if line.endswith('\n')]
            found={(v['host'],v['item_key']) for v in records
                   if v['item_key'] in v.get('uint_fields',{}) or v['event_kind']=='value'}
            if expected<=found:break
    missing=sorted(expected-found)
    result={'gateway_sha256':hashlib.sha256((run/'zabbix-proxy').read_bytes()).hexdigest(),'images':images,'directional':args.directional,'expected':len(expected),'observed':len(expected&found),'missing':missing}
    if args.tls13:
        result['tls13_missing']=[]
        result['psk13_suite']=args.psk13_suite
        result['tls13_logs']={}
        result['tls13_suite_constraints']={}
        for host,image,mode in agents:
            if mode=='psk':
                logs=docker('logs',name+'-'+host)
                evidence=[line for line in logs.splitlines() if 'established' in line and 'TLSv' in line]
                result['tls13_logs'][host]=evidence
                suite=args.psk13_suite
                if host=='agent2-6-0-psk':
                    suite='TLS_CHACHA20_POLY1305_SHA256'
                    result['tls13_suite_constraints'][host]='Agent 2 6.0 has no TLSCipherPSK13 option; verified its default '+suite
                if not evidence or any('TLSv1.3 '+suite not in line for line in evidence):
                    result['tls13_missing'].append(host+': protocol or cipher not proven')
                if host.startswith('agent-') and not all(any('zbx_tls_'+direction+'()' in line for line in evidence) for direction in ['accept','connect']):
                    result['tls13_missing'].append(host+': direction missing')
    (run/'result.json').write_text(json.dumps(result,indent=2))
    print(json.dumps({key:value for key,value in result.items() if key!='tls13_logs'},indent=2),flush=True)
    if missing:raise RuntimeError('missing Agent observations')
    if result.get('tls13_missing'):raise RuntimeError('TLS 1.3 PSK negotiation evidence missing')
finally:
    for container in containers:
        logs=subprocess.run(['docker','logs',container],capture_output=True,text=True)
        (run/(container+'.log')).write_text(logs.stdout+logs.stderr)
    for container in reversed(containers):docker('rm','-f',container,check=False)
    docker('network','rm',network,check=False)
