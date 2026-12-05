#!/usr/bin/env python3
"""Verify console configuration synchronization with an isolated official Zabbix Server."""
import argparse,hashlib,http.cookiejar,json,os,pathlib,secrets,shutil,subprocess,time,urllib.request
p=argparse.ArgumentParser(description=__doc__);p.add_argument('--version',choices=['6.0','7.0','7.4'],default='7.4');p.add_argument('--subnet',default='172.29.252.0/24');p.add_argument('--console-port',type=int,default=18096);p.add_argument('--keep',action='store_true');a=p.parse_args()
root=pathlib.Path(__file__).resolve().parents[1];run=root/'test-results'/('server-sync-'+a.version+'-'+time.strftime('%Y%m%d-%H%M%S'));run.mkdir(parents=True)
name='zbx-source-'+str(os.getpid());containers=[];auth=None;success=False

def docker(*parts,check=True):
 result=subprocess.run(['docker',*map(str,parts)],capture_output=True,text=True)
 if check and result.returncode:raise RuntimeError(result.stdout+result.stderr)
 return result.stdout.strip()
def wait(fn,seconds=120):
 until=time.time()+seconds;last=None
 while time.time()<until:
  try:
   value=fn()
   if value:return value
  except Exception as e:last=e
  time.sleep(.3)
 raise RuntimeError('timeout: '+str(last))
def launch(kind,image,env=(),ports=(),command=(),extra=()):
 container=name+'-'+kind;parts=['run','-d','--name',container,'--network',name,'--network-alias',kind]
 for setting in env:parts+=['-e',setting]
 for port in ports:parts+=['-p',port]
 docker(*parts,*extra,image,*command);containers.append(container);return container

def rpc(method,params):
 body={'jsonrpc':'2.0','id':1,'method':method,'params':params};headers={'Content-Type':'application/json'}
 if auth and method!='apiinfo.version':
  if a.version=='7.4':headers['Authorization']='Bearer '+auth
  else:body['auth']=auth
 with urllib.request.urlopen(urllib.request.Request(server_url,json.dumps(body).encode(),headers),timeout=10) as response:r=json.load(response)
 if 'error'in r:raise RuntimeError(method+': '+str(r['error']))
 return r['result']
jar=http.cookiejar.CookieJar();browser=urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar));origin='http://127.0.0.1:'+str(a.console_port)
def console(path,body=None,method=None):
 request=urllib.request.Request(origin+'/console/api/'+path,None if body is None else json.dumps(body).encode(),{'Content-Type':'application/json','Origin':origin},method=method)
 try:
  with browser.open(request,timeout=50) as response:return json.load(response)
 except urllib.error.HTTPError as error:
  payload=json.loads(error.read());(run/'last-error.json').write_text(json.dumps(payload,indent=2));raise RuntimeError(path+': HTTP '+str(error.code)+' '+payload.get('error','')) from error
def item(workspace,key):return next(i for h in workspace['effective']['hosts'] if h['host']=='synced-agent' for i in h['items'] if i['key']==key)

