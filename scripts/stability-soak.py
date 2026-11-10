#!/usr/bin/env python3
"""Measure a fixed mixed workload and backlog recovery in OrbStack; default 24h."""
import argparse,collections,hashlib,json,os,pathlib,socket,struct,subprocess,time,urllib.request
p=argparse.ArgumentParser(description=__doc__);p.add_argument('--seconds',type=int,default=86400);p.add_argument('--batch',type=int,default=100);p.add_argument('--interval',type=float,default=1);p.add_argument('--outage-seconds',type=int,default=60);p.add_argument('--binary-dir',type=pathlib.Path,help='directory containing the exact binaries to qualify');p.add_argument('--metric-history',default='1h',help='retention for the high-volume item')
p.add_argument('--extra-active-items',type=int,default=0,help='additional enabled item definitions without generated samples')
args=p.parse_args()
if args.seconds<10 or args.batch<1 or args.interval<=0 or args.extra_active_items<0:
 p.error('seconds >= 10, batch >= 1, interval > 0 and extra-active-items >= 0 required')
root=pathlib.Path(__file__).resolve().parents[1];run=root/'test-results'/('soak-'+time.strftime('%Y%m%d-%H%M%S')+'-'+str(os.getpid()));run.mkdir(parents=True)
name='zbx-soak-'+str(os.getpid());started=time.monotonic();acked=0;sequence=0;maximum=0;samples=[];cycles=0
channels=['metric','logging','keyevent','object']
def docker(*parts,check=True):
 r=subprocess.run(['docker',*map(str,parts)],capture_output=True,text=True)
 if check and r.returncode:raise RuntimeError(r.stderr+r.stdout)
 return r.stdout.strip()
def write(path,value):
 temporary=path.with_suffix('.tmp');temporary.write_text(json.dumps(value,indent=2));temporary.replace(path)
def exact(sock,size):
 data=b''
 while len(data)<size:
  part=sock.recv(size-len(data))
  if not part:raise RuntimeError('Agent ACK EOF')
  data+=part
 return data
def file_size(path):
 try:return path.stat().st_size
 except FileNotFoundError:return 0  # A checkpoint may reclaim a segment during sampling.
