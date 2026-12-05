#!/usr/bin/env python3
"""Exercise report/preview/reload/watch via a real Linux service and mock DataWay."""
import copy,json,os,pathlib,re,socket,struct,subprocess,time
root=pathlib.Path(__file__).resolve().parents[1]
run=root/'test-results'/('configuration-'+time.strftime('%Y%m%d-%H%M%S'));run.mkdir(parents=True)
container='zbx-configuration-'+str(os.getpid());evidence={}
def docker(*args,check=True):
 p=subprocess.run(['docker',*map(str,args)],capture_output=True,text=True)
 if check and p.returncode:raise RuntimeError(p.stdout+p.stderr)
 return p
def wait(fn,seconds=15):
 deadline=time.time()+seconds;last=None
 while time.time()<deadline:
  try:
   value=fn()
   if value:return value
  except Exception as e:last=e
  time.sleep(.1)
 raise RuntimeError('timeout: '+str(last))
def cli(command,path='proxy.json',expect=True,*extra):
 p=docker('exec',container,'/src/bin/zabbix-proxy',command,'-config','/test/'+path,*extra,check=False)
 if expect and p.returncode:raise RuntimeError(p.stdout+p.stderr)
 if not expect and not p.returncode:raise RuntimeError('unexpected success: '+command)
 return json.loads(p.stdout) if p.stdout.strip() else None
def publish(name,content):
 temporary=run/(name+'.tmp');temporary.write_text(json.dumps(content) if isinstance(content,dict) else content);temporary.replace(run/name)
def status():
 result=cli('status')
 if 'configuration' not in result:raise RuntimeError('service management socket is not ready')
 return result
def config(mode='manual',factor='2'):
 return {'host_objects':{'enabled':False},'reload_mode':mode,'listen':'0.0.0.0:10051','admin':'0.0.0.0:10052','state_dir':'/test/state','dataway':{'url':'http://127.0.0.1:8080','token_file':'/test/token'},'imports':['template.json'],'templates':[{'name':'T','items':[{'key':'k','preprocessing':[{'type':'MULTIPLIER','parameters':[factor]}]}]}],'hosts':[{'host':'h','templates':['T'],'allowed_ips':['0.0.0.0/0']}]}
def exact(s,n):
 out=b''
 while len(out)<n:
  part=s.recv(n-len(out))
  if not part:raise RuntimeError('unexpected EOF')
  out+=part
 return out
def agent(payload):
 raw=json.dumps(payload).encode()
 with socket.create_connection(('127.0.0.1',port),timeout=5) as s:
  s.sendall(b'ZBXD\x01'+struct.pack('<II',len(raw),0)+raw);header=exact(s,13);return json.loads(exact(s,struct.unpack('<II',header[5:])[0]))
