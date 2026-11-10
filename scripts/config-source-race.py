#!/usr/bin/env python3
"""Qualify host atomic replacement versus OrbStack bind-mounted source reads."""
import json,pathlib,subprocess,threading,time,os
root=pathlib.Path(__file__).resolve().parents[1]
run=root/'test-results'/('config-source-race-'+time.strftime('%Y%m%d-%H%M%S')+'-'+str(os.getpid()));run.mkdir(parents=True)
source='''package main
import("encoding/json";"os";"time";"zabbix-proxy/internal/config")
func main(){deadline:=time.Now().Add(20*time.Second);reads,fail,missing:=0,0,0;for time.Now().Before(deadline){var err error;if os.Args[1]=="raw"{_,err=os.ReadFile("/test/candidate.json")}else{_,err=config.ReadSourceFile("/test/candidate.json")};reads++;if err!=nil{fail++;if os.IsNotExist(err){missing++}}};json.NewEncoder(os.Stdout).Encode(map[string]int{"reads":reads,"errors":fail,"missing":missing})}
'''
program=run/'.build'/'reader.go';program.parent.mkdir();program.write_text(source)
try:
 subprocess.run(['docker','run','--rm','-v',str(root)+':/src','-v',str(pathlib.Path.home()/'go/pkg/mod')+':/go/pkg/mod','-v','zabbix-proxy-go-build:/root/.cache/go-build','zabbix-proxy-dev','go','build','-o','/src/'+str(run.relative_to(root))+'/reader','/src/'+str(program.relative_to(root))],check=True)
finally:program.rename(run/'reader.go.txt')
result={'environment':'host replacement / OrbStack Linux bind mount','seconds_per_phase':20}
for phase in ['raw','bounded_retry']:
 (run/'candidate.json').write_text('{"version":0}')
 stop=threading.Event();counts=[]
 def publish():
  n=0
  while not stop.is_set():
   temporary=run/'candidate.tmp';temporary.write_text(json.dumps({'version':n}));temporary.replace(run/'candidate.json');n+=1
  counts.append(n)
 writer=threading.Thread(target=publish);writer.start()
 try:
  response=subprocess.check_output(['docker','run','--rm','-v',str(run)+':/test','zabbix-proxy-dev','/test/reader',phase],text=True)
 finally:stop.set();writer.join()
 result[phase]=dict(json.loads(response),publications=counts[0]);print(phase,json.dumps(result[phase]),flush=True)
result['reproduced']=result['raw']['missing']>0
result['passed']=result['bounded_retry']['errors']==0 and result['bounded_retry']['reads']>0
(run/'result.json').write_text(json.dumps(result,indent=2));print(run,flush=True)
if not result['passed']:raise SystemExit('source read failed after bounded retry')
