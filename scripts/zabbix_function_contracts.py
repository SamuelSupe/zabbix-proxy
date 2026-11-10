"""Native expression function boundaries, separate from name coverage."""
import json,time

def capture(api,wait,docker,trapper,run,group,version,name):
    hostname='function.contracts'
    host=api('host.create',{'host':hostname,'status':1,'groups':[{'groupid':group}]})['hostids'][0]
    source=api('item.create',{'hostid':host,'name':'document','key_':'document','type':7,'value_type':4,'delay':'60s'})['itemids'][0]
    quote=lambda value:json.dumps(value,ensure_ascii=False)
    cases=[]
    def path_case(label,fn,value,path,default=None,expected=None):
        args=[quote(value),quote(path)]+([] if default is None else [default])
        expression=fn+'('+','.join(args)+')'
        if expected is not None:expression+='='+quote(expected)
        cases.append({'name':label,'expression':expression})
    path_case('json-number','jsonpath','{"v":17}','$.v',expected='17')
    path_case('json-unicode','jsonpath','{"v":"中\\\"文"}','$.v',expected='中"文')
    path_case('json-null','jsonpath','{"v":null}','$.v',default=quote('fallback'),expected='null')
    path_case('json-array','jsonpath','[1,2]','$[*]',expected='[1,2]')
    path_case('json-missing','jsonpath','{}','$.v',default=quote('fallback'),expected='fallback')
    path_case('json-missing-no-default','jsonpath','{}','$.v',expected='fallback')
    path_case('json-invalid-data','jsonpath','{broken','$.v',default=quote('fallback'),expected='fallback')
    path_case('json-invalid-path','jsonpath','{}','$[broken',default=quote('fallback'),expected='fallback')
    path_case('xml-node','xmlxpath','<r><n>17</n></r>','/r/n',expected='<n>17</n>')
    path_case('xml-string','xmlxpath','<r><n>17</n></r>','string(/r/n)',expected='17')
    path_case('xml-empty-string','xmlxpath','<r/>','string(/r/missing)',default=quote('fallback'),expected='')
    path_case('xml-missing','xmlxpath','<r/>','/r/missing',default=quote('fallback'),expected='fallback')
    path_case('xml-missing-no-default','xmlxpath','<r/>','/r/missing',expected='')
    path_case('xml-invalid-data','xmlxpath','<broken','/r',default=quote('fallback'),expected='fallback')
    path_case('xml-invalid-path','xmlxpath','<r/>','[[[',default=quote('fallback'),expected='fallback')
    cases += [
        {'name':'random-range','expression':'rand()>=0 and rand()<=2147483647'},
        {'name':'random-arity','expression':'rand(1)'},
        {'name':'concat-wide','expression':'length(concat('+','.join(['"x"']*80)+'))'},
        {'name':'sum-wide','expression':'sum('+','.join(['1']*80)+')'},
        {'name':'in-wide','expression':'in(80,'+','.join(str(i) for i in range(81))+')'},
        {'name':'statistical-too-many','expression':'stddevpop(1,2,3)'},
    ]
    for c in cases:
        try:
            c['itemid']=api('item.create',{'hostid':host,'name':c['name'],'key_':c['name'],'type':15,'value_type':0,'delay':'1s','params':c['expression']})['itemids'][0]
            c['accepted']=True
        except RuntimeError as error:c.update(accepted=False,error=str(error))
    (run/'function-contracts-export.json').write_text(api('configuration.export',{'format':'json','options':{'hosts':[host]}}))
    api('host.update',{'hostid':host,'status':0});docker('exec',name+'-server','zabbix_server','-R','config_cache_reload')
    def cached():
        checks=trapper({'request':'active checks','host':hostname,'version':version})
        return isinstance(checks,list) and any(c.get('key')=='document' for c in checks)
    wait(cached,60)
    packet={'request':'agent data','host':hostname,'version':version,'session':'0123456789abcdef0123456789abcdef','data':[{'host':hostname,'itemid':source,'key':'document','value':'{}','id':1,'clock':int(time.time())}]}
    trapper(packet)
    ids=[c['itemid'] for c in cases if c['accepted']]
    def ready():
        current=api('item.get',{'itemids':ids,'output':['itemid','lastvalue','lastclock','state','error']})
        return current if all(i['state']=='1' or int(i['lastclock'])>0 for i in current) else None
    values={i['itemid']:i for i in wait(ready,45)}
    for c in cases:
        if c['accepted']:c.update(values[c['itemid']])
    (run/'function-contracts.json').write_text(json.dumps({'version':version,'host':hostname,'cases':cases},indent=2));print('FUNCTION_CONTRACTS',version,len(cases),flush=True)
