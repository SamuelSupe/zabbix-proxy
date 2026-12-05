#!/usr/bin/env python3
"""Verify the runtime image as a non-root user with a read-only root filesystem."""
import argparse,json,os,pathlib,socket,struct,subprocess,time,http.cookiejar,re,urllib.request
parser=argparse.ArgumentParser();parser.add_argument('--image',default='zabbix-proxy:wal-dev');parser.add_argument('--console',action='store_true',help='also publish through the console as UID 10001');parser.add_argument('--snmp',action='store_true',help='also collect from a real Net-SNMP daemon');args=parser.parse_args()
run=pathlib.Path('test-results/package-'+time.strftime('%Y%m%d-%H%M%S')+'-'+str(os.getpid())).resolve();run.mkdir(parents=True)
(run/'token').write_text('mock-token')
config={'host_objects':{'enabled':False},'listen':'0.0.0.0:10051','state_dir':'/state','dataway':{'url':'http://127.0.0.1:9','token_file':'/test/token'},'hosts':[{'host':'packaged','allowed_ips':['0.0.0.0/0'],'items':[{'key':'k','value_type':'uint','preprocessing':[{'type':'JAVASCRIPT','parameters':['return Number(value) + 1;']}]}]}]}
config_path='/config/proxy.json' if args.console else '/test/proxy.json'
if args.console:
    config.update(reload_mode='manual',admin='0.0.0.0:10052',console={'enabled':True,'token_file':'/test/console.token'})
    (run/'console.token').write_text('runtime-console-administrator-test-token')
if args.snmp:
    config['snmp_availability']={'unreachable_period':'4s','unreachable_delay':'1s','unavailable_delay':'2s'}
    config['hosts'][0]['snmp_interfaces']=[{'id':'snmp1','address':'127.0.0.1:1161','version':'2c','community':'package-public','retries':0}]
    config['hosts'][0]['items'].append({'key':'snmp.name','mode':'snmp','snmp_oid':'sysName.0','value_type':'text','delay':'1s','timeout':'300ms'})
    (run/'snmpd.conf').write_text('agentAddress udp:127.0.0.1:1161\nsysName PackagedSNMPDevice\nrocommunity package-public 127.0.0.1\n')
(run/'proxy.json').write_text(json.dumps(config));name='zbx-package-'+str(os.getpid())
def docker(*parts,check=True):
    p=subprocess.run(['docker',*parts],capture_output=True,text=True)
    if check and p.returncode:raise RuntimeError(p.stderr)
    return p.stdout.strip()
def status():
    result=json.loads(docker('exec',name,'zabbix-proxy','status','-config',config_path))
    if 'configuration' not in result:raise RuntimeError('service management socket is not ready')
    return result
def exact(sock,n):
    result=b''
    while len(result)<n:
        data=sock.recv(n-len(result))
        if not data:raise RuntimeError('unexpected EOF')
        result+=data
    return result
