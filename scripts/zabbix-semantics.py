#!/usr/bin/env python3
"""Compare gateway semantics with an isolated official Zabbix 6.0, 7.0 or 7.4 server."""
import argparse,json,math,os,pathlib,secrets,socket,struct,subprocess,time,urllib.request
parser=argparse.ArgumentParser(description=__doc__)
parser.add_argument('--function-contracts-only',action='store_true',help='native string query, random and argument-boundary contracts')
parser.add_argument('--sequence-closure-only',action='store_true',help='exact Agent history, rate/dedup, MULTIPLE events and configuration changes')
parser.add_argument('--complex-combinations-only',action='store_true',help='capture/replay LLD Unknown filters, competing overrides and dependent macro combinations')
parser.add_argument('--identity-closure-only',action='store_true',help='capture/replay direct prototype identities, configured host rename and template deletion')
parser.add_argument('--configuration-matrix-only',action='store_true',help='capture/replay names, template graphs and rule mutation matrix')
parser.add_argument('--host-mutations-only',action='store_true',help='capture/replay host rename, template unlink and override transitions')
parser.add_argument('--host-graph-only',action='store_true',help='capture/replay discovered host inheritance and template refresh')
parser.add_argument('--event-edges-only',action='store_true',help='capture/replay multi-rule correlation, interface macros and deeper LLD')
parser.add_argument('--event-lld-only',action='store_true',help='capture/replay global event correlation, macro locations and nested LLD')
parser.add_argument('--expansion-only',action='store_true',help='capture/replay SNMP, macros, JS and nested LLD')
parser.add_argument('--availability-only',action='store_true',help='capture/replay passive Agent availability states')
parser.add_argument('--inventory-only',action='store_true',help='capture/replay host inventory and event macros')
parser.add_argument('--capture-only',action='store_true',help='capture native results without gateway comparison')
parser.add_argument('--stateful-only',action='store_true',help='capture/replay stateful preprocessing sequences, resets and restart')
parser.add_argument('--stl-only',action='store_true',help='capture/replay STL trend decomposition and anomaly rates')
parser.add_argument('--baseline-only',action='store_true',help='capture/replay seasonal baseline functions only')
parser.add_argument('--timezone',default='Etc/UTC',help='native server timezone for calendar semantics')
parser.add_argument('--execution-only',action='store_true',help='capture/replay predictive functions and event macros only')
parser.add_argument('--version',choices=['6.0','7.0','7.4'],default='7.0')
parser.add_argument('--replay-comparison',type=pathlib.Path,help='reuse captured official results and compare again against a real SNMP fixture')
parser.add_argument('--subnet',default='172.29.243.0/24')
args=parser.parse_args()
if args.capture_only and not (args.function_contracts_only or args.sequence_closure_only or args.complex_combinations_only or args.identity_closure_only or args.configuration_matrix_only or args.host_mutations_only or args.host_graph_only or args.event_edges_only or args.event_lld_only or args.expansion_only or args.inventory_only or args.availability_only):parser.error("--capture-only requires --host-mutations-only, --host-graph-only, --event-edges-only, --event-lld-only, --expansion-only, --inventory-only or --availability-only")
root=pathlib.Path(__file__).resolve().parents[1]
run=args.replay_comparison.resolve() if args.replay_comparison else root/'test-results'/('semantics-'+args.version+'-'+time.strftime('%Y%m%d-%H%M%S')+'-'+str(os.getpid()));run.mkdir(parents=True,exist_ok=bool(args.replay_comparison))
name='zbx-sem-'+str(os.getpid());containers=[];token=None
server_image='zabbix/zabbix-server-pgsql@sha256:6ca4aa514c4eca1629f21336cb7a2e36309cffe1ece9e1aeacd5f8860e240d9d';web_image='zabbix/zabbix-web-nginx-pgsql@sha256:c45d4bdc1cc226bea047d05f8ae1cd50fbe8d56e30e2b5024e2e85b9dc2814c9'
def docker(*args,check=True):
 p=subprocess.run(['docker',*map(str,args)],capture_output=True,text=True)
 if check and p.returncode:raise RuntimeError(p.stdout+p.stderr)
 return p.stdout.strip()
def launch(kind,image,env,port):
 container=name+'-'+kind
 args=['run','-d','--name',container,'--network',name,'--network-alias',kind]
 if kind=='server' and args_lld_clock:
  args+=['-v',str(args_lld_clock)+':/lld-test:ro','-e','LD_PRELOAD=/lld-test/clock.so']
 for v in env:args+=['-e',v]
 if port:args+=['-p','127.0.0.1::'+port]
 docker(*args,image);containers.append(container);return container
def wait(fn,seconds=180):
 deadline=time.time()+seconds;last=None
 while time.time()<deadline:
  try:
   v=fn()
   if v:return v
  except Exception as e:last=e
  time.sleep(.5)
 raise RuntimeError('timed out: '+str(last))
def api(method,params):
 if method=='history.push' and args.version=='6.0':
  ids=[row['itemid'] for row in params]
  items=api('item.get',{'itemids':ids,'output':['itemid','key_','hostid']})
  owners={row['itemid']:row['hostid'] for row in items}
  keys={row['itemid']:row['key_'] for row in items}
  missing=[id for id in ids if id not in keys]
  if missing:
   rules=api('discoveryrule.get',{'itemids':missing,'output':['itemid','key_','hostid']})
   owners.update({row['itemid']:row['hostid'] for row in rules})
   keys.update({row['itemid']:row['key_'] for row in rules})
  if any(id not in keys for id in ids):raise RuntimeError('native fixture references an unknown item ID')
  hostnames={row['hostid']:row['host'] for row in api('host.get',{'hostids':list(set(owners.values())),'output':['hostid','host']})}
  response=None
  for row in params:
   sample=dict({'host':hostnames[owners[row['itemid']]],'key':keys[row['itemid']]},**{k:v for k,v in row.items() if k!='itemid'})
   def send_value():
    value=trapper({'request':'sender data','data':[sample]})
    return value if 'failed: 0;' in value.get('info','') else None
   response=wait(send_value)
  return response
 body={'jsonrpc':'2.0','id':1,'method':method,'params':params}
 headers={'Content-Type':'application/json'}
 if token:
  if args.version=='7.4':headers['Authorization']='Bearer '+token
  else:body['auth']=token
 request=urllib.request.Request(url,json.dumps(body).encode(),headers)
 with urllib.request.urlopen(request,timeout=10) as response:r=json.load(response)
 if 'error' in r:raise RuntimeError(method+': '+json.dumps(r['error']))
 return r['result']
def exact(sock,n):
 out=b''
 while len(out)<n:
  chunk=sock.recv(n-len(out))
  if not chunk:raise RuntimeError('server EOF')
  out+=chunk
 return out
def trapper(data,check=True):
 raw=json.dumps(data).encode()
 with socket.create_connection(('127.0.0.1',server_port),timeout=30) as sock:
  sock.sendall(b'ZBXD\x01'+struct.pack('<II',len(raw),0)+raw)
  header=exact(sock,13);size=struct.unpack('<II',header[5:])[0]
  response=json.loads(exact(sock,size))
 if check and response.get('response')!='success':raise RuntimeError(response)
 return response['data'] if 'data' in response else response
def launch_snmp():
  snmp_container=name+'-snmp'
  snmp_config='agentAddress udp:0.0.0.0:161\nsysName FixtureDevice\nsysLocation Rack-A\nsysContact 中文\nrocommunity semantic-public\ncreateUser semantic-user SHA256 authentication-secret AES privacy-secret\nrouser semantic-user priv\n'
  docker('run','-d','--name',snmp_container,'--network',name,'--network-alias','snmp','-e','MIBS=','zabbix-proxy-dev','sh','-c',"printf '%s' "+__import__('shlex').quote(snmp_config)+" >/tmp/snmpd.conf; exec snmpd -f -Lo -C -c /tmp/snmpd.conf")
  containers.append(snmp_container)
def events(trigger):return api('event.get',{'objectids':[trigger],'source':0,'object':0,'output':['eventid','value','r_eventid'],'selectTags':'extend','sortfield':'eventid','sortorder':'ASC'})
def open_count(trigger,count):
 rows=events(trigger)
 return rows if len([r for r in rows if r['value']=='1' and r.get('r_eventid','0')=='0'])==count else None
def capture_predictions(host):
 # Predictive functions: fixed source series; capture each native evaluation clock.
 prediction_clock=int(time.time());prediction_ids={};prediction_samples=[]
 datasets={'linear':[10+2*i for i in range(8)],'curved':[(i-4)**2+1 for i in range(8)],'positive':[3,5,4,9,8,12,15,20],'flat':[7]*8,'negative':[-5,-4,-3,-2,-1,0,1,2],'single':[7],'empty':[]}
 for key,values in datasets.items():
  key='prediction.'+key
  prediction_ids[key]=api('item.create',{'hostid':host,'name':key,'key_':key,'type':2,'value_type':0})['itemids'][0]
  prediction_samples += [{'key':key,'value':str(value),'clock':prediction_clock-80+10*i,'ns':0,'type':'float'} for i,value in enumerate(values)]
 prediction_formulas={}
 for fit in ['linear','polynomial1','polynomial2','polynomial3','polynomial4','polynomial5','polynomial6','exponential','logarithmic','power']:
  for mode in ['value','min','max','delta','avg']:
   prediction_formulas[fit+'-'+mode]='forecast(//prediction.positive,#8,30,"'+fit+'","'+mode+'")'
  prediction_formulas[fit+'-timeleft']='timeleft(//prediction.positive,#8,40,"'+fit+'")'
 for key,formula in {
  'past-horizon':'forecast(//prediction.curved,#8,-40,"polynomial2","min")',
  'curve-maximum':'forecast(//prediction.curved,#8,-40,"polynomial2","max")',
  'curve-delta':'forecast(//prediction.curved,#8,-40,"polynomial2","delta")',
  'curve-average':'forecast(//prediction.curved,#8,-40,"polynomial2","avg")',
  'shifted':'forecast(//prediction.linear,#3:now-20s,15)',
  'period':'forecast(//prediction.linear,120s,10)',
  'single':'forecast(//prediction.single,#1,30,"power","avg")',
  'single-delta':'forecast(//prediction.single,#1,30,"polynomial6","delta")',
  'empty':'forecast(//prediction.empty,#1,30)',
  'insufficient':'forecast(//prediction.linear,#2,30,"polynomial6")',
  'negative-exp':'forecast(//prediction.negative,#8,30,"exponential")',
  'zero-horizon':'forecast(//prediction.linear,#8,0,"linear","delta")',
  'already-passed':'timeleft(//prediction.linear,#8,1)',
  'never-reached':'timeleft(//prediction.flat,#8,10)',
  'single-reached':'timeleft(//prediction.single,#1,7)',
  'single-unreachable':'timeleft(//prediction.single,#1,8)',
  'empty-timeleft':'timeleft(//prediction.empty,#1,10)',
  'negative-threshold':'timeleft(//prediction.negative,#8,-8)'
 }.items():prediction_formulas[key]=formula
 prediction_calcs={key:api('item.create',{'hostid':host,'name':key,'key_':'prediction.result['+str(i)+']','type':15,'status':1,'value_type':0,'delay':'1s','params':formula})['itemids'][0] for i,(key,formula) in enumerate(prediction_formulas.items())}
 api('history.push',[dict({'itemid':prediction_ids[row['key']]},**{k:v for k,v in row.items() if k not in ['key','type']}) for row in prediction_samples])
 def prediction_results():
  rows=api('item.get',{'itemids':list(prediction_calcs.values()),'output':['itemid','lastvalue','lastclock','state','error']});indexed={row['itemid']:row for row in rows}
  (run/'prediction-runtime.json').write_text(json.dumps(indexed,indent=2))
  return indexed if all(id in indexed and int(indexed[id].get('lastclock',0))>=prediction_clock and indexed[id]['state']=='0' for id in prediction_calcs.values()) else None
 def stored_prediction_samples():
  rows=api('history.get',{'history':0,'itemids':list(prediction_ids.values()),'output':['itemid','clock','ns','value']})
  indexed={(row['itemid'],int(row['clock'])):int(row['ns']) for row in rows}
  return indexed if all((prediction_ids[row['key']],row['clock']) in indexed for row in prediction_samples) else None
 prediction_ns=wait(stored_prediction_samples)
 # A valid forecast on empty history is -1. Enable the calculated items only
 # after all source rows are visible, so their first evaluation uses the seed.
 api('item.update',[{'itemid':id,'status':0} for id in prediction_calcs.values()])
 prediction_results=wait(prediction_results)
 (run/'prediction-history.json').write_text(json.dumps(api('history.get',{'history':0,'itemids':list(prediction_ids.values()),'output':'extend'}),indent=2))
 for row in prediction_samples:row['ns']=prediction_ns[(prediction_ids[row['key']],row['clock'])]
 (run/'prediction.json').write_text(json.dumps({'version':args.version,'keys':list(prediction_ids),'samples':prediction_samples,'vectors':[{'name':key,'formula':formula,'clock':int(prediction_results[prediction_calcs[key]]['lastclock']),'value':prediction_results[prediction_calcs[key]]['lastvalue']} for key,formula in prediction_formulas.items()]},indent=2))

