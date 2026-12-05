#!/usr/bin/env python3
"""Run unmodified official Linux templates against real Agent/Agent 2 containers."""
import argparse,hashlib,json,pathlib,re,shutil,subprocess,time,urllib.request
parser=argparse.ArgumentParser(description=__doc__)
parser.add_argument('--seconds',type=int,default=160)
parser.add_argument('--subnet',default='172.29.235.0/24')
args=parser.parse_args();root=pathlib.Path(__file__).resolve().parents[1]
run=root/'test-results'/('linux-templates-'+time.strftime('%Y%m%d-%H%M%S'));run.mkdir(parents=True)
(run/'token').write_text('mock-token')
name='zbx-linux-'+str(__import__('os').getpid());containers=[]
for binary in ['zabbix-proxy','mock-dataway']:shutil.copy2(root/'bin'/binary,run/binary)
def docker(*parts,check=True):
 p=subprocess.run(['docker',*map(str,parts)],capture_output=True,text=True)
 if check and p.returncode:raise RuntimeError(p.stdout+p.stderr)
 return p.stdout.strip()
def launch(suffix,image,command,ports=(),extra=()):
 container=name+'-'+suffix
 parts=['run','-d','--name',container,'--network',name,'--network-alias',suffix,'-v',str(root)+':/src:ro','-v',str(run)+':/test']
 for port in ports:parts+=['-p','127.0.0.1::'+str(port)]
 docker(*parts,*extra,image,*command);containers.append(container);return container
def wait(fn,seconds=40):
 end=time.monotonic()+seconds;last=None
 while time.monotonic()<end:
  try:
   if (v:=fn()):return v
  except Exception as e:last=e
  time.sleep(.25)
 raise RuntimeError('timed out: '+str(last))
def rows():
 p=run/'receipts.jsonl'
 if not p.exists():return []
 return [json.loads(v) for v in p.read_text().splitlines() if v.endswith('}')]
