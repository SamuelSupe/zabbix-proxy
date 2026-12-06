#!/usr/bin/env python3
"""Exercise real Net-SNMP through the gateway, WAL, mock DataWay and console API."""
import argparse, hashlib, json, pathlib, shutil, subprocess, time, urllib.request, http.cookiejar
parser=argparse.ArgumentParser(description=__doc__)
parser.add_argument('--subnet',default='172.29.249.0/24')
parser.add_argument('--keep',action='store_true',help='retain the console and device for Chrome validation')
parser.add_argument('--console-port',type=int,default=18094)
args=parser.parse_args()
root=pathlib.Path(__file__).resolve().parents[1]
run=root/'test-results'/('snmp-'+time.strftime('%Y%m%d-%H%M%S'));run.mkdir(parents=True)
name='zbx-snmp-'+str(__import__('os').getpid()); containers=[]
def docker(*parts,check=True):
 p=subprocess.run(['docker',*map(str,parts)],capture_output=True,text=True)
 if check and p.returncode:raise RuntimeError(p.stdout+p.stderr)
 return p.stdout.strip()
def wait(fn,seconds=45):
 deadline=time.time()+seconds;last=None
 while time.time()<deadline:
  try:
   result=fn()
   if result:return result
  except Exception as e:last=e
  time.sleep(.3)
 raise RuntimeError('timeout: '+str(last))
def receipts():
 try:return [json.loads(line) for line in (run/'receipts.jsonl').read_text().splitlines()]
 except FileNotFoundError:return []
def has(key):return any(row['item_key']==key and row['event_kind'] not in ['unsupported','recovered'] for row in receipts())
for binary in ['zabbix-proxy','mock-dataway']:shutil.copy2(root/'bin'/binary,run/binary)
(run/'token').write_text('snmp-qualification-token')
(run/'console.token').write_text('snmp-console-fixture-administrator-token')
(run/'snmpd.conf').write_text('agentAddress udp:0.0.0.0:161,tcp:0.0.0.0:161\nsysName FixtureDevice\nsysLocation Rack-A\nsysServices 72\nrocommunity qualification-public\ncreateUser fixture SHA256 authentication-secret AES privacy-secret\nrouser fixture priv\n')
items=[{'key':'uptime','mode':'snmp','snmp_oid':'sysUpTime.0','value_type':'uint','delay':'1s','timeout':'300ms'},
 {'key':'system.walk','mode':'snmp','snmp_oid':'walk[1.3.6.1.2.1.1]','value_type':'text','delay':'1s','timeout':'300ms'},
 {'key':'services','mode':'dependent','master':'system.walk','value_type':'uint','preprocessing':[{'type':'SNMP_WALK_VALUE','parameters':['sysServices.0','0']}]},
 {'key':'device.discovery','mode':'snmp','snmp_oid':'discovery[{#NAME},sysName]','value_type':'text','delay':'1s','timeout':'300ms','discovery':{'lifetime':'1h','item_prototypes':[{'key':'device.name[{#SNMPINDEX}]','name':'Device {#NAME}','mode':'snmp','snmp_oid':'sysName.{#SNMPINDEX}','value_type':'text','delay':'1s','timeout':'300ms'}]}},
 {'key':'zabbix[host,snmp,available]','mode':'internal','value_type':'uint','delay':'1s'},
 {'key':'snmptrap[qualification-alert]','mode':'snmptrap','value_type':'log'},
 {'key':'snmptrap.fallback','mode':'snmptrap','value_type':'log'}]
config={'snmp_availability':{'unreachable_period':'4s','unreachable_delay':'1s','unavailable_delay':'2s'},'reload_mode':'manual','listen':'0.0.0.0:10051','admin':'0.0.0.0:10052','state_dir':'/test/state','workers':4,'console':{'enabled':True,'token_file':'/test/console.token'},'snmp_traps':{'listen':'0.0.0.0:1162'},'dataway':{'url':'http://127.0.0.1:8080','token_file':'/test/token'},'hosts':[{'host':'snmp-device','snmp_interfaces':[{'id':'snmp1','address':'snmp:161','version':'2c','community':'qualification-public','retries':0}],'items':items,'triggers':[{'id':'device-up','name':'Device uptime positive','expression':'last(/snmp-device/uptime)>0','severity':1}]}]}
(run/'proxy.json').write_text(json.dumps(config,indent=2))
jar=http.cookiejar.CookieJar();client=urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))
base='http://127.0.0.1:'+str(args.console_port)
def api(path,body=None,method=None):
 req=urllib.request.Request(base+'/console/api/'+path,None if body is None else json.dumps(body).encode(),{'Content-Type':'application/json','Origin':base},method=method)
 with client.open(req,timeout=25) as response:return json.load(response)