def capture_event_macros(group):
 # Event macro contexts: functions, wrappers, logs and wall-clock generation time.
 macro_cases=[]
 macro_definitions=[
  {'key':'macro.numeric','type':'uint','title':'F={FUNCTION.VALUE1}/{FUNCTION.VALUE2}/{FUNCTION.VALUE};E={?count(/macro.events/macro.numeric,#1)-last(/macro.events/macro.numeric)};fmt={{?last(/macro.events/macro.numeric)/7}.fmtnum(3)};quoted={?length("abc")};u={$LIMIT};time={TIME};ts={TIMESTAMP};day={{TIME}.fmttime("%w")};date={ITEM.VALUE.DATE};stamp={ITEM.VALUE.TIMESTAMP}','expression':'last(/macro.events/macro.numeric)>0 and count(/macro.events/macro.numeric,#1)>0','values':['3','0']},
  {'key':'eventlog[Application]','type':'log','title':'source={ITEM.LOG.SOURCE};severity={ITEM.LOG.NSEVERITY}/{ITEM.LOG.SEVERITY};id={ITEM.LOG.EVENTID};date={ITEM.LOG.DATE};time={ITEM.LOG.TIME};stamp={ITEM.LOG.TIMESTAMP};source1={ITEM.LOG.SOURCE1};severity1={ITEM.LOG.NSEVERITY1}/{ITEM.LOG.SEVERITY1};id1={ITEM.LOG.EVENTID1};stamp1={ITEM.LOG.TIMESTAMP1};value={ITEM.VALUE}','expression':'find(/macro.events/eventlog[Application],,"like","Stopping")=1','values':['Stopping','Starting']},
  {'key':'macro.fallback','type':'uint','title':'','name':'Fallback {FUNCTION.VALUE1} {?last(/macro.events/macro.fallback)} {TIME} {ITEM.VALUE}','expression':'last(/macro.events/macro.fallback)>0','values':['3','0']}
 ]
 macro_host=api('host.create',{'host':'macro.events','groups':[{'groupid':group}],'macros':[{'macro':'{$LIMIT}','value':'17'}]})['hostids'][0]
 for index,case in enumerate(macro_definitions):
  if args.version=='7.4' and case['key']=='macro.fallback':
   case['name']+=';ts={TIMESTAMP}'
  item=api('item.create',{'hostid':macro_host,'name':case['key'],'key_':case['key'],'type':7 if case['type']=='log' else 2,'value_type':2 if case['type']=='log' else 3,'delay':'60s' if case['type']=='log' else '0'})['itemids'][0]
  trigger=api('trigger.create',{'description':case.get('name',case['key']),'event_name':case['title'],'expression':case['expression']})['triggerids'][0]
  time.sleep(3);steps=[]
  for sequence,value in enumerate(case['values']):
   # Keep the sample timestamp distinct from the server's macro expansion time.
   clock=int(time.time())-30;sample={'value':value,'clock':clock,'ns':sequence+1}
   if case['type']=='log':
    sample.update(source='Provider',severity=4,eventid=4625,timestamp=1700000000)
    wait(lambda:'failed: 0;' in trapper({'request':'agent data','host':'macro.events','session':'abcdef0123456789abcdef0123456789','version':version,'variant':1,'data':[dict({'host':'macro.events','itemid':item,'id':sequence+1,'key':case['key']},**sample)]}).get('info',''))
   else:api('history.push',[dict({'itemid':item},**sample)])
   wait(lambda:open_count(trigger,1 if sequence==0 else 0));steps.append(sample)
  rows=api('event.get',{'objectids':[trigger],'source':0,'object':0,'output':['eventid','value','name','clock','ns'],'sortfield':'eventid','sortorder':'ASC'})
  macro_cases.append(dict(case,steps=steps,events=rows))
 (run/'event-macros.json').write_text(json.dumps({'version':args.version,'cases':macro_cases},indent=2))

def capture_baselines(host):
 # Seed actual native trend tables before creating calculated items. This isolates
 # trend execution from hour-long ingestion flushes; it is not Agent acceptance.
 clock=int(time.time());hour=clock//3600*3600;ids={};seeds=[]
 definitions=[('baseline.float','float','wave',hour-4*366*86400,hour+100*86400,[]),
  ('baseline.uint','uint','wave',hour-4*366*86400,hour+100*86400,[]),
  ('baseline.gaps','float','wave',hour-12*86400,hour,[hour-25*3600,hour-73*3600]),
  ('baseline.current_missing','float','wave',hour-12*86400,hour,[hour-3600]),
  ('baseline.flat','float','flat',hour-12*86400,hour,[]),
  ('baseline.tiny','float','tiny',hour-12*86400,hour,[]),
  ('baseline.empty','float','wave',hour,hour,[]),
  ('baseline.only_current','float','wave',hour-3600,hour,[])]
 for key,kind,shape,start,end,skip in definitions:
  id=api('item.create',{'hostid':host,'name':key,'key_':key,'type':2,'value_type':3 if kind=='uint' else 0,'trends':'3650d'})['itemids'][0];ids[key]=id
  seeds.append({'key':key,'type':kind,'shape':shape,'start':start,'end':end,'skip':skip})
  if start==end:continue
  value='7' if shape=='flat' else '(7+(clock/3600%2)*0.0000001)' if shape=='tiny' else '(clock/3600%97+1)'+('' if kind=='uint' else '+0.25')
  where=' and clock not in ('+','.join(map(str,skip))+')' if skip else ''
  sql=f"insert into {'trends_uint' if kind=='uint' else 'trends'} (itemid,clock,num,value_min,value_avg,value_max) select {id},clock,1+(clock/3600%3),{value},{value},{value}+1 from generate_series({start},{end-3600},3600) as clock where true{where};"
  result=subprocess.run(['docker','exec','-i',name+'-db','psql','-U','zabbix','-d','zabbix','-v','ON_ERROR_STOP=1'],input=sql,capture_output=True,text=True)
  if result.returncode:raise RuntimeError(result.stdout+result.stderr)
 formulas={}
 periods=[('hourly','2h:now/h','h',4),('daily','2h:now/h','d',4),('weekly','1d:now/d','w',3),('monthly','1d:now/d','M',6),('yearly','1d:now/d','y',3),('iso-year','1w:now/w','y',3),('iso-week53','1w:now/w+9w','y',2),('monthend','1d:now/d-8d','M',3),('overlap','2d:now/d','d',3)]
 if args.timezone=='America/New_York':
  from datetime import date,datetime,timedelta
  from zoneinfo import ZoneInfo
  today=datetime.now(ZoneInfo(args.timezone)).date()
  for label,month,day in [('spring',3,8),('fall',11,1)]:
   first=date(today.year,month,day);end=first+timedelta(days=(6-first.weekday())%7+1)
   days=(today-end).days;shift='now/d'+('-' if days>=0 else '+')+str(abs(days))+'d'
   periods.append(('dst-'+label,'1d:'+shift,'w',3))
 for kind in ['float','uint']:
  for label,period,season,count in periods:
   for fn in ['baselinewma','baselinedev']:formulas[fn+'-'+kind+'-'+label]=f'{fn}(//baseline.{kind},{period},"{season}",{count})'
 for key in ['gaps','current_missing','flat','tiny','empty','only_current']:
  for fn in ['baselinewma','baselinedev']:formulas[fn+'-'+key]=f'{fn}(//baseline.{key},1h:now/h,"d",5)'
 calcs={}
 for key,formula in formulas.items():
  try:calcs[key]=api('item.create',{'hostid':host,'name':key,'key_':'baseline.calc.'+key,'type':15,'value_type':0,'delay':'1s','params':formula})['itemids'][0]
  except RuntimeError as error:raise RuntimeError(formula+': '+str(error)) from error
 def collected():
  rows=api('item.get',{'itemids':list(calcs.values()),'output':['itemid','state','error','lastclock','lastvalue']});indexed={r['itemid']:r for r in rows}
  (run/'baseline-runtime.json').write_text(json.dumps(indexed,indent=2))
  return indexed if all(id in indexed and (int(indexed[id]['lastclock'])>0 or indexed[id]['state']=='1') for id in calcs.values()) else None
 rows=wait(collected)
 if int(time.time())//3600*3600!=hour:raise RuntimeError('hour boundary crossed during baseline capture; rerun for a consistent fixture')
 vectors=[{'name':key,'formula':formula,'clock':int(rows[calcs[key]]['lastclock']) or int(time.time()),'known':rows[calcs[key]]['state']=='0','value':rows[calcs[key]]['lastvalue'],'error':rows[calcs[key]]['error']} for key,formula in formulas.items()]
 (run/'baseline.json').write_text(json.dumps({'version':args.version,'timezone':args.timezone,'seeds':seeds,'vectors':vectors},indent=2))