def events(kind):return [r for r in rows() if r['host']==fault_host and r.get('event_kind')==kind and 'Zabbix agent is not available' in r['point']]
try:
 docker('network','create','--subnet',args.subnet,name)
 hosts=[];images={};sources={};agents={}
 for version in ['6.0','7.0','7.4']:
  url='https://raw.githubusercontent.com/zabbix/zabbix/release/'+version+'/templates/os/linux/template_os_linux.yaml'
  raw=urllib.request.urlopen(url,timeout=30).read();(run/('linux-'+version+'.yaml')).write_bytes(raw)
  sources[version]={'url':url,'sha256':hashlib.sha256(raw).hexdigest()}
  for variant in ['agent','agent2']:
   label=variant+'-'+version.replace('.','-');tag='zabbix/zabbix-'+variant+':alpine-'+version+'-latest'
   info=json.loads(docker('image','inspect',tag))[0];image=info['RepoDigests'][0];images[label]={'image':image,'id':info['Id']}
   binary='/usr/sbin/zabbix_'+('agentd' if variant=='agent' else 'agent2')
   lines=['LogType=console','DebugLevel=3','Hostname='+label,'Server='+args.subnet,'PidFile=/tmp/agent.pid','Timeout=3']
   if variant=='agent':lines+=['StartAgents=8']
   (run/(label+'.conf')).write_text('\n'.join(lines)+'\n')
   agents[label]=launch(label,image,['-f','-c','/test/'+label+'.conf'],extra=['--entrypoint',binary])
   hosts.append({'host':label,'address':label+':10050','allowed_ips':[args.subnet],'templates':['Linux '+version]})
 # Distinct template names permit three version profiles in one gateway. The
 # original files remain unchanged; each isolated gateway imports its own file.
 gateways={}
 dataway=launch('dataway','zabbix-proxy-dev',['/test/mock-dataway','-output','/test/receipts.jsonl'])
 for version in ['6.0','7.0','7.4']:
  selected=[h for h in hosts if h['host'].endswith(version.replace('.','-'))]
  for h in selected:h['templates']=['Linux by Zabbix agent']
  config={'host_objects':{'enabled':False},'listen':'0.0.0.0:10051','admin':'0.0.0.0:10052','state_dir':'/test/state-'+version,'workers':16,'reload_mode':'manual','imports':['/test/linux-'+version+'.yaml'],'agent_availability':{'unreachable_period':'4s','unreachable_delay':'1s','unavailable_delay':'2s'},'dataway':{'url':'http://dataway:8080','token_file':'/test/token'},'hosts':selected}
  cfgpath=run/('proxy-'+version+'.json');cfgpath.write_text(json.dumps(config))
  report=docker('run','--rm','-v',str(root)+':/src:ro','-v',str(run)+':/test','zabbix-proxy-dev','/test/zabbix-proxy','compatibility-report','-config','/test/'+cfgpath.name)
  report=json.loads(report);assert report['status']=='ready' and report['graph_validation']=='passed',report
  (run/('import-'+version+'.json')).write_text(json.dumps(report,indent=2))
  gateways[version]=launch('gateway-'+version.replace('.','-'),'zabbix-proxy-dev',['/test/zabbix-proxy','run','-config','/test/'+cfgpath.name])
 print('RUNNING',run,flush=True)
 required=['agent.ping','agent.version','system.cpu.num','system.uptime','vm.memory.size[total]','zabbix[host,agent,available]']
 def covered():
  found={(r['host'],r['item_key']) for r in rows() if r['path']=='/v1/write/metric' or r.get('event_kind')=='value'}
  return all((h['host'],key) in found for h in hosts for key in required)
 wait(covered,args.seconds)
 # Keep the imported template unchanged; use documented local overrides only
 # for the fault campaign's observation frequency and trigger time window.
 version='7.4';gateway=gateways[version];fault_host='agent2-7-4';cfgpath=run/('proxy-'+version+'.json');config=json.loads(cfgpath.read_text())
 target=next(h for h in config['hosts'] if h['host']==fault_host)
 target['items']=[{'key':'zabbix[host,agent,available]','delay':'1s'},{'key':'agent.ping','delay':'1s'}];target['macros']={'{$AGENT.TIMEOUT}':'3s'}
 cfgpath.write_text(json.dumps(config))
 for attempt in range(20):
  preview=json.loads(docker('exec',gateway,'/test/zabbix-proxy','preview-config','-config','/test/'+cfgpath.name))
  assert preview['discovered_objects_reset']==0,preview.get('discovery_changes')
  try:
   docker('exec',gateway,'/test/zabbix-proxy','reload-config','-config','/test/'+cfgpath.name,'-expected-hash',preview['plan_hash']);break
  except RuntimeError as error:
   if 'preview is stale' not in str(error) or attempt==19:raise
   time.sleep(.25)
 wait(lambda:any(r['host']==fault_host and r['item_key']=='zabbix[host,agent,available]' and r.get('uint_fields',{}).get('zabbix.host.agent.available')==1 for r in rows()))
 stopped=time.time();docker('stop',agents[fault_host]);problem=wait(lambda:events('trigger_problem'),30)[-1]
 docker('start',agents[fault_host]);recovery=wait(lambda:events('trigger_recovery'),30)[-1]
 def fault_id(row):return re.search(r'(?:^|,)df_fault_id=([^, ]+)',row['point']).group(1)
 assert fault_id(problem)==fault_id(recovery),(problem,recovery)
 # Give rate preprocessing a second real observation before checking LLD output.
 deadline=time.monotonic()+70
 while time.monotonic()<deadline:
  current=rows();generated={h['host']:{r['item_key'] for r in current if r['host']==h['host'] and r['item_key'].startswith(('vfs.fs.dependent','vfs.fs.size[','net.if.in[','net.if.out[','vfs.dev.'))} for h in hosts}
  if all(generated.values()):break
  time.sleep(1)
 assert all(generated.values()),generated
 summaries={}
 for version,gateway in gateways.items():
  report=json.loads(docker('exec',gateway,'/test/zabbix-proxy','inspect-config','-config','/test/proxy-'+version+'.json','-active'))
  (run/('active-'+version+'.json')).write_text(json.dumps(report,indent=2))
  summaries[version]={'counts':report['counts'],'diagnostics':report['diagnostics']}
 for label,container in agents.items():(run/(label+'.log')).write_text(docker('logs',container,check=False))
 current=rows();result={'passed':True,'gateway_sha256':hashlib.sha256((run/'zabbix-proxy').read_bytes()).hexdigest(),'images':images,'sources':sources,'profiles':len(hosts),'required_samples':len(hosts)*len(required),'received_points':len(current),'generated_items':{k:len(v) for k,v in generated.items()},'active':summaries,'problem_recovery_linked':True,'fault_started':stopped,'problem':problem,'recovery':recovery,'timing_overrides':{'availability':'1s','agent.ping':'1s','AGENT.TIMEOUT':'3s'},'transport':'unencrypted'}
 (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2))
finally:
 for container in containers:
  (run/(container+'.log')).write_text(docker('logs',container,check=False))
 for container in reversed(containers):docker('rm','-fv',container,check=False)
 docker('network','rm',name,check=False)
