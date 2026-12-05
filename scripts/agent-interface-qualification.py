#!/usr/bin/env python3
"""Exercise native multi-interface exports against real Agent and Agent 2 peers."""
import argparse,hashlib,json,os,pathlib,shutil,subprocess,time
parser=argparse.ArgumentParser(description=__doc__)
parser.add_argument('--subnet',default='172.29.234.0/24')
args=parser.parse_args();root=pathlib.Path(__file__).resolve().parents[1]
run=root/'test-results'/('agent-interfaces-'+time.strftime('%Y%m%d-%H%M%S'));run.mkdir(parents=True)
name='zbx-interfaces-'+str(os.getpid());containers=[]
for file in ['zabbix-proxy','mock-dataway']:shutil.copy2(root/'bin'/file,run/file)
(run/'token').write_text('mock-token')
def docker(*parts,check=True):
 p=subprocess.run(['docker',*map(str,parts)],text=True,capture_output=True)
 if check and p.returncode:raise RuntimeError(p.stdout+p.stderr)
 return p.stdout.strip()
def launch(suffix,image,command,entrypoint=None):
 container=name+'-'+suffix
 parts=['run','-d','--name',container,'--network',name,'--network-alias',suffix,'-v',str(root)+':/src:ro','-v',str(run)+':/test']
 if entrypoint:parts+=['--entrypoint',entrypoint]
 docker(*parts,image,*command);containers.append(container);return container
def wait(fn,seconds=40):
 end=time.monotonic()+seconds;last=None
 while time.monotonic()<end:
  try:
   value=fn()
   if value:return value
  except Exception as error:last=error
  time.sleep(.25)
 raise RuntimeError('timed out: '+str(last))
def rows():
 path=run/'receipts.jsonl'
 return [json.loads(line) for line in path.read_text().splitlines() if line.endswith('}')] if path.exists() else []
def seen(start,key,value=None):
 field='zabbix.host.agent.available' if key=='zabbix[host,agent,available]' else key
 return [r for r in rows()[start:] if r['item_key']==key and (value is None or r.get('uint_fields',{}).get(field)==value)]
try:
 docker('network','create','--subnet',args.subnet,name)
 launch('dataway','zabbix-proxy-dev',['/test/mock-dataway','-output','/test/receipts.jsonl'])
 results={}
 for version in ['6.0','7.0','7.4']:
  candidates=sorted((root/'test-results').glob('semantics-'+version+'-*/multi-interfaces.json'))
  source=next(path for path in reversed(candidates) if json.loads(path.read_text())['passed'])
  oracle=json.loads(source.read_text());export=(source.parent/'multi-interface-export.json').read_bytes()
  importpath=run/('export-'+version+'.json');importpath.write_bytes(export)
  document=json.loads(export)['zabbix_export'];host=document['hosts'][0]
  endpoints=[];agents=[];images={}
  for i,variant in enumerate(['agent','agent2']):
   image=oracle['images'][variant];images[variant]=image
   label=variant+'-'+version.replace('.','-')
   config='LogType=console\nDebugLevel=3\nHostname='+label+'\nServer='+args.subnet+'\nPidFile=/tmp/agent.pid\n'
   if variant=='agent':config+='StartAgents=8\n'
   cfgpath=run/(label+'.conf');cfgpath.write_text(config)
   agents.append(launch(label,image,['-f','-c','/test/'+cfgpath.name],'/usr/sbin/zabbix_'+('agentd' if variant=='agent' else 'agent2')))
   iface=next(a for a in host['interfaces'] if (a.get('default','YES')!='NO')==(i==0))
   endpoints.append({'id':iface['interface_ref'],'address':label+':10050'})
  config={'host_objects':{'enabled':False},'reload_mode':'manual','listen':'0.0.0.0:10051','admin':'0.0.0.0:10052','state_dir':'/test/state-'+version,'imports':['/test/'+importpath.name],'workers':8,'agent_availability':{'unreachable_period':'4s','unreachable_delay':'1s','unavailable_delay':'2s'},'dataway':{'url':'http://dataway:8080','token_file':'/test/token'},'hosts':[{'host':host['host'],'allowed_ips':[args.subnet],'agent_interfaces':endpoints}]}
  cfgpath=run/('proxy-'+version+'.json');cfgpath.write_text(json.dumps(config))
  report=json.loads(docker('run','--rm','-v',str(root)+':/src:ro','-v',str(run)+':/test','zabbix-proxy-dev','/test/zabbix-proxy','compatibility-report','-config','/test/'+cfgpath.name))
  assert report['status']=='ready' and report['graph_validation']=='passed',report
  (run/('import-'+version+'.json')).write_text(json.dumps(report,indent=2))
  start=len(rows());gateway=launch('gateway-'+version.replace('.','-'),'zabbix-proxy-dev',['/test/zabbix-proxy','run','-config','/test/'+cfgpath.name])
  wait(lambda:seen(start,'agent.ping',1) and seen(start,'agent.version') and seen(start,'zabbix[host,agent,available]',1))
  wait(lambda:any(r['item_key'].startswith('net.if.mtu[') for r in rows()[start:]),45)
  docker('stop',agents[1]);start=len(rows());time.sleep(7)
  assert seen(start,'agent.ping',1) and seen(start,'zabbix[host,agent,available]',1),'secondary stopped main collection'
  assert not seen(start,'zabbix[host,agent,available]',0),'secondary changed main availability'
  docker('start',agents[1]);wait(lambda:seen(start,'agent.version'))
  docker('stop',agents[0]);start=len(rows())
  wait(lambda:seen(start,'zabbix[host,agent,available]',0) and seen(start,'agent.version'),30)
  restart=len(rows());docker('restart',gateway)
  wait(lambda:seen(restart,'zabbix[host,agent,available]',0) and seen(restart,'agent.version'),25)
  assert not seen(restart,'zabbix[host,agent,available]',2),'restart lost unavailable state'
  recovered=len(rows());docker('start',agents[0]);wait(lambda:seen(recovered,'agent.ping',1) and seen(recovered,'zabbix[host,agent,available]',1),30)
  active=json.loads(docker('exec',gateway,'/test/zabbix-proxy','inspect-config','-config','/test/'+cfgpath.name,'-active'))
  (run/('active-'+version+'.json')).write_text(json.dumps(active,indent=2))
  results[version]={'native_source':str(source.parent.relative_to(root)),'export_sha256':hashlib.sha256(export).hexdigest(),'images':images,'import':'passed','secondary_failure_isolated':True,'main_failure_isolated':True,'restart_preserved_unavailable':True,'main_recovered':True,'lld_prototype_output':True}
  print('PASSED',version,flush=True)
  # Each version uses the same imported technical hostname, so finish its output
  # before another independent gateway starts writing its own observations.
  docker('stop',gateway)
 result={'passed':True,'gateway_sha256':hashlib.sha256((run/'zabbix-proxy').read_bytes()).hexdigest(),'versions':results,'transport':'unencrypted','dataway':'mock','received_points':len(rows())}
 (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2))
finally:
 for container in containers:(run/(container+'.log')).write_text(docker('logs',container,check=False))
 for container in reversed(containers):docker('rm','-fv',container,check=False)
 docker('network','rm',name,check=False)