cfg={'host_objects':{'enabled':True,'interval':'10s'},'listen':'0.0.0.0:10051','admin':'0.0.0.0:10052','reload_mode':'auto','state_dir':'/test/state','max_pending':1000000,'dataway':{'url':'http://127.0.0.1:9','token_file':'/test/token','batch':500},'hosts':[{'host':'soak','source_id':'soak-host','allowed_ips':['0.0.0.0/0'],'items':[{'key':'metric','value_type':'uint','history':'1h'},{'key':'log','value_type':'log','source':'soak','service':'soak'},{'key':'text','value_type':'text'}],'triggers':[{'id':'soak-trigger','name':'soak condition','expression':'last(/soak/metric)>50'}]}]}
cfg['hosts'][0]['items'][0]['history']=args.metric_history
cfg['hosts'][0]['items'].extend({'key':f'capacity[{i}]','value_type':'uint'} for i in range(args.extra_active_items))
(run/'token').write_text('soak-mock-token');(run/'token').chmod(0o600)
write(run/'proxy.json',cfg)
for binary in ['zabbix-proxy','mock-dataway']:(run/binary).write_bytes(((args.binary_dir or root/'bin')/binary).read_bytes());(run/binary).chmod(0o755)
identity={'pid':os.getpid(),'container':name,'requested_seconds':args.seconds,'configured_items':len(cfg['hosts'][0]['items']),'gateway_sha256':hashlib.sha256((run/'zabbix-proxy').read_bytes()).hexdigest(),'started_at':time.strftime('%Y-%m-%dT%H:%M:%SZ',time.gmtime()),'run':str(run)}
write(run/'running.json',identity);print(json.dumps(identity),flush=True)
try:
 docker('run','-d','--name',name,'-p','127.0.0.1::10051','-p','127.0.0.1::10052','-v',str(run)+':/test','zabbix-proxy-dev','sh','-c','/test/mock-dataway -output /test/receipts.jsonl & exec /test/zabbix-proxy run -config /test/proxy.json')
 agent=int(docker('port',name,'10051/tcp').split(':')[-1]);admin=int(docker('port',name,'10052/tcp').split(':')[-1])
 # Read live state through its socket while the candidate file is replaced.
 def status():return json.loads(docker('exec',name,'/test/zabbix-proxy','status','-state-dir','/test/state'))
 deadline=time.monotonic()+30
 while True:
  try:
   with urllib.request.urlopen('http://127.0.0.1:'+str(admin)+'/readyz',timeout=2) as response:
    if response.status==200:break
  except OSError:
   if time.monotonic()>deadline:raise
   time.sleep(.2)
 target_changed=False;next_stats=0;outage_end=min(args.outage_seconds,max(1,args.seconds//3))
 while (elapsed:=time.monotonic()-started)<args.seconds:
  cycle=time.monotonic();clock=int(time.time());values=[]
  for i in range(args.batch):
   sequence+=1;values.append({'id':sequence,'key':'metric','value':str(sequence%100),'clock':clock,'ns':sequence%1000000000})
  for key,value in [('log','soak log '+str(sequence)),('text','soak text '+str(sequence)),('system.cpu.num','4')]:sequence+=1;values.append({'id':sequence,'key':key,'value':value,'clock':clock})
  raw=json.dumps({'request':'agent data','host':'soak','session':'0123456789abcdef0123456789abcdef','data':values}).encode()
  with socket.create_connection(('127.0.0.1',agent),timeout=10) as sock:
   sock.sendall(b'ZBXD\x01'+struct.pack('<II',len(raw),0)+raw);header=exact(sock,13);ack=json.loads(exact(sock,struct.unpack('<I',header[5:9])[0]))
   if ack.get('response')!='success' or 'failed: 0;' not in ack.get('info',''):raise RuntimeError(str(ack))
  acked+=len(values);cycles+=1
  restore=not target_changed and elapsed>=outage_end
  if elapsed>=next_stats or restore:
   state=status();pending=sum(state.get('outbox_'+kind,0) for kind in channels);maximum=max(maximum,pending)
   memory=docker('stats','--no-stream','--format','{{.MemUsage}}',name)
   entry={'elapsed_seconds':round(elapsed,3),'acked':acked,'pending':pending,'inbox':state.get('inbox'),'failed':state.get('failed'),'wal_bytes':sum(file_size(f) for f in (run/'state').rglob('*.wal')),'checkpoint_bytes':file_size(run/'state/checkpoint'),'container_memory':memory}
   samples.append(entry);write(run/'progress.json',dict(identity,elapsed_seconds=elapsed,acked=acked,max_pending=maximum,last=entry));(run/'samples.jsonl').open('a').write(json.dumps(entry)+'\n');next_stats=elapsed+min(60,max(2,args.seconds/10))
   if state.get('failed',0):raise RuntimeError('failed output queue is not empty')
  if restore:cfg['dataway']['url']='http://127.0.0.1:8080';write(run/'proxy.json',cfg);target_changed=True
  time.sleep(max(0,args.interval-(time.monotonic()-cycle)))
 drain_started=time.monotonic();deadline=drain_started+120
 while True:
  state=status()
  if state.get('failed',0):raise RuntimeError('failed output queue is not empty')
  if state.get('inbox')==0 and all(state.get('outbox_'+c)==0 for c in channels):break
  if time.monotonic()>deadline:raise RuntimeError('backlog recovery exceeded 120s')
  time.sleep(.2)
 elapsed=time.monotonic()-started
 drain_seconds=time.monotonic()-drain_started
 receipts=collections.Counter()
 with (run/'receipts.jsonl').open() as f:
  for line in f:
   receipt=json.loads(line);receipts[receipt['path']]+=1
 minimum={'metric':cycles*args.batch,'logging':cycles,'keyevent':cycles,'object':1}
 for channel,count in minimum.items():
  if receipts['/v1/write/'+channel]<count:raise RuntimeError(f'{channel}: missing receipts ({receipts}, minimum {count})')
 result=dict(identity,passed=True,elapsed_seconds=elapsed,acked_values=acked,ack_rate_per_second=acked/elapsed,max_observed_pending=maximum,final_backlog_drain_seconds=drain_seconds,samples=samples,dataway='mock',physical_power_loss_verified=False,receipts_by_path=dict(receipts),final_status=state)
 for line in docker('exec',name,'cat','/sys/fs/cgroup/cpu.stat',check=False).splitlines():
  key,_,value=line.partition(' ')
  if key=='usage_usec' and value.isdecimal():
   result['container_cpu_seconds']=int(value)/1000000
   break
 write(run/'result.json',result);print(json.dumps(result,indent=2),flush=True)
except BaseException as error:
 write(run/'failure.json',dict(identity,error=str(error),elapsed_seconds=time.monotonic()-started,acked=acked));raise
finally:
 (run/'gateway.log').write_text(docker('logs',name,check=False));docker('rm','-f',name,check=False)