try:
    launch=['run','-d','--name',name,'--read-only','--tmpfs','/state:rw,uid=10001,gid=10001,mode=0700','-p','127.0.0.1::10051','-v',str(run)+':/test:ro']
    if args.console:
        launch+=['--tmpfs','/config:rw,uid=10001,gid=10001,mode=0700','-p','127.0.0.1::10052','--entrypoint','sh',args.image,'-c','umask 077; cp /test/proxy.json /config/proxy.json; exec zabbix-proxy run -config /config/proxy.json']
    else:launch+=[args.image,'run','-config',config_path]
    docker(*launch)
    if args.snmp:
        docker('run','-d','--name',name+'-snmp','--network','container:'+name,'-e','MIBS=','-v',str(run)+':/test:ro','zabbix-proxy-dev','snmpd','-f','-Lo','-C','-c','/test/snmpd.conf')
    for _ in range(60):
        try:status();break
        except (RuntimeError,ValueError):time.sleep(.2)
    else:raise RuntimeError('packaged service did not start; see '+str(run/'proxy.log'))
    port=int(docker('port',name,'10051/tcp').split(':')[-1])
    payload=json.dumps({'request':'agent data','host':'packaged','session':'package','data':[{'id':1,'key':'k','value':'7','clock':int(time.time())}]}).encode()
    with socket.create_connection(('127.0.0.1',port),timeout=5) as sock:
        sock.sendall(b'ZBXD\x01'+struct.pack('<II',len(payload),0)+payload)
        header=exact(sock,13);response=json.loads(exact(sock,struct.unpack('<II',header[5:])[0]))
        assert response['response']=='success',response
    for _ in range(150):
        result=status()
        if result['outbox']>=(2 if args.snmp else 1) and result['history']>=(2 if args.snmp else 1):break
        time.sleep(.2)
    else:raise RuntimeError(result)
    assert docker('exec',name,'id','-u')=='10001'
    result={'image':json.loads(docker('image','inspect',args.image))[0]['Id'],'uid':10001,'read_only_root':True,'status':result}
    if args.snmp:result['real_snmp_collection']=True
    if args.console:
        origin='http://127.0.0.1:'+docker('port',name,'10052/tcp').split(':')[-1]
        client=urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        def request(path,method='GET',body=None):
            data=json.dumps(body).encode() if body is not None else None
            r=urllib.request.Request(origin+'/console/api/'+path,data=data,method=method,headers={'Origin':origin,'Content-Type':'application/json'})
            with client.open(r,timeout=15) as response:return json.load(response)
        with client.open(origin+'/console/') as response:html=response.read().decode()
        asset=re.search(r'src="([^"]+\.js)"',html).group(1)
        with client.open(origin+asset) as response:assert response.status==200
        request('session','POST',{'token':'runtime-console-administrator-test-token'})
        draft=request('workspace')['draft'];draft['document']['hosts'][0]['items'][0]['delay']='30s'
        saved=request('workspace','PUT',{'expected':draft['revision'],'document':draft['document']})
        preview=request('preview','POST',{'expected':saved['revision']});assert preview['can_hot_reload'],preview
        request('publish','POST',{'expected':saved['revision'],'plan_hash':preview['plan_hash']})
        online=request('status');assert online['configuration']['active_revision']==2,online
        draft=request('workspace')['draft'];target=dict(online['configuration']['dataway']);target['batch']=2
        saved=request('dataway','PUT',{'expected':draft['revision'],'dataway':target,'content':'packaged-new-dataway-test-token'})
        assert 'packaged-new-dataway-test-token' not in json.dumps(saved)
        assert request('status')['configuration']['dataway']==online['configuration']['dataway']
        preview=request('preview','POST',{'expected':saved['revision']});assert preview['dataway_change']['retarget']
        try:request('publish','POST',{'expected':saved['revision'],'plan_hash':preview['plan_hash']})
        except urllib.error.HTTPError as error:assert error.code==409
        else:raise AssertionError('DataWay target change did not require confirmation')
        request('publish','POST',{'expected':saved['revision'],'plan_hash':preview['plan_hash'],'confirm_dataway':True})
        online=request('status');assert online['configuration']['active_revision']==3 and online['configuration']['dataway']['batch']==2,online
        credential=online['configuration']['dataway']['token_file']
        assert credential.startswith('/config/.console-secrets/dataway-') and docker('exec',name,'stat','-c','%a',credential)=='600'
        result['console']={'embedded_assets':True,'authenticated_publication':True,'revision':3,'writable_config_tmpfs':True,'dataway_credentials_and_hot_publish':True,'credential_mode':'0600'}
    (run/'result.json').write_text(json.dumps(result,indent=2));print(run);print(json.dumps(result,indent=2))
finally:
    p=subprocess.run(['docker','logs',name],capture_output=True,text=True);(run/'proxy.log').write_text(p.stdout+p.stderr)
    if args.snmp:docker('rm','-f',name+'-snmp',check=False)
    docker('rm','-f',name,check=False)