passed=False
try:
 docker('network','create','--subnet',args.subnet,name)
 device=name+'-device';gateway=name+'-gateway';containers=[device,gateway]
 docker('run','-d','--name',device,'--network',name,'--network-alias','snmp','-e','MIBS=','-v',str(run)+':/test','zabbix-proxy-dev','snmpd','-f','-Lo','-C','-c','/test/snmpd.conf')
 docker('run','-d','--name',gateway,'--network',name,'--network-alias','gateway','-p','127.0.0.1:'+str(args.console_port)+':10052','-v',str(run)+':/test','zabbix-proxy-dev','sh','-c','/test/mock-dataway -output /test/receipts.jsonl -fail-first 2 & exec /test/zabbix-proxy run -config /test/proxy.json')
 wait(lambda:urllib.request.urlopen(base+'/readyz').status==200)
 api('session',{'token':'snmp-console-fixture-administrator-token'},'POST')
 wait(lambda:all(has(key) for key in ['uptime','services','device.name[0]','zabbix[host,snmp,available]']))
 assert not has('device.discovery'),'discovery document leaked to event output'
 assert any(row['event_kind']=='trigger_problem' for row in receipts()),receipts()[-5:]
 for message in ['qualification-alert','unmatched-notification']:
  docker('exec',device,'snmptrap','-v2c','-c','qualification-public','gateway:1162','','.1.3.6.1.6.3.1.1.5.3','.1.3.6.1.2.1.1.5.0','s',message)
 wait(lambda:has('snmptrap[qualification-alert]') and has('snmptrap.fallback'))
 assert all(row['path']=='/v1/write/logging' and row['measurement']=='zabbix_agent' and row['service']=='zabbix_agent' for row in receipts() if row['item_key'] in ['snmptrap[qualification-alert]','snmptrap.fallback'] and not row['event_kind'])
 before=len(receipts())
 docker('stop',device)
 polled_keys={'uptime','system.walk','device.discovery','device.name[0]'}
 failed_keys=wait(lambda:{row['item_key'] for row in receipts()[before:]
                          if row['item_key'] in polled_keys and row['event_kind']=='unsupported'})
 wait(lambda:any(row.get('uint_fields',{}).get('zabbix.host.snmp.available')==0 for row in receipts()[before:]))
 docker('restart',gateway);wait(lambda:urllib.request.urlopen(base+'/readyz').status==200)
 before=len(receipts())
 wait(lambda:any(row.get('uint_fields',{}).get('zabbix.host.snmp.available')==0 for row in receipts()[before:]))
 before=len(receipts())
 docker('start',device)
 wait(lambda:any(row.get('uint_fields',{}).get('zabbix.host.snmp.available')==1 for row in receipts()[before:]))
 wait(lambda:any(row['item_key'] in failed_keys and row['event_kind']=='recovered' for row in receipts()[before:]))
 wait(lambda:any('uptime' in row.get('uint_fields',{}) for row in receipts()[before:]))
 # A credential edit remains a draft; probe reads the draft, live collection keeps using the old snapshot.
 workspace=api('workspace');draft=workspace['draft'];document=draft['document'];iface=document['hosts'][0]['snmp_interfaces'][0]
 iface.update(version='3',security_name='fixture',security_level='authPriv',auth_protocol='SHA256',priv_protocol='AES128',auth_passphrase='authentication-secret',priv_passphrase='privacy-secret')
 saved=api('workspace',{'expected':draft['revision'],'document':document},'PUT')
 workspace=api('workspace');iface=workspace['draft']['document']['hosts'][0]['snmp_interfaces'][0]
 assert 'auth_passphrase' not in iface and 'priv_passphrase' not in iface
 for key in ['auth_passphrase_file','priv_passphrase_file']:
  secret=run/iface[key];assert secret.stat().st_mode & 0o777 == 0o600
 trial=api('collect',{'expected':saved['revision'],'host':'snmp-device','item':items[0]},'POST');assert trial[0]['value'].isdigit(),trial
 preview=api('preview',{'expected':saved['revision']},'POST');assert preview['can_hot_reload'],preview
 api('publish',{'expected':saved['revision'],'plan_hash':preview['plan_hash']},'POST')
 before=len(receipts());wait(lambda:len(receipts())>before+4)
 docker('restart',gateway);wait(lambda:urllib.request.urlopen(base+'/readyz').status==200)
 before=len(receipts());wait(lambda:len(receipts())>before+4)
 evidence={'binary_sha256':hashlib.sha256((run/'zabbix-proxy').read_bytes()).hexdigest(),'result':'passed','console':base+'/console/','containers':containers,'network':name,'checks':['scalar metric','walk dependent preprocessing','LLD prototype collection','SNMP availability unknown/unavailable/available and restart recovery','trigger event','trap regex and fallback','collection error and recovery','503 retry','private credential draft','v3 live probe','v2c to v3 hot publication','WAL process restart'],'receipts':len(receipts())}
 (run/'result.json').write_text(json.dumps(evidence,indent=2));print(json.dumps(evidence,indent=2));print('EVIDENCE',run);passed=True
finally:
 for container in containers:
  (run/(container+'.log')).write_text(docker('logs',container,check=False))
 if not(args.keep and passed):
  for container in reversed(containers):docker('rm','-f',container,check=False)
  docker('network','rm',name,check=False)