def push(key,value,identity):
 stamp=time.time_ns()
 response=agent({'request':'agent data','host':'h','session':'configuration','data':[{'key':key,'value':value,'id':identity,'clock':stamp//1000000000,'ns':stamp%1000000000}]})
 assert response['response']=='success',response
def sample(value,identity):push('k',value,identity)
def active_checks():return agent({'request':'active checks','host':'h','version':'7.0.32'})['data']
def received_uint(value):
 return any(row.get('uint_fields',{}).get('k')==value for row in
            map(json.loads,(run/'receipts.jsonl').read_text().splitlines()))
def trigger_receipts(kind):
 return [json.loads(line) for line in (run/'receipts.jsonl').read_text().splitlines() if json.loads(line).get('event_kind')==kind]
try:
 (run/'token').write_text('mock-private-token')
 exported={'zabbix_export':{'version':'7.0','templates':[{'template':'T','items':[{'key':'k','type':'ZABBIX_ACTIVE','value_type':'UNSIGNED','delay':'2s','preprocessing':[{'type':'MULTIPLIER','parameters':['100']}]}]}]}}
 publish('template.json',exported);publish('proxy.json',config())
 command='/src/bin/mock-dataway -listen 127.0.0.1:8080 -output /test/receipts.jsonl & exec /src/bin/zabbix-proxy run -config /test/proxy.json'
 docker('run','-d','--name',container,'-v',str(root)+':/src:ro','-v',str(run)+':/test','-p','127.0.0.1::10051','zabbix-proxy-dev','sh','-c',command)
 wait(status);port=int(docker('port',container,'10051/tcp').stdout.strip().split(':')[-1])
 report=cli('compatibility-report');assert report['status']=='ready' and report['fully_compatible'] is False
 item=next(o for o in report['objects'] if o['kind']=='item')
 trace=next(f for f in item['field_sources'] if f['field']=='preprocessing');assert trace['winner']['source']['kind']=='local' and trace['overridden'][0]['source']['kind']=='import'
 (run/'compatibility-report.json').write_text(json.dumps(report,indent=2));evidence['report_and_origins']='passed'
 checks=agent({'request':'active checks','host':'h','version':'7.0.32'});assert len(checks['data'])==1
 sample('3',1)
 wait(lambda:received_uint(6))
 before=status()['revision'];publish('candidate.json',config(factor='4'))
 preview=cli('preview-config','candidate.json');assert preview['active_revision']==before and preview['changes']
 assert status()['revision']==before
 publish('proxy.json',config(factor='4'))
 wait(lambda:status()['configuration']['pending'])
 applied=cli('reload-config','proxy.json',True,'-expected-hash',preview['plan_hash']);assert applied['plan_hash']==preview['plan_hash']
 assert status()['revision']>before
 (run/'preview.json').write_text(json.dumps(preview,indent=2));evidence['staging_preview_and_guarded_reload']='passed'
 stale=cli('reload-config','proxy.json',False,'-expected-hash',preview['plan_hash']);assert 'stale' in stale['error']
 evidence['stale_plan_rejected']='passed';sample('3',2)
 wait(lambda:received_uint(12))
 valid_revision=status()['revision'];publish('proxy.json',config(factor='5')|{'misspelled_option':True})
 wait(lambda:cli('status','proxy.json',True,'-state-dir','/test/state')['configuration']['using_last_valid'])
 active=cli('inspect-config','proxy.json',True,'-state-dir','/test/state','-active');assert active['active_revision']==valid_revision and active['view']=='active'
 (run/'active-during-invalid-source.json').write_text(json.dumps(active,indent=2));sample('3',3)
 assert cli('status','proxy.json',True,'-state-dir','/test/state')['revision']==valid_revision
 evidence['invalid_source_retains_active_config']='passed'
 publish('proxy.json',config(factor='5'));docker('kill','--signal','HUP',container)
 wait(lambda:status()['revision']>valid_revision);sample('3',4)
 wait(lambda:received_uint(15));evidence['sighup']='passed'
 # Restart into automatic mode, retaining the same WAL directory.
 publish('proxy.json',config(mode='auto',factor='5'));docker('restart',container);wait(status)
 port=int(docker('port',container,'10051/tcp').stdout.strip().split(':')[-1]);wait(lambda:agent({'request':'active checks','host':'h','version':'7.0.32'}))
 before=status()['revision'];publish('proxy.json',config(mode='auto',factor='6'))
 wait(lambda:status()['revision']>before);sample('3',5)
 wait(lambda:received_uint(18));evidence['automatic_main_file_reload']='passed'
 before=status()['revision'];exported['zabbix_export']['templates'][0]['items'][0]['delay']='3s';publish('template.json',exported)
 wait(lambda:status()['revision']>before)
 checks=agent({'request':'active checks','host':'h','version':'7.0.32'});assert checks['data'][0]['delay']=='3s';evidence['automatic_import_reload']='passed'
 # A genuinely missing file must remain an error, with the live WAL as baseline.
 missing=cli('preview-config','missing.json',False,'-state-dir','/test/state')
 assert missing['active_revision']==status()['revision'] and not missing['can_hot_reload']
 assert missing['report']['diagnostics'][0]['code']=='source_load'
 (run/'missing-source-preview.json').write_text(json.dumps(missing,indent=2))
 revision=status()['revision'];saved=(run/'proxy.json').read_text();(run/'proxy.json').rename(run/'proxy.absent')
 wait(lambda:cli('status','proxy.json',True,'-state-dir','/test/state')['configuration']['using_last_valid'])
 assert cli('status','proxy.json',True,'-state-dir','/test/state')['revision']==revision
 publish('proxy.json',json.loads(saved));wait(lambda:not status()['configuration']['using_last_valid'])
 evidence['missing_source_retains_live_baseline_and_recovers']='passed'
 baseline=status()['revision'];graph=status()['configuration']['active_hash']
 changed=config(mode='auto',factor='6');changed['dataway']['url']='http://127.0.0.1:9'
 publish('candidate.json',changed);destination_preview=cli('preview-config','candidate.json')
 assert destination_preview['can_hot_reload'] and destination_preview['dataway_change']['retarget']
 publish('proxy.json',changed);wait(lambda:status()['revision']>baseline)
 assert status()['configuration']['active_hash']==graph
 sample('13',6);wait(lambda:status()['outbox']>0)
 baseline=status()['revision'];publish('proxy.json',config(mode='auto',factor='6'))
 wait(lambda:status()['revision']>baseline and status()['outbox']==0)
 wait(lambda:received_uint(78))
 evidence['destination_hot_reload_and_backlog_retry']='passed'
 for name in ['compatibility-report.json','preview.json','active-during-invalid-source.json']:
  assert 'mock-private-token' not in (run/name).read_text()
 evidence['report_credentials_redacted']='passed'
 # Keep an active discovery graph while modifying an unrelated ordinary item.
 lld=config(mode='auto',factor='6')
 lld['macros']={'{$LIMIT}':'5'}
 lld['hosts'][0]['items']=[{'key':'discover','value_type':'text','discovery':{'lifetime':'60s','item_prototypes':[{'key':'row[{#N}]','value_type':'uint','delay':'2s'}],'trigger_prototypes':[{'id':'high','name':'High {#N}','expression':'last(//row[{#N}])>{$LIMIT}','severity':2}]}}]
 publish('proxy.json',lld);wait(lambda:any(v['key']=='discover' for v in active_checks()))
 push('discover','[{"{#N}":"a"}]',100)
 wait(lambda:any(v['key']=='row[a]' for v in active_checks()))
 row=next(v for v in active_checks() if v['key']=='row[a]');row_id=row['itemid']
 push('row[a]','8',101);wait(lambda:len(trigger_receipts('trigger_problem'))==1)
 problem=trigger_receipts('trigger_problem')[0]['point'];fault=re.search(r'(?:^|,)df_fault_id=([^, ]+)',problem).group(1)
 changed=copy.deepcopy(lld);changed['templates'][0]['items'][0]['preprocessing'][0]['parameters']=['7']
 publish('candidate.json',changed);preview=cli('preview-config','candidate.json')
 assert preview['discovered_objects_retained']==2 and preview['discovered_objects_reset']==0
 assert all(c['action']=='update' and c['object']=='k' for c in preview['changes'])
 (run/'discovery-preservation-preview.json').write_text(json.dumps(preview,indent=2))
 revision=status()['revision'];publish('proxy.json',changed);wait(lambda:status()['revision']>revision)
 assert next(v for v in active_checks() if v['key']=='row[a]')['itemid']==row_id
 active=cli('inspect-config','proxy.json',True,'-active')
 instances=[v for v in active['objects'] if v.get('effective',{}).get('discovery_parent')]
 assert len(instances)==2 and all(v['field_sources'][0]['winner']['source']['kind']=='discovery' for v in instances)
 assert len(trigger_receipts('trigger_problem'))==1
 evidence['unrelated_reload_preserves_lld']='passed'
 push('row[a]','0',102);wait(lambda:len(trigger_receipts('trigger_recovery'))==1)
 recovery=trigger_receipts('trigger_recovery')[0]['point'];assert re.search(r'(?:^|,)df_fault_id=([^, ]+)',recovery).group(1)==fault
 evidence['lld_problem_recovery_correlation']='passed'
 collision=copy.deepcopy(changed);collision['hosts'][0]['items'].append({'key':'row[a]','value_type':'uint'})
 publish('candidate.json',collision);blocked=cli('preview-config','candidate.json',False)
 assert blocked['report']['status']=='blocked' and not blocked['can_hot_reload'] and not blocked['plan_hash']
 assert any(d['code']=='discovery_collision' for d in blocked['report']['diagnostics'])
 macros=copy.deepcopy(changed);macros['macros']['{$LIMIT}']='9';publish('candidate.json',macros)
 macro_preview=cli('preview-config','candidate.json')
 assert macro_preview['discovered_objects_retained']==2 and macro_preview['discovered_objects_reset']==0,macro_preview
 assert (macro_preview['discovery_changes'][0]['action'],macro_preview['discovery_changes'][0]['reason'])==('retain','macro_context_changed'),macro_preview
 evidence['lld_collision_and_macro_change_preview']='passed'
 # Restoring a manual candidate is a no-op; a discovery revision invalidates a
 # previously staged plan, even when the source file itself did not change.
 manual=copy.deepcopy(changed);manual['reload_mode']='manual';publish('proxy.json',manual);docker('restart',container);wait(status)
 port=int(docker('port',container,'10051/tcp').stdout.strip().split(':')[-1]);wait(lambda:active_checks())
 assert next(v for v in active_checks() if v['key']=='row[a]')['itemid']==row_id
 pending=copy.deepcopy(manual);pending['templates'][0]['items'][0]['preprocessing'][0]['parameters']=['8'];publish('proxy.json',pending)
 wait(lambda:status()['configuration']['pending']);old_plan=status()['configuration']['pending_plan_hash']
 push('discover','[{"{#N}":"a"},{"{#N}":"b"}]',103)
 wait(lambda:status()['configuration']['pending_stale'])
 assert not status()['configuration'].get('pending_plan_hash')
 rejected=cli('reload-config','proxy.json',False,'-expected-hash',old_plan);assert 'stale' in rejected['error']
 revision=status()['revision'];publish('proxy.json',manual);wait(lambda:not status()['configuration']['pending'])
 assert status()['revision']==revision and not status()['configuration']['pending_stale']
 evidence['manual_restore_and_pending_revision']='passed'
 (run/'result.json').write_text(json.dumps(evidence,indent=2));print(run,flush=True);print(json.dumps(evidence,indent=2),flush=True)
finally:
 logs=docker('logs',container,check=False);(run/'service.log').write_text(logs.stdout+logs.stderr);docker('rm','-f',container,check=False)