try:
 docker('network','create','--subnet',a.subnet,name)
 password=secrets.token_hex(16)
 db=launch('db','postgres:16-alpine',['POSTGRES_DB=zabbix','POSTGRES_USER=zabbix','POSTGRES_PASSWORD='+password])
 images={}
 for kind in ['server-pgsql','web-nginx-pgsql']:
  tag='zabbix/zabbix-'+kind+':alpine-'+a.version+'-latest';images[kind]=json.loads(docker('image','inspect',tag))[0]['RepoDigests'][0]
 env=['DB_SERVER_HOST=db','POSTGRES_USER=zabbix','POSTGRES_PASSWORD='+password,'POSTGRES_DB=zabbix']
 launch('server',images['server-pgsql'],env+['ZBX_CACHEUPDATEFREQUENCY=1'])
 web=launch('web',images['web-nginx-pgsql'],env+['ZBX_SERVER_HOST=server'],['127.0.0.1::8080'])
 port=wait(lambda:docker('port',web,'8080/tcp')).split(':')[-1];server_url='http://127.0.0.1:'+port+'/api_jsonrpc.php'
 version=wait(lambda:rpc('apiinfo.version',{}));assert version.startswith(a.version+'.')
 auth=wait(lambda:rpc('user.login',{'username':'Admin','password':'zabbix'}))
 group=rpc('hostgroup.create',{'name':'Sync qualification'})['groupids'][0]
 template_group=rpc('templategroup.create',{'name':'Sync qualification templates'})['groupids'][0] if a.version!='6.0' else group
 template=rpc('template.create',{'host':'Sync Fixture Template','groups':[{'groupid':template_group}]})['templateids'][0]
 remote=rpc('item.create',{'hostid':template,'name':'remote value','key_':'server.value','type':7,'value_type':3,'delay':'30s'})['itemids'][0]
 rpc('item.create',{'hostid':template,'name':'local override','key_':'local.value','type':7,'value_type':3,'delay':'30s'})
 for host in ['synced-agent','excluded-agent']:
  rpc('host.create',{'host':host,'groups':[{'groupid':group}],'templates':[{'templateid':template}],'interfaces':[{'type':1,'main':1,'useip':1,'ip':'127.0.0.1','dns':'','port':'10050'}]})
 for binary in ['zabbix-proxy','mock-dataway']:shutil.copy2(root/'bin'/binary,run/binary)
 (run/'console.token').write_text('server-sync-console-administrator-token');(run/'dataway.token').write_text('mock-token');(run/'upstream.token').write_text(auth);(run/'upstream.token').chmod(0o600)
 upstream_url='http://web:8080/api_jsonrpc.php'
 config={'reload_mode':'manual','listen':'0.0.0.0:10051','admin':'0.0.0.0:10052','state_dir':'/test/state','console':{'enabled':True,'token_file':'/test/console.token','probe_urls':[upstream_url]},'dataway':{'url':'http://127.0.0.1:8080','token_file':'/test/dataway.token'},'hosts':[{'host':'synced-agent','allowed_ips':['127.0.0.1'],'items':[{'key':'local.value','value_type':'uint','delay':'15s'}]}]}
 (run/'proxy.json').write_text(json.dumps(config,indent=2))
 gateway=launch('gateway','zabbix-proxy-dev',ports=['127.0.0.1:'+str(a.console_port)+':10052'],extra=['-v',str(run)+':/test'],command=['sh','-c','/test/mock-dataway -output /test/receipts.jsonl & exec /test/zabbix-proxy run -config /test/proxy.json'])
 wait(lambda:urllib.request.urlopen(origin+'/readyz',timeout=3).status==200)
 console('session',{'token':'server-sync-console-administrator-token'},'POST')
 first=console('workspace');draft=first['draft'];settings={'url':upstream_url,'hosts':['synced-agent'],'interval':'1s'}
 probe=console('zabbix-test',{'expected':draft['revision'],'zabbix':settings,'content':auth,'query':'synced'},'POST');assert probe['version']==version and [h['host'] for h in probe['hosts']]==['synced-agent']
 saved=console('zabbix',{'expected':draft['revision'],'zabbix':settings,'content':auth},'PUT')
 assert auth not in json.dumps(saved) and 'zabbix_api'not in console('status')['configuration']
 workspace=console('workspace');assert item(workspace,'server.value')['delay']=='30s' and item(workspace,'local.value')['delay']=='15s'
 credential=run/workspace['draft']['document']['zabbix_api']['token_file'];assert credential.stat().st_mode&0o777==0o600
 preview=console('preview',{'expected':saved['revision']},'POST');(run/'preview.json').write_text(json.dumps(preview,indent=2));assert any(c['object']=='zabbix_api'for c in preview['changes']),preview
 console('publish',{'expected':saved['revision'],'plan_hash':preview['plan_hash']},'POST')
 baseline=console('status')['configuration']['active_revision']
 draft=console('workspace')['draft'];same=console('zabbix-refresh',{'expected':draft['revision']},'POST');assert same.get('no_changes') and not console('status')['configuration']['pending'],same
 rpc('item.update',{'itemid':remote,'delay':'2s'})
 wait(lambda:console('status')['configuration']['pending'])
 assert console('status')['configuration']['active_revision']==baseline
 draft=console('workspace')['draft'];preview=console('zabbix-refresh',{'expected':draft['revision']},'POST')
 assert any(c['object']=='server.value'for c in preview['changes']),preview
 console('publish',{'expected':draft['revision'],'plan_hash':preview['plan_hash']},'POST')
 active=console('status')['configuration'];assert active['active_revision']>baseline and active['zabbix_api']['hosts']==['synced-agent']
 docker('stop',web)
 wait(lambda:console('status')['configuration']['using_last_valid'],seconds=45)
 assert console('status')['configuration']['active_revision']==active['active_revision']
 docker('start',web);port=docker('port',web,'8080/tcp').split(':')[-1];server_url='http://127.0.0.1:'+port+'/api_jsonrpc.php';wait(lambda:rpc('apiinfo.version',{}));wait(lambda:not console('status')['configuration']['using_last_valid'])
 docker('restart',gateway);wait(lambda:urllib.request.urlopen(origin+'/readyz',timeout=3).status==200)
 assert item(console('workspace'),'server.value')['delay']=='2s'
 # Keep a fresh disabled source so Chrome can exercise the complete onboarding form.
 if a.keep:
  draft=console('workspace')['draft'];saved=console('zabbix',{'expected':draft['revision'],'zabbix':None},'PUT');preview=console('preview',{'expected':saved['revision']},'POST');console('publish',{'expected':saved['revision'],'plan_hash':preview['plan_hash']},'POST')
 result={'result':'passed','version':version,'images':images,'binary_sha256':hashlib.sha256((run/'zabbix-proxy').read_bytes()).hexdigest(),'console':origin+'/console/#/zabbix','source_url':upstream_url,'token_file':'/test/upstream.token','network':name,'containers':containers,'checks':['real API connection/search','private credential draft','recursive template import','explicit host scope','local field priority','source change preview','manual scheduled staging','explicit refresh and guarded publication','API outage keeps last good','automatic recovery','WAL process restart']}
 (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2),flush=True);print('EVIDENCE',run,flush=True);success=True
finally:
 for container in containers:
  p=subprocess.run(['docker','logs',container],capture_output=True,text=True);(run/(container+'.log')).write_text(p.stdout+p.stderr)
 if not a.keep:
  for container in reversed(containers):docker('rm','-fv',container,check=False)
  docker('network','rm',name,check=False)