def capture_stl(host):
 clock=int(time.time());hour=clock//3600*3600;seeds=[];ids={}
 datasets={
  'wave':[100+(i%24)*2+(i//24)*3+(40 if i>=94 else 0) for i in range(100)],
  'ramp':[10+i*2+(i%4)*.25 for i in range(100)],
  'flat':[7]*100,'zero':[0]*100,
  'leading':[None]*5+[100+i%6 for i in range(95)],
  'gaps':[None if i in [3,4,23,24,50,51,52,89] else 100+(i%24)*2+(40 if i>=96 else 0) for i in range(100)],
  'trailing':[100+i%6 for i in range(95)]+[None]*5,
  'sparse':[None]*49+[7]+[None]*50,
  'empty':[None]*100,'short':[10,20,30,40],
  'huge':[18446744073709551600+(i%10) for i in range(100)]}
 anchors={};dst_periods={}
 if args.timezone=='America/New_York':
  from datetime import date,datetime,timedelta
  from zoneinfo import ZoneInfo
  zone=ZoneInfo(args.timezone);today=datetime.now(zone).date()
  for shape,month,day in [('dst-spring',3,8),('dst-fall',11,1)]:
   first=date(today.year,month,day);boundary=first+timedelta(days=(6-first.weekday())%7+1)
   anchors[shape]=int(datetime.combine(boundary,datetime.min.time(),zone).timestamp())
   offset=(today-boundary).days;dst_periods[shape]='1d:now/d'+('-' if offset>=0 else '+')+str(abs(offset))+'d'
   datasets[shape]=[100+(i%24)*2+(30 if i>=65 else 0) for i in range(72)]
 for shape,values in datasets.items():
  for kind in (['uint'] if shape=='huge' else ['float','uint'] if shape in ['wave','flat','zero','gaps'] else ['float']):
   key='stl.'+shape+'.'+kind;item=api('item.create',{'hostid':host,'name':key,'key_':key,'type':2,'value_type':3 if kind=='uint' else 0,'trends':'3650d'})['itemids'][0];ids[key]=item
   rows=[];samples=[]
   for i,value in enumerate(values):
    if value is None:continue
    if kind=='uint':value=int(value)
    stamp=anchors.get(shape,hour)-(len(values)-i)*3600;count=1+i%3;samples.append({'clock':stamp,'value':str(value),'count':count})
    rows.append(f'({item},{stamp},{count},{value},{value},{value})')
   if rows:
    sql='insert into '+('trends_uint' if kind=='uint' else 'trends')+' (itemid,clock,num,value_min,value_avg,value_max) values '+','.join(rows)+';'
    result=subprocess.run(['docker','exec','-i',name+'-db','psql','-U','zabbix','-d','zabbix','-v','ON_ERROR_STOP=1'],input=sql,capture_output=True,text=True)
    if result.returncode:raise RuntimeError(result.stdout+result.stderr)
   seeds.append({'key':key,'type':kind,'samples':samples})
 formulas={};expected_known={}
 for key in ids:
  n=4 if '.short.' in key else 100;shape=key.split('.')[1]
  detection=6 if shape in dst_periods else min(n,10)
  for algorithm in ['mad','stddevpop','stddevsamp']:
   label=key+'-'+algorithm
   period=dst_periods.get(shape,str(n)+'h:now/h')
   formulas[label]=f'trendstl(//{key},{period},{detection}h,2h,3,"{algorithm}")'
   expected_known[label]='.empty.' not in key and '.short.' not in key
  if '.wave.' in key:
   for label,period,detect,season,options in [
    ('default','100h:now/h','10h','24h',''),('empty-options','100h:now/h','10h','24h',',,,'),('quoted-options','100h:now/h','"90m"','"150m"',',"2.1000","stddevpop","10"'),('whole','100h:now/h','100h','24h',',2.1,"mad"'),
    ('shift','90h:now/h-10h','20h','24h',',3,"stddevpop"'),
    ('span7','100h:now/h','10h','24h',',3,"mad",7'),('span10','100h:now/h','10h','24h',',3,"stddevsamp",10'),
    ('span61','100h:now/h','90m','150m',',3,,61'),('span-max','100h:now/h','10h','2h',',3,,2147483647'),
    ('calendar','1d:now/d','6h','2h',',3,"stddevpop"'),('boundary','9h:now/h','5h','4h',',3,"mad",7')]:
    case=key+'-'+label;formulas[case]=f'trendstl(//{key},{period},{detect},{season}{options})';expected_known[case]=True
 calcs={}
 for key,formula in formulas.items():
  try:calcs[key]=api('item.create',{'hostid':host,'name':key,'key_':'calc.'+key,'type':15,'value_type':0,'delay':'1s','params':formula})['itemids'][0]
  except RuntimeError as error:raise RuntimeError(formula+': '+str(error)) from error
 def collected():
  rows=api('item.get',{'itemids':list(calcs.values()),'output':['itemid','state','error','lastclock','lastvalue']});indexed={row['itemid']:row for row in rows}
  (run/'stl-runtime.json').write_text(json.dumps(indexed,indent=2))
  return indexed if all(id in indexed and (int(indexed[id]['lastclock'])>0 or indexed[id]['state']=='1') for id in calcs.values()) else None
 results=wait(collected)
 if int(time.time())//3600*3600!=hour:raise RuntimeError('hour boundary crossed during STL capture; rerun')
 vectors=[]
 for key,formula in formulas.items():
  row=results[calcs[key]];known=row['state']=='0'
  if known!=expected_known[key]:raise RuntimeError('unexpected native STL state: '+formula+': '+json.dumps(row))
  vectors.append({'name':key,'formula':formula,'clock':int(row['lastclock']) or clock,'known':known,'value':row['lastvalue'],'error':row['error']})
 (run/'stl.json').write_text(json.dumps({'version':args.version,'timezone':args.timezone,'seeds':seeds,'vectors':vectors},indent=2))

def capture_stateful_preprocessing(group):
 global server_port
 host_name='stateful.preproc'
 host=api('host.create',{'host':host_name,'groups':[{'groupid':group}]})['hostids'][0]
 marker=api('item.create',{'hostid':host,'name':'cache marker','key_':'cache.marker','type':7,'value_type':3,'delay':'1s'})['itemids'][0]
 probe=api('item.create',{'hostid':host,'name':'preprocessing marker','key_':'preproc.marker','type':2,'value_type':3})['itemids'][0]
 generation=1
 last_sync=0
 def cache_ready():
  result=trapper({'request':'active checks','host':host_name},check=False)
  return any(row.get('key')=='cache.marker' and str(row['delay']).removesuffix('s')==str(generation) for row in (result if isinstance(result,list) else result.get('data',[])))
 def sync_config(change=None):
  nonlocal generation,last_sync
  # 6.0 identifies preprocessing cache revisions with second-resolution timestamps.
  if args.version=='6.0':wait(lambda:int(time.time())>last_sync)
  generation+=1
  changes=[{'itemid':marker,'delay':str(generation)+'s'},
           {'itemid':probe,'preprocessing':[{'type':1,'params':str(generation),'error_handler':0,'error_handler_params':''}]}]
  if change:changes.append(change)
  api('item.update',changes)
  docker('exec',server,'zabbix_server','-R','config_cache_reload')
  wait(cache_ready)
  # An active-check response only observes the configuration cache. Exercise a
  # separate item so the preprocessing manager observes this same revision
  # without changing the history of the item under comparison.
  def preprocessing_ready():
   trapper({'request':'sender data','data':[{'host':host_name,'key':'preproc.marker','value':'1'}]})
   rows=api('item.get',{'itemids':[probe],'output':['lastvalue']})
   return rows and rows[0]['lastvalue']==str(generation)
  wait(preprocessing_ready)
  last_sync=int(time.time())
 def step(kind,params=None,on_fail=None):
  row={'type':kind,'parameters':params or []}
  if on_fail:row.update(on_fail=on_fail,error_value='7' if on_fail!='discard' else '')
  return row
 kinds={'SIMPLE_CHANGE':9,'CHANGE_PER_SECOND':10,'DISCARD_UNCHANGED':19,'DISCARD_UNCHANGED_HEARTBEAT':20,'ERROR_FIELD_REGEX':18,'VALIDATE_REGEX':14,'MULTIPLIER':1,'STR_REPLACE':25}
 def native_steps(steps):return [{'type':kinds[row['type']],'params':'\n'.join(row['parameters']),'error_handler':{None:0,'discard':1,'value':2,'error':3}[row.get('on_fail')],'error_handler_params':row.get('error_value','')} for row in steps]
 cases=[]
 def add(label,kind,steps,values,actions=None):
  seq=[{'value':str(value),'clock':i*3,'ns':0} for i,value in enumerate(values)]
  for index,action in (actions or {}).items():seq[index].update(action)
  cases.append({'name':label,'type':kind,'steps':steps,'samples':seq})
 for kind in ['uint','float']:
  for fn in ['SIMPLE_CHANGE','CHANGE_PER_SECOND']:
   add(kind+'-'+fn+'-error',kind,[step(fn)],[100,110,'bad',130,140])
 for mode in ['value','discard','error']:
  add('first-error-'+mode,'uint',[step('SIMPLE_CHANGE',on_fail=mode)],['bad',100,110,120])
 add('downstream-error','uint',[step('SIMPLE_CHANGE'),step('ERROR_FIELD_REGEX',['^5$','error'])],[100,110,115,120,130])
 add('skipped-downstream','uint',[step('DISCARD_UNCHANGED'),step('SIMPLE_CHANGE')],[100,110,110,120,130])
 for fn in ['DISCARD_UNCHANGED','DISCARD_UNCHANGED_HEARTBEAT']:
  add(fn+'-error','text',[step(fn,['1h'] if fn.endswith('HEARTBEAT') else []),step('VALIDATE_REGEX',['^ok$'])],['ok','ok','bad','ok','other','ok'])
 add('upstream-error','text',[step('VALIDATE_REGEX',['^ok$']),step('DISCARD_UNCHANGED')],['ok','bad','ok','bad','ok'])
 a=[step('SIMPLE_CHANGE')];b=[step('SIMPLE_CHANGE'),step('MULTIPLIER',['2'])]
 add('rules-A-B-A','uint',a,[100,110,120,130,140,150,160],{2:{'steps':b},4:{'steps':a}})
 add('delta-restart','uint',a,[100,110,120,130],{2:{'restart':True}})
 add('throttle-restart','text',[step('DISCARD_UNCHANGED')],['ok','ok','ok'],{2:{'restart':True}})
 add('rules-without-intermediate-value','uint',a,[100,110,120,130],{2:{'changes':[[],a]}})
 add('delta-final-conversion','uint',[step('SIMPLE_CHANGE'),step('STR_REPLACE',['10','bad'])],[100,110,130,160])
 add('delta-agent-unsupported','uint',a,[100,110,'unavailable',130,140],{2:{'state':1}})
 for case in cases:
  case['itemid']=api('item.create',{'hostid':host,'name':case['name'],'key_':case['name'],'type':2,'value_type':{'uint':3,'float':0,'text':4}[case['type']],'preprocessing':native_steps(case['steps'])})['itemids'][0]
 sync_config();base=int(time.time())-600
 for case in cases:
  item=case['itemid'];native_type={'uint':3,'float':0,'text':4}[case['type']]
  for index,sample in enumerate(case['samples']):
   sample['clock']+=base
   if index and ('steps' in sample or 'changes' in sample or sample.get('restart')):
    previous=case['samples'][index-1]
    wait(lambda:api('history.get',{'itemids':[item],'history':native_type,'output':['clock'],'time_from':previous['clock'] if not case['name'].startswith('throttle') else base}))
   for steps in sample.get('changes',[]):
    sync_config({'itemid':item,'preprocessing':native_steps(steps)})
   if 'steps' in sample:
    sync_config({'itemid':item,'preprocessing':native_steps(sample['steps'])})
   if sample.get('restart'):
    docker('restart',server);server_port=int(wait(lambda:docker('port',server,'10051/tcp')).split(':')[-1]);wait(cache_ready)
   if sample.get('state'):
    trapper({'request':'sender data','data':[{'host':host_name,'key':case['name'],'clock':sample['clock'],'ns':sample['ns'],'value':sample['value'],'state':1}]})
   else:api('history.push',[{'itemid':item,'clock':sample['clock'],'ns':sample['ns'],'value':sample['value']}])
  last=case['samples'][-1]
  def collected():
   rows=api('history.get',{'itemids':[item],'history':native_type,'output':['clock','ns','value'],'sortfield':['clock']})
   return rows if any(int(row['clock'])==last['clock'] and int(row['ns'])==last['ns'] for row in rows) else None
  rows=wait(collected)
  case['history']=[{'clock':int(row['clock']),'ns':int(row['ns']),'value':row['value']} for row in sorted(rows,key=lambda r:(int(r['clock']),int(r['ns'])))]
  print('STATEFUL',case['name'],json.dumps(case['history']),flush=True)
 (run/'stateful-preprocessing.json').write_text(json.dumps({'version':args.version,'cases':cases},indent=2))

def compare_gateway():
 original=run/'host-prototype-native-export.json'
 if original.exists():
  export=json.loads(original.read_text())
  rule=export['zabbix_export']['hosts'][0]['discovery_rules'][0]
  rule['type']='ZABBIX_ACTIVE';rule['delay']='60s'
  (run/'host-prototype-export.json').write_text(json.dumps(export,indent=2))
 return docker('run','--rm','--network',('none' if (args.function_contracts_only or args.sequence_closure_only or args.complex_combinations_only or args.identity_closure_only or args.configuration_matrix_only or args.host_mutations_only or args.host_graph_only or args.event_edges_only or args.event_lld_only or args.expansion_only or args.availability_only or args.inventory_only or args.execution_only or args.baseline_only or args.stl_only or args.stateful_only) and args.replay_comparison else name),'-e','ZABBIX_NATIVE_VECTORS=/evidence/vectors.json','-v',str(root)+':/src','-v',str(run)+':/evidence','-v',str(pathlib.Path.home()/'go/pkg/mod')+':/go/pkg/mod','-v','zabbix-proxy-go-build:/root/.cache/go-build','zabbix-proxy-dev','go','test','-race','-v','./internal/engine','./internal/gateway','./internal/store','-run',('^TestNativeFunctionContractsComparison$' if args.function_contracts_only else '^TestNativeSequenceClosureComparison$' if args.sequence_closure_only else '^TestNativeComplexCombinationsComparison$' if args.complex_combinations_only else '^TestNativeIdentityClosureComparison$' if args.identity_closure_only else '^TestNativeConfigurationMatrixComparison$' if args.configuration_matrix_only else '^TestNativeHostMutationsComparison$' if args.host_mutations_only else '^TestNativeHostGraphComparison$' if args.host_graph_only else '^TestNativeEventEdgesComparison$' if args.event_edges_only else '^TestNativeEventLLDComparison$' if args.event_lld_only else '^TestNativeExpansionComparison$' if args.expansion_only else '^TestNativePassiveAvailabilityComparison$' if args.availability_only else '^TestNativeInventoryComparison$' if args.inventory_only else '^TestNativeStatefulPreprocessingComparison$' if args.stateful_only else '^TestNativeSTLComparison$' if args.stl_only else '^TestNativeBaselineComparison$' if args.baseline_only else '^TestNative(Prediction|EventMacros)Comparison$' if args.execution_only else '^TestNative(Preprocessing|StatefulPreprocessing|History|SNMP|SNMPTrap|HostPrototype|TriggerLifecycle|EventConfiguration|Prediction|EventMacros|Baseline|STL)Comparison$'),'-count=1')
if args.replay_comparison and (args.function_contracts_only or args.sequence_closure_only or args.complex_combinations_only or args.identity_closure_only or args.configuration_matrix_only or args.host_mutations_only or args.host_graph_only or args.event_edges_only or args.event_lld_only or args.expansion_only or args.availability_only or args.inventory_only or args.execution_only or args.baseline_only or args.stl_only or args.stateful_only):
 comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison)
 result=json.loads((run/'result.json').read_text()) if (run/'result.json').exists() else {}
 result.update(gateway_comparison='passed',comparison_replay=True)
 result['function_contracts_only' if args.function_contracts_only else 'sequence_closure_only' if args.sequence_closure_only else 'complex_combinations_only' if args.complex_combinations_only else 'identity_closure_only' if args.identity_closure_only else 'configuration_matrix_only' if args.configuration_matrix_only else 'host_mutations_only' if args.host_mutations_only else 'host_graph_only' if args.host_graph_only else 'event_edges_only' if args.event_edges_only else 'event_lld_only' if args.event_lld_only else 'expansion_only' if args.expansion_only else 'availability_only' if args.availability_only else 'inventory_only' if args.inventory_only else 'stateful_only' if args.stateful_only else 'stl_only' if args.stl_only else 'baseline_only' if args.baseline_only else 'execution_only']=True
 (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
if args.replay_comparison:
 evidence=json.loads((run/'native.json').read_text())
 if not evidence['version'].startswith(args.version+'.'):raise RuntimeError('capture version does not match selected version')
 try:
  docker('network','create','--subnet',args.subnet,name)
  launch_snmp()
  wait(lambda:docker('exec',containers[0],'snmpget','-v2c','-c','semantic-public','-t','1','127.0.0.1','.1.3.6.1.2.1.1.5.0'))
  comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison)
  evidence.update(gateway_comparison='passed',comparison_replay=True,preprocessing_vectors=len(json.loads((run/'vectors.json').read_text())),extended_history_vectors=len(json.loads((run/'extended-history.json').read_text())['vectors']),lifecycle_cases=list(json.loads((run/'lifecycles.json').read_text())),snmp_items=len(json.loads((run/'snmp-values.json').read_text())),snmp_trap=True)
  (run/'result.json').write_text(json.dumps(evidence,indent=2));print(json.dumps(evidence,indent=2))
 finally:
  for container in reversed(containers):docker('rm','-fv',container,check=False)
  docker('network','rm',name,check=False)
 raise SystemExit(0)
try:
 args_lld_clock=None
 if args.sequence_closure_only and 'lld-reclamation' in os.environ.get('ZABBIX_SEQUENCE_CASES','').split(','):
  args_lld_clock=run/'lld-clock';args_lld_clock.mkdir()
  docker('run','--rm','--network','none','-v',str(root)+':/src:ro','-v',str(args_lld_clock)+':/out',
   'zabbix-proxy-dev','cc','-shared','-fPIC','-nostdlib','-o','/out/clock.so','scripts/zabbix_lld_clock.c')
 if args.version=='6.0':
  server_image='zabbix/zabbix-server-pgsql@sha256:3e0b16bd996cd6066d2e4c4881444e9f50c0a127355e8d038593221b1660cef9'
  web_image='zabbix/zabbix-web-nginx-pgsql@sha256:4d475898d6fbf3642501a05b694eee6e41777a4fbde4c5e8d4c903b1680c22ad'
 elif args.version=='7.4':
  server_image='zabbix/zabbix-server-pgsql@sha256:1839765578f8db2569518c53237ea3d03c6e0f23ab7597a3763e9683f99b89f1'
  web_image='zabbix/zabbix-web-nginx-pgsql@sha256:4e2ee7da48a3fcec5524bda190889d4d0c928cf1f0b78822fded5cdff4b1e87c'
 docker('network','create','--subnet',args.subnet,name)
 password=secrets.token_hex(16)
 launch('db','postgres:16-alpine',['POSTGRES_USER=zabbix','POSTGRES_PASSWORD='+password,'POSTGRES_DB=zabbix'],None)
 env=['DB_SERVER_HOST=db','POSTGRES_USER=zabbix','POSTGRES_PASSWORD='+password,'POSTGRES_DB=zabbix']
 availability_env=['ZBX_UNREACHABLEPERIOD=4','ZBX_UNREACHABLEDELAY=1','ZBX_UNAVAILABLEDELAY=2'] if args.availability_only or args.expansion_only else []
 server=launch('server',server_image,env+availability_env+(['ZBX_STARTPREPROCESSORS=1'] if args.expansion_only else [])+['TZ='+args.timezone,'ZBX_HOUSEKEEPINGFREQUENCY=0','ZBX_CACHEUPDATEFREQUENCY=1','ZBX_STARTSNMPTRAPPER=1','ZBX_SNMPTRAPPERFILE=/tmp/native-snmp-traps.log','ZBX_ENABLE_SNMP_TRAPS=true'], '10051')
 web=launch('web',web_image,env+['ZBX_SERVER_HOST=server','PHP_TZ=Asia/Singapore'],'8080')
 web_port=wait(lambda:docker('port',web,'8080/tcp')).split(':')[-1];url='http://127.0.0.1:'+web_port+'/api_jsonrpc.php'
 version=wait(lambda:api('apiinfo.version',{}))
 if not version.startswith(args.version+'.'):raise RuntimeError('unexpected native version '+str(version))
 token=wait(lambda:api('user.login',{'username':'Admin','password':'zabbix'}))
 server_port=int(wait(lambda:docker('port',server,'10051/tcp')).split(':')[-1])
 wait(lambda:trapper({'request':'active checks','host':'gateway-readiness'},check=False))
 print('NATIVE',version,run,flush=True)
 if args.function_contracts_only:
  from zabbix_function_contracts import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,trapper,run,group,version,name)
  result={'version':version,'function_contracts_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.sequence_closure_only:
  from zabbix_sequence_closure import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  def restart_native():
   global server_port
   docker('restart',server);server_port=int(wait(lambda:docker('port',server,'10051/tcp')).split(':')[-1])
  capture(api,wait,docker,trapper,run,group,version,name,token,restart_native)
  result={'version':version,'sequence_closure_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.complex_combinations_only:
  from zabbix_complex_combinations import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,trapper,run,group,version,name)
  result={'version':version,'complex_combinations_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.identity_closure_only:
  from zabbix_identity_closure import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,trapper,run,group,version,name,token)
  result={'version':version,'identity_closure_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.configuration_matrix_only:
  from zabbix_configuration_matrix import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,trapper,run,group,version,name,token)
  result={'version':version,'configuration_matrix_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.host_mutations_only:
  from zabbix_host_mutations import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,trapper,run,group,version,name)
  result={'version':version,'host_mutations_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.host_graph_only:
  from zabbix_host_graph import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,trapper,run,group,version,name)
  result={'version':version,'host_graph_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.event_edges_only:
  from zabbix_event_edges import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,trapper,launch_snmp,run,group,version,name,containers)
  result={'version':version,'event_edges_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.event_lld_only:
  from zabbix_event_lld import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,trapper,run,group,version,name,token)
  result={'version':version,'event_lld_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.expansion_only:
  from zabbix_expansion import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,trapper,launch_snmp,run,group,version,name,containers,token)
  result={'version':version,'expansion_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.availability_only:
  from zabbix_availability import capture,capture_interfaces
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,docker,run,group,version,name,args.subnet,containers)
  capture_interfaces(api,wait,docker,run,group,version,name,args.subnet,containers)
  result={'version':version,'availability_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.inventory_only:
  from zabbix_inventory import capture
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture(api,wait,run,group,version)
  result={'version':version,'inventory_only':True,'server_image':server_image,'web_image':web_image,'gateway_comparison':'not_run'}
  (run/'result.json').write_text(json.dumps(result,indent=2))
  if not args.capture_only:
   comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison);result['gateway_comparison']='passed'
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.stateful_only:
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  capture_stateful_preprocessing(group)
  comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison)
  result={'version':version,'gateway_comparison':'passed','stateful_only':True,'server_image':server_image,'web_image':web_image}
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.stl_only:
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  host=api('host.create',{'host':'h','groups':[{'groupid':group}]})['hostids'][0]
  capture_stl(host)
  comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison)
  result={'version':version,'timezone':args.timezone,'gateway_comparison':'passed','stl_only':True,'stl_vectors':len(json.loads((run/'stl.json').read_text())['vectors']),'server_image':server_image,'web_image':web_image}
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.baseline_only:
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  host=api('host.create',{'host':'h','groups':[{'groupid':group}]})['hostids'][0]
  capture_baselines(host)
  comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison)
  result={'version':version,'timezone':args.timezone,'gateway_comparison':'passed','baseline_only':True,'baseline_vectors':len(json.loads((run/'baseline.json').read_text())['vectors']),'server_image':server_image,'web_image':web_image}
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 if args.execution_only:
  group=api('hostgroup.create',{'name':name})['groupids'][0]
  host=api('host.create',{'host':'h','groups':[{'groupid':group}]})['hostids'][0]
  capture_predictions(host);capture_event_macros(group)
  comparison=compare_gateway();(run/'gateway-test.log').write_text(comparison)
  result={'version':version,'gateway_comparison':'passed','execution_only':True,'prediction_vectors':len(json.loads((run/'prediction.json').read_text())['vectors']),'macro_cases':len(json.loads((run/'event-macros.json').read_text())['cases'])}
  (run/'result.json').write_text(json.dumps(result,indent=2));print(json.dumps(result,indent=2));raise SystemExit(0)
 vectors=[
  {'name':'wildcard-sum','value':'{"rows":[{"v":2},{"v":3}]}','type':'float','native_type':0,'step':{'type':'JSONPATH','parameters':['$.rows[*].v.sum()']},'native_step':{'type':12,'params':'$.rows[*].v.sum()'}},
  {'name':'negative-index','value':'{"rows":[2,3]}','type':'uint','native_type':3,'step':{'type':'JSONPATH','parameters':['$.rows[-1]']},'native_step':{'type':12,'params':'$.rows[-1]'}},
  {'name':'uint-truncate','value':'17.9','type':'uint','native_type':3},
  {'name':'uint-max','value':'18446744073709551615','type':'uint','native_type':3},
  {'name':'uint-multiplier-fraction','value':'1.79','type':'uint','native_type':3,'step':{'type':'MULTIPLIER','parameters':['10']},'native_step':{'type':1,'params':'10'}},
  {'name':'uint-multiplier-max','value':'18446744073709551615','type':'uint','native_type':3,'step':{'type':'MULTIPLIER','parameters':['1']},'native_step':{'type':1,'params':'1'}},
  {'name':'uint-range-fraction','value':'17.9','type':'uint','native_type':3,'step':{'type':'VALIDATE_RANGE','parameters':['0','100']},'native_step':{'type':13,'params':'0\n100'}},
  {'name':'uint-json-fraction','value':'{"v":17.9}','type':'uint','native_type':3,'step':{'type':'JSONPATH','parameters':['$.v']},'native_step':{'type':12,'params':'$.v'}},
  {'name':'uint-whitespace','value':' 17 ','type':'uint','native_type':3},
  {'name':'literal-replace','value':'aa-aa','type':'text','native_type':4,'step':{'type':'STR_REPLACE','parameters':['aa','b']},'native_step':{'type':25,'params':'aa\nb'}},
  {'name':'regex-lookbehind','value':'cpu=42','type':'text','native_type':4,'step':{'type':'REGEX','parameters':[r'(?<=cpu=)(\d+)',r'\1']},'native_step':{'type':5,'params':'(?<=cpu=)(\\d+)\n\\1'}},
  {'name':'unsupported-fallback','value':'timeout 17','state':1,'type':'uint','native_type':3,'step':{'type':'CHECK_NOT_SUPPORTED','parameters':['0','timeout ([0-9]+)'],'on_fail':'value','error_value':r'\1.9'},'native_step':{'type':26,'params':'0\ntimeout ([0-9]+)','error_handler':2,'error_handler_params':r'\1.9'}},
 ]
 document='{"limit":50,"rows":[{"name":"cpu0","used":"80","total":100,"a.b":[60]},{"name":"disk","used":20,"total":100,"a.b":[40]},{"name":"cpu1","used":90,"total":100}],"nested":{"name":"nested"}}'
 for vector_name,path in [
  ('filter-arithmetic-regex',"$.rows[?(@.name =~ '^cpu[0-9]+$' && @.used / @.total * 100 >= $.limit)].name"),
  ('filter-nested',"$.rows[?(@['a.b'][0] > $.limit)].name.first()"),
  ('filter-missing',"$.rows[?(@.missing == 1 || @.name == 'disk')].name.first()"),
  ('filter-not',"$.rows[?(!(@.name == 'disk'))].name"),
  ('slice-negative','$.rows[-2:].name'),('slice-open','$.rows[: -1].name'),
  ('recursive','$..name'),('name-suffix',"$.rows[?(@.name == 'disk')].name~"),
  ('function-chain',"$.rows[?(@.name == 'cpu0')]['a.b'].first().length()"),
  ('filter-empty-length','$.rows[?(@.used > 1000)].length()'),
  ('filter-numeric-string',"$.rows[?(@.used == 80)].name.first()"),
  ('filter-exists',"$.rows[?(@.name)].name"),
  ('filter-missing-ne',"$.rows[?(@.missing != 'x')].name"),
  ('filter-missing-not',"$.rows[?(!@.missing)].name"),
  ('filter-numeric-order',"$.rows[?(@.name > 'a')].name"),
  ('filter-divide-zero',"$.rows[?(@.used / 0 > 1)].name"),
  ('filter-unmatched',"$.rows[?(@.used > 1000)].name"),
  ('filter-empty-invalid',"$.rows[?(@.used > 1000)][?(@.bad > )]"),
 ]:vectors.append({'name':vector_name,'value':document,'type':'text','native_type':4,'step':{'type':'JSONPATH','parameters':[path]},'native_step':{'type':12,'params':path}})
 document='{"rows":[{"v":true,"n":null,"a":[],"o":{},"name":"alpha"},{"v":false,"n":"null","name":"beta"},{"v":1,"name":"gamma"},{"v":"true","name":"delta"}],"services":{"api":{"active":true},"db":{"active":false}}}'
 for vector_name,path in [
  ('jp-bool-true', "$.rows[?(@.v == 'true')].name"),
  ('jp-bool-false', "$.rows[?(@.v == 'false')].name"),
  ('jp-bool-number', "$.rows[?(@.v == 1)].name"),
  ('jp-bool-exists', "$.rows[?(@.v)].name"),
  ('jp-null-string', "$.rows[?(@.n == 'null')].name"),
  ('jp-null-missing', "$.rows[?(@.n == @.absent)].name"),
  ('jp-container-exists', "$.rows[?(@.o || @.a)].name"),
  ('jp-name-first', "$.services[?(@.active == 'true')]~.first()"),
  ('jp-name-length', "$.rows[*]~.length()"),
  ('jp-name-number', "$.rows[-1]~"),
  ('jp-name-missing', "$.missing~.length()"),
  ('jp-name-selector-invalid', "$.rows[*]~[0]"),
  ('jp-name-property-invalid', "$.rows[*]~.name"),
  ('jp-function-after-first', "$.rows[*].first().length()"),
  ('jp-filter-relative-root', "$.rows[?(@.v == $.rows[0].v)].name"),
  ('jp-null-value', "$.rows[0].n"),
  ('jp-empty-array-length', "$.rows[0].a.length()"),
  ('jp-no-match-length', "$.rows[?(@.name == 'none')].length()"),
  ('jp-filter-bare-root', "$.rows[?($.rows[0].v)].name"),
  ('jp-index-union-order', "$.rows[2,0].name"),
  ('jp-index-union-duplicate', "$.rows[0,0].name"),
  ('jp-filter-container-compare', "$.rows[?(@.o == '{}')].name"),
  ('jp-name-nested-index', "$.rows[-1].name~"),
 ]:
  vectors.append({'name':vector_name,'value':document,'type':'text','native_type':4,'step':{'type':'JSONPATH','parameters':[path]},'native_step':{'type':12,'params':path}})
 if args.version!='6.0':
  snmp_walk='.1.3.6.1.2.1.2.2.1.2.1 = STRING: "eth0"\n.1.3.6.1.2.1.2.2.1.6.1 = Hex-STRING: AA BB CC DD EE FF \n.1.3.6.1.2.1.2.2.1.7.1 = BITS: 01 02\n'
  for label,kind,native_kind,value,parameters,value_type in [
   ('walk-string','SNMP_WALK_VALUE',28,snmp_walk,['1.3.6.1.2.1.2.2.1.2.1','0'],4),
   ('walk-mac','SNMP_WALK_VALUE',28,snmp_walk,['1.3.6.1.2.1.2.2.1.6.1','2'],4),
   ('walk-bits','SNMP_WALK_VALUE',28,snmp_walk,['1.3.6.1.2.1.2.2.1.7.1','3'],3),
   ('walk-json','SNMP_WALK_TO_JSON',29,snmp_walk,['{#NAME}','1.3.6.1.2.1.2.2.1.2','0','{#MAC}','1.3.6.1.2.1.2.2.1.6','2'],4),
   ('walk-empty','SNMP_WALK_TO_JSON',29,'',['{#NAME}','1.3.6.1.2.1.2.2.1.2','0'],4),
   ('walk-missing','SNMP_WALK_VALUE',28,snmp_walk,['1.3.6.1.2.1.2.2.1.2.99','0'],4),
   ('get-utf8','SNMP_GET_VALUE',30,'E4 B8 AD E6 96 87',['1'],4),
   ('get-mac','SNMP_GET_VALUE',30,'AA BB CC DD EE FF',['2'],4),
   ('get-bits','SNMP_GET_VALUE',30,'FF FF FF FF FF FF FF FF 00',['3'],3),
   ('get-invalid','SNMP_GET_VALUE',30,'GG',['1'],4)]:
   vectors.append({'name':'snmp-'+label,'value':value,'type':'uint' if value_type==3 else 'text','native_type':value_type,'step':{'type':kind,'parameters':parameters},'native_step':{'type':native_kind,'params':'\n'.join(parameters)},'json':kind=='SNMP_WALK_TO_JSON'})
 prometheus='# HELP cpu Example CPU\n# TYPE cpu gauge\ncpu{core="0",role="cpu"} 2\ncpu{core="1",role="cpu"} 3\n'
 for label,kind,native_kind,value,parameters,is_json in [
  ('xml-json','XML_TO_JSON',27,'<root><a flag="">  text  </a><a/><b>1</b></root>',[],True),
  ('xml-attribute','XML_TO_JSON',27,'<root attr="v">  text  </root>',[],True),
  ('prom-sum','PROMETHEUS_PATTERN',22,prometheus,['cpu{role="cpu"}','function','sum'],False),
  ('prom-label','PROMETHEUS_PATTERN',22,prometheus,['cpu{core="1"}','label','role'],False),
  ('prom-json','PROMETHEUS_TO_JSON',23,prometheus,['cpu'],True),
  ('prom-empty','PROMETHEUS_TO_JSON',23,prometheus,['absent'],True),
  ('prom-multiple','PROMETHEUS_PATTERN',22,prometheus,['cpu','value',''],False),
  ('prom-regex','PROMETHEUS_PATTERN',22,prometheus,['cpu{core=~"(?<=x)1|^0$"}','value',''],False),
 ]:
  vectors.append({'name':label,'value':value,'type':'text','native_type':4,'step':{'type':kind,'parameters':parameters},'native_step':{'type':native_kind,'params':'\n'.join(parameters)},'json':is_json})
 for label,value,code,is_json in [
  ('js-base64','zabbix','return btoa(value);',False),
  ('js-buffer','AAH/','return Array.prototype.join.call(atob(value),",");',False),
  ('js-sha','中文','return sha256(value);',False),
  ('js-unicode','😀中文','return "\\ud83d\\ude00"+value;',False),
  ('js-unpaired','sample','return "\\ud800";',False),
  ('js-md5','sample','return md5(value);',False),
  ('js-hmac','sample','return hmac("sha256","key",value);',False),
  ('js-xml','<root><a/><a flag="v"> x </a></root>','return XML.toJson(value);',True),
  ('js-xml-roundtrip','<root><a>value</a></root>','return XML.query(XML.fromJson(JSON.parse(XML.toJson(value))),"/root/a");',False),
  ('js-xml-from-string','<root><a>value</a></root>','return XML.query(XML.fromJson(XML.toJson(value)),"/root/a");',False),
  ('js-log','sample','Zabbix.log(4,value);console.log({value:value});return "ok";',False),
 ]:
  vectors.append({'name':label,'value':value,'type':'text','native_type':4,'step':{'type':'JAVASCRIPT','parameters':[code]},'native_step':{'type':21,'params':code},'json':is_json})
 for v in vectors:
  item={'value':v['value'],'value_type':v['native_type'],'steps':[]}
  if 'native_step' in v:item['steps']=[dict({'error_handler':0,'error_handler_params':''},**v['native_step'])]
  options={'single':False,'state':v.get('state',0)}
  if v.get('state'):options['runtime_error']=v['value']
  if args.version=='6.0':
   result={'preprocessing':trapper({'request':'preprocessing.test','sid':token,'data':dict(item,**options)})}
  else:
   result=trapper({'request':'item.test','sid':token,'data':{'item':item,'options':options}})
  if 'preprocessing' not in result:raise RuntimeError('native preprocessing did not execute: '+json.dumps(result))
  v['native_result']=result
  print(v['name'],json.dumps(result),flush=True)
 for v in vectors:
  if v['name']=='recursive':v['unordered']=True
 (run/'vectors.json').write_text(json.dumps(vectors,indent=2))
 # Fixed history, calculated item, and dependency event sequence.
 group=api('hostgroup.create',{'name':name})['groupids'][0]
 host=api('host.create',{'host':'h','interfaces':[{'type':1,'main':1,'useip':1,'ip':'127.0.0.1','dns':'','port':'10050'}],'groups':[{'groupid':group}],'macros':[{'macro':'{$LIMIT}','value':'10'},{'macro':'{$LIMIT:"/data"}','value':'20'}]})['hostids'][0]
 ids={}
 for key in ['used','total']:
  ids[key]=api('item.create',{'hostid':host,'name':key,'key_':key,'type':2,'value_type':3})['itemids'][0]
 ids['percent']=api('item.create',{'hostid':host,'name':'percent','key_':'percent','type':15,'value_type':0,'delay':'1s','params':'100*last(//used)/last(//total)'})['itemids'][0]
 for key,formula in [('sample_count','count(//used,#20,"gt",50)'),('sample_avg','avg(//used,#20)')]:
  ids[key]=api('item.create',{'hostid':host,'name':key,'key_':key,'type':15,'value_type':0,'delay':'1s','params':formula})['itemids'][0]
 parent=api('trigger.create',{'description':'root','expression':'last(/h/used)>50'})['triggerids'][0]
 child=api('trigger.create',{'description':'child','expression':'last(/h/total)>100','dependencies':[{'triggerid':parent}]})['triggerids'][0]
 time.sleep(3)
 sequence=[]
 def push(key,value):
  result=api('history.push',[{'itemid':ids[key],'value':str(value)}])
  if result.get('data') and any('error' in r for r in result['data']):raise RuntimeError(result)
 def states():return {v['triggerid']:int(v['value']) for v in api('trigger.get',{'triggerids':[parent,child],'output':['triggerid','value']})}
 def expect(root_state,child_state):return wait(lambda:states()=={parent:root_state,child:child_state})
 push('used',80);push('total',200);expect(1,0);sequence.append([1,0])
 def calc():
  r=api('item.get',{'itemids':[ids['percent']],'output':['lastvalue']})
  return r and abs(float(r[0].get('lastvalue',-1))-40)<1e-6
 wait(calc)
 def calculated_values():
  rows=api('item.get',{'itemids':[ids[k] for k in ['percent','sample_count','sample_avg']],'output':['key_','lastvalue']})
  values={r['key_']:r.get('lastvalue') for r in rows}
  return values if all(values.get(k) is not None and abs(float(values[k])-v)<1e-6 for k,v in [('percent',40),('sample_count',1),('sample_avg',80)]) else None
 calculated=wait(calculated_values)
 push('used',20);expect(0,0);sequence.append([0,0])
 push('total',201);expect(0,1);sequence.append([0,1])
 push('total',100);expect(0,0);sequence.append([0,0])
 def event_sequence():
  rows=api('event.get',{'objectids':[parent,child],'source':0,'object':0,'output':['objectid','value'],'sortfield':'eventid','sortorder':'ASC'})
  return [[('root' if r['objectid']==parent else 'child'),int(r['value'])] for r in rows] if len(rows)==4 else None
 native_events=wait(event_sequence)
 # Native LLD macro paths and AND/OR filter.
 discovery=api('discoveryrule.create',{'hostid':host,'name':'discovery','key_':'discover','type':2,'lifetime':'1d','lld_macro_paths':[{'lld_macro':'{#NAME}','path':'$.name'},{'lld_macro':'{#TYPE}','path':'$.type'}],'filter':{'evaltype':0,'conditions':[{'macro':'{#TYPE}','value':'^ext4$','operator':8},{'macro':'{#TYPE}','value':'^xfs$','operator':8},{'macro':'{#NAME}','value':'^/tmp$','operator':9}]}})['itemids'][0]
 api('itemprototype.create',{'hostid':host,'ruleid':discovery,'name':'size {#NAME}','key_':'size[{#NAME}]','type':2,'value_type':3,'preprocessing':[{'type':1,'params':'{$LIMIT:"{#NAME}"}','error_handler':0,'error_handler_params':''}]})
 time.sleep(3)
 payload='[{"name":"/","type":"ext4"},{"name":"/data","type":"xfs"},{"name":"/tmp","type":"ext4"},{"name":"/dev","type":"tmpfs"}]'
 result=api('history.push',[{'itemid':discovery,'value':payload}])
 def discovered():
  items=api('item.get',{'hostids':[host],'output':['key_']});keys=sorted(v['key_'] for v in items if v['key_'].startswith('size['));return keys if len(keys)==2 else None
 keys=wait(discovered)
 time.sleep(3)
 generated=api('item.get',{'hostids':[host],'output':['itemid','key_']})
 generated={v['itemid']:v['key_'] for v in generated if v['key_'] in keys}
 api('history.push',[{'itemid':id,'value':'1'} for id in generated])
 def macro_values():
  rows=api('history.get',{'itemids':list(generated),'history':3,'output':['itemid','value']})
  values={generated[r['itemid']]:r['value'] for r in rows}
  return values if len(values)==2 else None
 lld_values=wait(macro_values)
 # Export the real rule/prototypes/overrides before discovery creates instances.
 def row_filter(pattern):return {'evaltype':0,'conditions':[{'macro':'{#NAME}','value':pattern,'operator':8}]}
 def operation(obj,**actions):return dict({'operationobject':obj,'operator':2,'value':''},**actions)
 overrides=[
  {'name':'skip','step':1,'stop':1,'filter':row_filter('^/skip$'),'operations':[operation(0,opdiscover={'discover':1}),operation(1,opdiscover={'discover':1})]},
  {'name':'disabled','step':2,'stop':1,'filter':row_filter('^/disabled$'),'operations':[operation(0,opstatus={'status':1}),operation(1,opstatus={'status':1})]},
  {'name':'data first','step':3,'stop':0,'filter':row_filter('^/data$'),'operations':[dict(operation(0,opperiod={'delay':'20s'}),value='Interval '),operation(1,opseverity={'severity':5})]},
  {'name':'root stop','step':4,'stop':1,'filter':row_filter('^/$'),'operations':[dict(operation(0,opperiod={'delay':'15s'}),value='Interval '),operation(1,opseverity={'severity':4})]},
  {'name':'fallback','step':5,'stop':0,'filter':row_filter('.*'),'operations':[dict(operation(0,opperiod={'delay':'30s'}),value='Interval '),operation(1,opseverity={'severity':3})]},
  {'name':'skip sensor only','step':6,'stop':0,'filter':row_filter('^/skip-item$'),'operations':[dict(operation(0,opdiscover={'discover':1}),operator=0,value='Sensor /skip-item')]},
 ]
 advanced=api('discoveryrule.create',{'hostid':host,'name':'advanced discovery','key_':'discover.advanced','type':2,'lifetime':'1d','overrides':overrides})['itemids'][0]
 sensor=api('itemprototype.create',{'hostid':host,'ruleid':advanced,'name':'Sensor {#NAME}','key_':'sensor[{#NAME}]','type':2,'value_type':0,'history':'7d'})['itemids'][0]
 api('itemprototype.create',{'hostid':host,'ruleid':advanced,'name':'Interval {#NAME}','key_':'interval[{#NAME}]','type':0,'value_type':0,'delay':'60s','interfaceid':api('hostinterface.get',{'hostids':[host],'output':['interfaceid']})[0]['interfaceid']})['itemids'][0]
 high_expr='last(/h/sensor[{#NAME}])>{$LIMIT:"{#NAME}"}'
 high=api('triggerprototype.create',{'description':'High {#NAME}','expression':high_expr,'priority':2})['triggerids'][0]
 critical=api('triggerprototype.create',{'description':'Critical {#NAME}','expression':'last(/h/sensor[{#NAME}])>2*{$LIMIT:"{#NAME}"}','priority':3,'dependencies':[{'triggerid':high}]})['triggerids'][0]
 exported=json.loads(api('configuration.export',{'options':{'hosts':[host]},'format':'json'}))
 (run/'native-export.json').write_text(json.dumps(exported,indent=2))
 # Trapper transport supplies deterministic values to the official server. The
 # gateway receives the same sequence through its active-Agent intake instead.
 def agent_transport(v):
  if isinstance(v,dict):
   if 'key' in v and v.get('type')=='TRAP':
    v['type']='ZABBIX_ACTIVE'
    if v.get('delay') in (None,'0'):v['delay']='60s'
   for child in v.values():agent_transport(child)
  elif isinstance(v,list):
   for child in v:agent_transport(child)
 agent_transport(exported)
 (run/'gateway-export.json').write_text(json.dumps(exported,indent=2))
 time.sleep(3)
 advanced_payload='[{"{#NAME}":"/"},{"{#NAME}":"/data"},{"{#NAME}":"/disabled"},{"{#NAME}":"/skip"},{"{#NAME}":"/skip-item"}]'
 api('history.push',[{'itemid':advanced,'value':advanced_payload}])
 def advanced_items():
  rows=api('item.get',{'hostids':[host],'output':['itemid','key_','delay','status']})
  items={r['key_']:{'delay':r['delay'],'enabled':r['status']=='0'} for r in rows if r['key_'].startswith(('sensor[','interval['))}
  return items if len(items)==7 else None
 advanced_item_values=wait(advanced_items)
 for key,item in advanced_item_values.items():
  if key.startswith('sensor['):item['delay']='60s'
 def advanced_triggers():
  rows=api('trigger.get',{'hostids':[host],'output':['triggerid','description','priority','status'],'filter':{'flags':4}})
  values={r['description']:{'severity':int(r['priority']),'enabled':r['status']=='0'} for r in rows if r['description'].startswith(('High ','Critical '))}
  return (rows,values) if len(values)==6 else None
 trigger_rows,advanced_trigger_values=wait(advanced_triggers)
 generated_triggers={r['triggerid']:r['description'] for r in trigger_rows if r['description'] in advanced_trigger_values}
 generated_sensors={r['key_']:r['itemid'] for r in api('item.get',{'hostids':[host],'output':['itemid','key_']}) if r['key_'] in advanced_item_values}
 time.sleep(3)
 for key,value,expected in [('sensor[/]',30,1),('sensor[/data]',50,1),('sensor[/]',0,0),('sensor[/data]',0,0)]:
  api('history.push',[{'itemid':generated_sensors[key],'value':str(value)}])
  description='High '+key[7:-1]
  wait(lambda: any(r['description']==description and int(r['value'])==expected for r in api('trigger.get',{'triggerids':list(generated_triggers),'output':['description','value']})))
 def advanced_events():
  rows=api('event.get',{'objectids':list(generated_triggers),'source':0,'object':0,'output':['objectid','value'],'sortfield':'eventid','sortorder':'ASC'})
  return [[generated_triggers[r['objectid']],int(r['value'])] for r in rows] if len(rows)==4 else None
 advanced_event_values=wait(advanced_events)
 # Compare new history/log semantics with values evaluated by the real server.
 insensitive=False
 regexps={'CaseGroup':[
  {'expression':'hello','expression_type':0,'case_sensitive':insensitive},
  {'expression':'world,linux','expression_type':1,'exp_delimiter':',','case_sensitive':True},
  {'expression':'skip','expression_type':2,'case_sensitive':True},
  {'expression':'[a-z]+$','expression_type':3,'case_sensitive':True},
  {'expression':'FORBIDDEN','expression_type':4,'case_sensitive':insensitive}]}
 api('regexp.create',{'name':'CaseGroup','expressions':[dict(e,case_sensitive=int(e['case_sensitive'])) for e in regexps['CaseGroup']]})
 history_ids={}
 for key,value_type,item_type in [('timeline',3,2),('match.text',4,2),('eventlog[Application]',2,7),('trend.uint',3,2),('trend.float',0,2),('histogram[1]',3,2),('histogram[2]',3,2),('histogram[+Inf]',3,2)]:
  history_ids[key]=api('item.create',{'hostid':host,'name':key,'key_':key,'type':item_type,'value_type':value_type,'delay':'1s' if item_type==7 else '0','tags':[{'tag':'component','value':'cpu'}] if key=='timeline' else []})['itemids'][0]
 formulas={
  'shift_last':'last(//timeline,#1:now-300s)',
  'shift_avg':'avg(//timeline,600s:now-300s)',
  'shift_count':'count(//timeline,900s:now-300s)',
  'first_value':'first(//timeline,900s)',
  'unique_values':'countunique(//timeline,900s)',
  'global_regex':'find(//match.text,#1,"regexp","@CaseGroup")',
  'log_severity':'logseverity(//eventlog[Application])',
  'log_eventid':'logeventid(//eventlog[Application],,"^4625$")',
  'log_source':'logsource(//eventlog[Application],,"^Provider$")',
  'nested_length':'length(last(//match.text))',
  'nested_aggregate':'max(abs(-3),min(5,2),sum(1,2,3))',
  'nested_math':'round(power(2,3)+sqrt(9)+log10(100),2)',
  'unicode_length':'length(concat("中文","abc"))',
  'unicode_bytes':'bytelength("中文")',
  'substring_length':'length(right(left("abcdef",4),2))'}
 formulas.update({
  'uint_equal':'18446744073709551615=18446744073709551614',
  'uint_bits':'bitand(18446744073709551615,1)+bitrshift(18446744073709551615,63)',
  'uint_bitnot':'bitnot(0)=18446744073709551615',
  'integer_bytes':'bytelength(256)+bitlength(256)',
  'extra_math':'round(atan2(1,1)+cbrt(27)+signum(-5)+truncate(1.239,2),6)',
  'extra_strings':'length(insert("中文abc",2,2,"Q"))+length(mid("中文abc",2,2))+ascii("A")',
  'extra_replace':'length(replace(repeat("ab",3),"b","ZZ"))',
  'extra_trim':'length(trim("  中文  "))',
  'stddev_pop':'stddevpop(//timeline,#3)',
  'stddev_sample':'stddevsamp(//timeline,#3)',
  'variance_pop':'varpop(//timeline,#3)',
  'variance_sample':'varsamp(//timeline,#3)',
  'sum_squares':'sumofsquares(//timeline,#3)',
  'median_deviation':'mad(//timeline,#3)',
  'distribution_skew':'skewness(//timeline,#3)',
  'distribution_kurtosis':'kurtosis(//timeline,#3)',
  'monotonic_weak':'monoinc(//timeline,#3,"weak")',
  'monotonic_strict':'monoinc(//timeline,#3,"strict")',
  'change_count':'changecount(//timeline,#3,"inc")',
  'percentile_lower':'percentile(//timeline,#3,50)',
  'foreach_last':'sum(last_foreach(/*/timeline,1h))',
  'foreach_filtered':'sum(avg_foreach(//timeline?[tag="component:cpu"],1h))',
  'foreach_count':'count(last_foreach(/*/timeline,1h),"gt",20)',
  'foreach_exists':'item_count(/*/timeline)',
  'foreach_empty':'count(last_foreach(/*/absent,1h))',
  'histogram':'histogram_quantile(0.75,1,10,2,20,"+Inf",30)',
  'trend_count':'trendcount(//trend.uint,1h:now/h)',
  'trend_avg':'trendavg(//trend.uint,1h:now/h)',
  'trend_min':'trendmin(//trend.uint,1h:now/h)',
  'trend_max':'trendmax(//trend.uint,1h:now/h)',
  'trend_sum':'trendsum(//trend.uint,1h:now/h)',
  'trend_float_avg':'trendavg(//trend.float,1h:now/h)',
  'counter_rate':'rate(//timeline,900s)',
  'bucket_quantile':'histogram_quantile(0.5,bucket_rate_foreach(//histogram[*],60s,1))',
  'bucket_percentile':'bucket_percentile(//histogram[*],60s,50)'})
 if args.version=='6.0':
  for key in ['monotonic_weak','monotonic_strict','change_count','foreach_count']:formulas.pop(key)
 if args.version=='7.4':formulas['log_timestamp']='logtimestamp(//eventlog[Application])'
 calc_ids={}
 for key,formula in formulas.items():
  calc_ids[key]=api('item.create',{'hostid':host,'name':key,'key_':'extended.'+key,'type':15,'value_type':0,'delay':'1s','params':formula})['itemids'][0]
 time.sleep(3)
 clock=int(time.time())
 samples=[{'key':'timeline','type':'uint','value':'11','clock':clock-600},
          {'key':'timeline','type':'uint','value':'22','clock':clock-60},
          {'key':'timeline','type':'uint','value':'22','clock':clock},
          {'key':'match.text','type':'text','value':'Hello world','clock':clock},
          {'key':'eventlog[Application]','type':'log','value':'Native Windows metadata vector','clock':clock,'source':'Provider','severity':4,'eventid':4625,'timestamp':clock-1}]
 for bucket,multiplier in [('1',1),('2',2),('+Inf',3)]:
  samples += [{'key':'histogram['+bucket+']','type':'uint','value':str(multiplier*n),'clock':clock-45+15*n} for n in [1,2,3]]
 hour=clock//3600*3600
 for key,kind,values in [('trend.uint','uint',['19','20']),('trend.float','float',['1.5','2.5'])]:
  samples += [{'key':key,'type':kind,'value':value,'clock':hour-3600+10+i} for i,value in enumerate(values)]
  samples.append({'key':key,'type':kind,'value':'100','clock':clock})
 api('history.push',[dict({'itemid':history_ids[row['key']]},**{k:v for k,v in row.items() if k not in ['key','type']}) for row in samples if row['type']!='log'])
 log=next(row for row in samples if row['type']=='log')
 log_packet={'request':'agent data','host':'h','session':'0123456789abcdef0123456789abcdef','version':version,'variant':1,'data':[dict({'host':'h','itemid':history_ids[log['key']],'id':1},**{k:v for k,v in log.items() if k!='type'})]}
 wait(lambda:'failed: 0;' in trapper(log_packet).get('info',''))
 expected={'shift_last':11,'shift_avg':11,'shift_count':1,'first_value':11,'unique_values':2,'global_regex':1,'log_severity':4,'log_eventid':1,'log_source':1,'nested_length':11,'nested_aggregate':6,'nested_math':13,'unicode_length':5,'unicode_bytes':6,'substring_length':2}
 expected.update({'uint_equal':0,'uint_bits':2,'uint_bitnot':1,'integer_bytes':11,
  'extra_math':round(math.atan2(1,1)+3-1+1.23,6),'extra_strings':71,'extra_replace':9,'extra_trim':2,
  'stddev_pop':math.sqrt(242/9),'stddev_sample':math.sqrt(121/3),'variance_pop':242/9,'variance_sample':121/3,'sum_squares':1089,'median_deviation':0,
  'distribution_skew':-1/math.sqrt(2),'distribution_kurtosis':1.5,'monotonic_weak':1,'monotonic_strict':0,'change_count':1,'percentile_lower':22,
  'foreach_last':22,'foreach_filtered':55/3,'foreach_count':1,'foreach_exists':1,'foreach_empty':0,'histogram':2,'trend_count':2,'trend_avg':19,'trend_min':19,'trend_max':20,'trend_sum':38,'trend_float_avg':2,'counter_rate':11/600,'bucket_quantile':1.5,'bucket_percentile':1.5})
 if 'log_timestamp' in formulas:expected['log_timestamp']=clock-1
 def history_results():
  rows=api('item.get',{'itemids':list(calc_ids.values()),'output':['itemid','lastvalue','lastclock','state','error']})
  indexed={row['itemid']:row for row in rows}
  (run/'extended-runtime.json').write_text(json.dumps(indexed,indent=2))
  if all(id in indexed and int(indexed[id].get('lastclock',0))>=clock and abs(float(indexed[id].get('lastvalue','nan'))-expected[key])<1e-6 for key,id in calc_ids.items()):return indexed
 results=wait(history_results)
 native_history={'groups':[name],'item_tags':{'timeline':{'component':'cpu'}},'regular_expressions':regexps,'samples':samples,'vectors':[{'formula':formula,'clock':int(results[calc_ids[key]]['lastclock']),'value':results[calc_ids[key]]['lastvalue']} for key,formula in formulas.items()]}
 (run/'extended-history.json').write_text(json.dumps(native_history,indent=2))
 capture_predictions(host)
 capture_baselines(host)
 capture_stl(host)
 # MULTIPLE has one native recovery event associated with every open problem.
 multi_item=api('item.create',{'hostid':host,'name':'multiple source','key_':'multiple.value','type':2,'value_type':3})['itemids'][0]
 multi_trigger=api('trigger.create',{'description':'multiple problems','expression':'last(/h/multiple.value)>0','type':1})['triggerids'][0]
 time.sleep(3)
 def multi_events():return api('event.get',{'objectids':[multi_trigger],'source':0,'object':0,'output':['eventid','value','r_eventid'],'sortfield':'eventid','sortorder':'ASC'})
 for n in [1,2]:
  api('history.push',[{'itemid':multi_item,'value':'1'}])
  wait(lambda:len([row for row in multi_events() if row['value']=='1'])==n)
 api('history.push',[{'itemid':multi_item,'value':'0'}])
 native_multi=wait(lambda:(rows if len([row for row in rows if row['value']=='1' and row.get('r_eventid','0')!='0'])==2 else None) if (rows:=multi_events()) else None)
 lifecycles={'multiple':{'values':['1','1','0'],'events':native_multi}}
 if args.version!='6.0':
  life=api('discoveryrule.create',{'hostid':host,'name':'lifecycle','key_':'discover.lifecycle','type':2,'lifetime_type':1,'enabled_lifetime_type':2})['itemids'][0]
  api('itemprototype.create',{'hostid':host,'ruleid':life,'name':'life {#N}','key_':'life[{#N}]','type':2,'value_type':3})
  life_trigger=api('triggerprototype.create',{'description':'life {#N}','expression':'last(/h/life[{#N}])>5'})['triggerids'][0]
  time.sleep(3)
  def life_state(expected):
   rows=[row for row in api('item.get',{'hostids':[host],'output':['itemid','key_','status']}) if row['key_']=='life[a]']
   triggers=[row for row in api('trigger.get',{'hostids':[host],'output':['triggerid','description','status']}) if row['description']=='life a']
   if len(rows)==1 and len(triggers)==1 and rows[0]['status']==triggers[0]['status']==str(expected):return {'item':rows[0],'trigger':triggers[0]}
  states=[]
  for payload,expected_state in [('[{"{#N}":"a"}]',0),('[]',1),('[{"{#N}":"a"}]',0)]:
   api('history.push',[{'itemid':life,'value':payload}]);states.append(wait(lambda:life_state(expected_state)))
  assert states[0]['item']['itemid']==states[2]['item']['itemid'] and states[0]['trigger']['triggerid']==states[2]['trigger']['triggerid']
  lifecycles['discovery']={'delete':'NEVER','disable':'IMMEDIATELY','states':states}
 # Correlation closes matching tags even after the trigger value is already OK.
 correlation_item=api('item.create',{'hostid':host,'name':'correlation log','key_':'correlation.log','type':2,'value_type':4})['itemids'][0]
 tag=r'{{ITEM.VALUE}.regsub("(Service [0-9]+)","\1")}'
 correlation_trigger=api('trigger.create',{'description':'service correlation','expression':'find(/h/correlation.log,,"like","Stopping")=1','recovery_mode':1,'recovery_expression':'find(/h/correlation.log,,"like","Starting")=1','type':1,'correlation_mode':1,'correlation_tag':'service','tags':[{'tag':'service','value':tag}]})['triggerids'][0]
 def events(trigger):return api('event.get',{'objectids':[trigger],'source':0,'object':0,'output':['eventid','value','r_eventid'],'selectTags':'extend','sortfield':'eventid','sortorder':'ASC'})
 def open_count(trigger,count):
  rows=events(trigger)
  return rows if len([r for r in rows if r['value']=='1' and r.get('r_eventid','0')=='0'])==count else None
 time.sleep(3)
 messages=['Service 1 Stopping','Service 2 Stopping','Service 1 Starting','Service 2 Starting'];counts=[]
 for message,count in zip(messages,[1,2,1,0]):
  api('history.push',[{'itemid':correlation_item,'value':message}]);wait(lambda:open_count(correlation_trigger,count));counts.append(count)
 manual_item=api('item.create',{'hostid':host,'name':'manual source','key_':'manual.value','type':2,'value_type':3})['itemids'][0]
 manual_trigger=api('trigger.create',{'description':'manual closure','expression':'last(/h/manual.value)>0','manual_close':1})['triggerids'][0]
 time.sleep(3)
 api('history.push',[{'itemid':manual_item,'value':'1'}]);problem=wait(lambda:open_count(manual_trigger,1))[0]['eventid']
 api('event.acknowledge',{'eventids':[problem],'action':1})
 wait(lambda:open_count(manual_trigger,0))
 manual_after_close=api('trigger.get',{'triggerids':[manual_trigger],'output':['value']})[0]['value']
 api('history.push',[{'itemid':manual_item,'value':'1'}]);wait(lambda:open_count(manual_trigger,1))
 api('history.push',[{'itemid':manual_item,'value':'0'}]);wait(lambda:open_count(manual_trigger,0))
 (run/'trigger-lifecycles.json').write_text(json.dumps({'version':args.version,'correlation':{'messages':messages,'counts':counts,'tag':tag,'events':events(correlation_trigger)},'manual':{'after_close':manual_after_close,'events':events(manual_trigger)}},indent=2))
 # Event titles, expression macros and duplicate-name tag inheritance.
 event_host=api('host.create',{'host':'config.events','name':'Visible Events','groups':[{'groupid':group}],'tags':[{'tag':'role','value':'host'},{'tag':'role','value':'shared'}]})['hostids'][0]
 event_item=api('item.create',{'hostid':event_host,'name':'event value','key_':'x','type':2,'value_type':3,'tags':[{'tag':'role','value':'item'}]})['itemids'][0]
 event_trigger=api('trigger.create',{'description':'Definition {HOST.NAME}','event_name':'Named {HOST.NAME} {ITEM.KEY}={ITEM.VALUE} {?last(/config.events/x)*2}','expression':'last(/config.events/x)>0','tags':[{'tag':'role','value':'trigger'},{'tag':'role','value':'shared'}]})['triggerids'][0]
 time.sleep(3)
 for value,count in [('3',1),('0',0)]:
  api('history.push',[{'itemid':event_item,'value':value}]);wait(lambda:open_count(event_trigger,count))
 event_rows=api('event.get',{'objectids':[event_trigger],'source':0,'object':0,'output':['eventid','value','name','r_eventid'],'selectTags':'extend','sortfield':'eventid','sortorder':'ASC'})
 event_export=json.loads(api('configuration.export',{'options':{'hosts':[event_host]},'format':'json'}))
 (run/'event-configuration-native-export.json').write_text(json.dumps(event_export,indent=2))
 event_export['zabbix_export']['hosts'][0]['items'][0].update(type='ZABBIX_ACTIVE',delay='60s')
 (run/'event-configuration-export.json').write_text(json.dumps(event_export,indent=2))
 (run/'event-configuration.json').write_text(json.dumps({'values':['3','0'],'events':event_rows},indent=2))
 capture_event_macros(group)
 capture_stateful_preprocessing(group)
 # Host prototypes have their own template links, groups and generated IDs.
 template_group=group
 if args.version!='6.0':template_group=api('templategroup.create',{'name':name+'-templates'})['groupids'][0]
 child_template=api('template.create',{'host':'Generated Agent Template','groups':[{'groupid':template_group}]})['templateids'][0]
 api('item.create',{'hostid':child_template,'name':'Generated ping','key_':'agent.ping','type':7,'value_type':3,'delay':'60s'})
 extra_template=api('template.create',{'host':'Override Agent Template','groups':[{'groupid':template_group}]})['templateids'][0]
 api('item.create',{'hostid':extra_template,'name':'Extra uptime','key_':'system.uptime','type':7,'value_type':3,'delay':'60s'})
 owner=api('host.create',{'host':'host.owner','interfaces':[{'type':1,'main':1,'useip':1,'ip':'127.0.0.1','dns':'','port':'10050'}],'groups':[{'groupid':group}]})['hostids'][0]
 rule=api('discoveryrule.create',{'hostid':owner,'name':'discover hosts','key_':'discover.hosts','type':2,'lifetime':'1d'})['itemids'][0]
 api('hostprototype.create',{'ruleid':rule,'host':'generated-{#N}','groupLinks':[{'groupid':group}],'groupPrototypes':[{'name':'Discovered/{#N}'}],'templates':[{'templateid':child_template}],'tags':[{'tag':'origin','value':'{#N}'}]})
 api('discoveryrule.update',{'itemid':rule,'overrides':[{'name':'Host override','step':1,'operations':[{'operationobject':3,'operator':2,'value':'generated-','optemplate':[{'templateid':extra_template}],'opinventory':{'inventory_mode':1},'optag':[{'tag':'role','value':'{#N}'},{'tag':'origin','value':'override'}]}]}]})
 host_export=json.loads(api('configuration.export',{'options':{'hosts':[owner],'templates':[child_template,extra_template]},'format':'json'}))
 (run/'host-prototype-native-export.json').write_text(json.dumps(host_export,indent=2))
 host_export['zabbix_export']['hosts'][0]['discovery_rules'][0].update(type='ZABBIX_ACTIVE',delay='60s')
 (run/'host-prototype-export.json').write_text(json.dumps(host_export,indent=2))
 time.sleep(3)
 payload='[{"{#N}":"a"}]'
 wait(lambda:'failed: 0;' in trapper({'request':'sender data','data':[{'host':'host.owner','key':'discover.hosts','value':payload}]}).get('info',''))
 def generated_host():
  rows=api('host.get',{'filter':{'host':['generated-a']},'output':['hostid','host','status','inventory_mode'],'selectTags':'extend'})
  if not rows:return None
  items=api('item.get',{'hostids':[rows[0]['hostid']],'output':['key_','type','value_type']})
  if {it['key_'] for it in items}>={'agent.ping','system.uptime'}:
   rows[0]['groups']=api('hostgroup.get',{'hostids':[rows[0]['hostid']],'output':['name']})
   return {'host':rows[0],'items':items,'payload':payload}
 host_prototype=wait(generated_host)
 (run/'host-prototype.json').write_text(json.dumps(host_prototype,indent=2))
 (run/'lifecycles.json').write_text(json.dumps(lifecycles,indent=2))
 # Compare actual SNMP polling and the original exported interfaces/prototypes.
 launch_snmp()
 interfaces=[]
 for wire in [1,2,3]:
  details={'version':wire,'community':'{$SNMP_COMMUNITY}','bulk':1}
  if wire==3:details={'version':3,'securityname':'semantic-user','securitylevel':2,'authprotocol':3,'authpassphrase':'authentication-secret','privprotocol':1,'privpassphrase':'privacy-secret','contextname':''}
  if args.version!='6.0':details['max_repetitions']=10
  interfaces.append({'type':2,'main':int(wire==2),'useip':0,'ip':'127.0.0.1','dns':'snmp','port':'161','details':details})
 snmp_host=api('host.create',{'host':'native.snmp','interfaces':interfaces,'groups':[{'groupid':group}],'macros':[{'macro':'{$SNMP_COMMUNITY}','value':'semantic-public'}]})['hostids'][0]
 snmp_interfaces=api('hostinterface.get',{'hostids':[snmp_host],'output':'extend'})
 snmp_ids={int(row['details']['version']):row['interfaceid'] for row in snmp_interfaces}
 snmp_items={}
 for wire in [1,2,3]:
  key='wire'+str(wire)+'.name';snmp_items[key]=api('item.create',{'hostid':snmp_host,'interfaceid':snmp_ids[wire],'name':key,'key_':key,'type':20,'value_type':1,'delay':'1s','snmp_oid':'.1.3.6.1.2.1.1.5.0'})['itemids'][0]
 if args.version!='6.0':
  for key,oid in [('wire2.walk','walk[1.3.6.1.2.1.1.5,1.3.6.1.2.1.1.6]'),('wire2.get','get[1.3.6.1.2.1.1.5.0]')]:
   snmp_items[key]=api('item.create',{'hostid':snmp_host,'interfaceid':snmp_ids[2],'name':key,'key_':key,'type':20,'value_type':4,'delay':'1s','snmp_oid':oid})['itemids'][0]
 snmp_items['wire2.contact']=api('item.create',{'hostid':snmp_host,'interfaceid':snmp_ids[2],'name':'contact','key_':'wire2.contact','type':20,'value_type':1,'delay':'1s','snmp_oid':'.1.3.6.1.2.1.1.4.0'})['itemids'][0]
 snmp_rule=api('discoveryrule.create',{'hostid':snmp_host,'interfaceid':snmp_ids[2],'name':'SNMP discovery','key_':'snmp.discovery','type':20,'delay':'1s','snmp_oid':'discovery[{#NAME},1.3.6.1.2.1.1.5]','lifetime':'1d'})['itemids'][0]
 api('itemprototype.create',{'hostid':snmp_host,'interfaceid':snmp_ids[2],'ruleid':snmp_rule,'name':'Discovered {#NAME}','key_':'native.snmp[{#SNMPINDEX}]','type':20,'value_type':1,'delay':'1s','snmp_oid':'1.3.6.1.2.1.1.5.{#SNMPINDEX}'})
 snmp_trap=api('item.create',{'hostid':snmp_host,'interfaceid':snmp_ids[2],'name':'native-trap','key_':'snmptrap[linkDown]','type':17,'delay':'0','value_type':2,'logtimefmt':'yyyy-MM-ddThh:mm:ss'})['itemids'][0]
 (run/'snmp-export.json').write_text(api('configuration.export',{'options':{'hosts':[snmp_host]},'format':'json'}))
 def snmp_results():
  rows=api('item.get',{'hostids':[snmp_host],'output':['key_','lastvalue','lastclock','state','error']})
  values={row['key_']:row['lastvalue'] for row in rows if int(row.get('lastclock','0'))>0 and row.get('state','0')=='0'}
  (run/'snmp-runtime.json').write_text(json.dumps(rows,indent=2))
  if all(key in values for key in [*snmp_items,'native.snmp[0]']):return values
 snmp_values=wait(snmp_results)
 (run/'snmp-values.json').write_text(json.dumps(snmp_values,indent=2))
 trap_record='2026-11-07T00:00:00+0000 ZBXTRAP snmp linkDown native-trap\n'
 time.sleep(2)
 trap_config=docker('exec',server,'sh','-c',"grep -R -h -E '^[[:space:]]*SNMPTrapperFile[[:space:]]*=' /etc/zabbix 2>/dev/null || true")
 trap_file=trap_config.split('=',1)[-1].strip().strip(chr(34))
 if not trap_file.startswith('/') and args.version=='7.4':trap_file='/tmp/native-snmp-traps.log'
 if not trap_file.startswith('/'):raise RuntimeError('official trap receiver is not enabled')
 docker('exec','-u','0',server,'mkdir','-p',str(pathlib.PurePosixPath(trap_file).parent))
 docker('exec','-u','0',server,'sh','-c',"printf '%s' "+__import__('shlex').quote(trap_record)+" >>"+__import__('shlex').quote(trap_file)+"; chmod 644 "+__import__('shlex').quote(trap_file))
 trap_history=wait(lambda:api('history.get',{'itemids':[snmp_trap],'history':2,'sortfield':'clock','sortorder':'DESC','limit':1}))
 (run/'snmp-trap.json').write_text(json.dumps({'record':trap_record,'native':trap_history[0]},indent=2))
 evidence={'version':version,'images':{image:json.loads(docker('image','inspect',image))[0]['RepoDigests'] for image in [server_image,web_image]},'dependency_states':sequence,'event_sequence':native_events,'calculated_percent':40,'calculated_values':calculated,'lld_keys':keys,'lld_values':lld_values,'advanced_items':advanced_item_values,'advanced_triggers':advanced_trigger_values,'advanced_events':advanced_event_values,'advanced_payload':advanced_payload}
 (run/'native.json').write_text(json.dumps(evidence,indent=2))
 # The comparison is executed by the gateway's real engine test helper.
 comparison=compare_gateway()
 (run/'gateway-test.log').write_text(comparison)
 if '--- PASS: TestNativePreprocessingComparison' not in comparison:raise RuntimeError('native comparison test did not execute: '+comparison)
 print(comparison,flush=True)
 evidence.update(gateway_comparison='passed',preprocessing_vectors=len(vectors),extended_history_vectors=len(formulas),lifecycle_cases=list(lifecycles),snmp_items=len(snmp_values),snmp_trap=True);(run/'result.json').write_text(json.dumps(evidence,indent=2));print(json.dumps(evidence,indent=2),flush=True)
finally:
 for c in containers:
  p=subprocess.run(['docker','logs',c],capture_output=True,text=True);(run/(c+'.log')).write_text(p.stdout+p.stderr)
 for c in reversed(containers):docker('rm','-fv',c,check=False)
 for attempt in range(30):
  removed=subprocess.run(['docker','network','rm',name],capture_output=True,text=True)
  if removed.returncode==0 or 'not found' in removed.stderr:break
  time.sleep(.3)
