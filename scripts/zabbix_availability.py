"""Capture native passive interface states and the internal item's values."""
import json,time,threading

def capture(api,wait,docker,run,group,version,name,subnet,containers):
    tag='zabbix/zabbix-agent:alpine-'+version[:3]+'-latest'
    image=json.loads(docker('image','inspect',tag))[0]['RepoDigests'][0]
    container=name+'-agent';binary='/usr/sbin/zabbix_agentd'
    (run/'availability-agent.conf').write_text('LogType=console\nDebugLevel=3\nServer='+subnet+'\nHostname=oracle\nStartAgents=8\nPidFile=/tmp/agent.pid\n')
    docker('run','-d','--name',container,'--network',name,'-v',str(run)+':/test','--entrypoint',binary,image,'-f','-c','/test/availability-agent.conf');containers.append(container)
    address=json.loads(docker('inspect',container))[0]['NetworkSettings']['Networks'][name]['IPAddress']
    docker('stop',container)
    host=api('host.create',{'host':'availability','groups':[{'groupid':group}],'interfaces':[{'type':1,'main':1,'useip':1,'ip':address,'dns':'','port':'10050'}]})['hostids'][0]
    interface=api('hostinterface.get',{'hostids':[host],'output':['interfaceid']})[0]['interfaceid']
    probe=api('item.create',{'hostid':host,'name':'probe','key_':'agent.ping','type':0,'interfaceid':interface,'value_type':3,'delay':'1s'})['itemids'][0]
    item=api('item.create',{'hostid':host,'name':'availability','key_':'zabbix[host,agent,available]','type':5,'value_type':3,'delay':'1s'})['itemids'][0]
    trace=[];stop=threading.Event();errors=[]
    def watch():
        try:
            while not stop.is_set():
                result=docker('exec',name+'-db','psql','-U','zabbix','-d','zabbix','-At','-c','select available,errors_from,disable_until from interface where hostid='+host).strip()
                if result:
                    a,b,c=map(int,result.split('|'));row={'available':{0:2,1:1,2:0}[a],'errors_from':b,'disable_until':c}
                    if not trace or any(trace[-1][k]!=v for k,v in row.items()):trace.append(dict(row,seen=int(time.time())))
                stop.wait(.15)
        except Exception as e:errors.append(str(e))
    thread=threading.Thread(target=watch,daemon=True);thread.start()
    def interface_status(value):
        return api('hostinterface.get',{'hostids':[host],'output':['available']})[0]['available']==str(value)
    try:
        wait(lambda:interface_status(2),35)
        docker('start',container);wait(lambda:interface_status(1),25)
        api('item.update',{'itemid':probe,'key_':'qa.unsupported'})
        wait(lambda:api('item.get',{'itemids':[probe],'output':['state']})[0]['state']=='1',25)
        assert interface_status(1),'unsupported item made a responding Agent unavailable'
        time.sleep(2)
        docker('stop',container);wait(lambda:interface_status(2),35)
        docker('start',container);wait(lambda:interface_status(1),25)
        wait(lambda:api('item.get',{'itemids':[item],'output':['lastvalue']})[0]['lastvalue']=='1',15)
        history=api('history.get',{'history':3,'itemids':[item],'output':['clock','ns','value'],'sortfield':['clock'],'sortorder':'ASC'})
        assert {'0','1','2'}<=set(r['value'] for r in history),history
    finally:
        stop.set();thread.join(10)
    assert not errors,errors
    assert any(r['available']==1 and r['errors_from']>0 for r in trace),trace
    result={'version':version,'image':image,'policy':{'unreachable_period':'4s','unreachable_delay':'1s','unavailable_delay':'2s'},'trace':trace,'history':history,'unsupported_kept_available':True}
    (run/'availability.json').write_text(json.dumps(result,indent=2))
    print('AVAILABILITY',version,len(trace),len(history),flush=True)


def capture_interfaces(api,wait,docker,run,group,version,name,subnet,containers):
    images={};agents=[];addresses=[]
    for variant in ['agent','agent2']:
        tag='zabbix/zabbix-'+variant+':alpine-'+version[:3]+'-latest'
        image=json.loads(docker('image','inspect',tag))[0]['RepoDigests'][0];images[variant]=image
        container=name+'-multi-'+variant
        binary='/usr/sbin/zabbix_'+('agentd' if variant=='agent' else 'agent2')
        config='LogType=console\nDebugLevel=3\nServer='+subnet+'\nHostname='+variant+'\nPidFile=/tmp/agent.pid\n'
        if variant=='agent':config+='StartAgents=8\n'
        path='multi-'+variant+'.conf';(run/path).write_text(config)
        docker('run','-d','--name',container,'--network',name,'-v',str(run)+':/test','--entrypoint',binary,image,'-f','-c','/test/'+path)
        containers.append(container);agents.append(container)
        addresses.append(json.loads(docker('inspect',container))[0]['NetworkSettings']['Networks'][name]['IPAddress'])
    host=api('host.create',{'host':'multi.interfaces','groups':[{'groupid':group}],'interfaces':[{'type':1,'main':int(i==0),'useip':1,'ip':ip,'dns':'','port':'10050'} for i,ip in enumerate(addresses)]})['hostids'][0]
    interfaces=api('hostinterface.get',{'hostids':[host],'output':['interfaceid','main']})
    ids={int(row['main']):row['interfaceid'] for row in interfaces}
    main=api('item.create',{'hostid':host,'name':'main','key_':'agent.ping','type':0,'interfaceid':ids[1],'value_type':3,'delay':'1s'})['itemids'][0]
    secondary=api('item.create',{'hostid':host,'name':'secondary','key_':'agent.version','type':0,'interfaceid':ids[0],'value_type':1,'delay':'1s'})['itemids'][0]
    available=api('item.create',{'hostid':host,'name':'availability','key_':'zabbix[host,agent,available]','type':5,'value_type':3,'delay':'1s'})['itemids'][0]
    rule=api('discoveryrule.create',{'hostid':host,'name':'secondary discovery','key_':'net.if.discovery','type':0,'interfaceid':ids[0],'delay':'1s'})['itemids'][0]
    api('itemprototype.create',{'hostid':host,'ruleid':rule,'name':'mtu {#IFNAME}','key_':'net.if.mtu[{#IFNAME}]','type':0,'interfaceid':ids[0],'value_type':3,'delay':'1s'})
    def states():
        return {row['interfaceid']:int(row['available']) for row in api('hostinterface.get',{'hostids':[host],'output':['interfaceid','available']})}
    def item_value():return api('item.get',{'itemids':[available],'output':['lastvalue']})[0]['lastvalue']
    def item_clock(item):return int(api('item.get',{'itemids':[item],'output':['lastclock']})[0]['lastclock'])
    trace=[]
    wait(lambda:states()=={ids[1]:1,ids[0]:1},40)
    wait(lambda:item_value()=='1',20)
    trace.append({'phase':'both_available','states':states(),'internal':item_value()})
    exported=api('configuration.export',{'format':'json','options':{'hosts':[host]}})
    (run/'multi-interface-export.json').write_text(exported)
    docker('stop',agents[1]);wait(lambda:states()=={ids[1]:1,ids[0]:2},35)
    prior=item_clock(main);wait(lambda:item_clock(main)>prior,10)
    assert item_value()=='1',item_value()
    trace.append({'phase':'secondary_unavailable','states':states(),'internal':item_value(),'other_interface_continues':True})
    docker('start',agents[1]);wait(lambda:states()=={ids[1]:1,ids[0]:1},25)
    docker('stop',agents[0]);wait(lambda:states()=={ids[1]:2,ids[0]:1},35)
    wait(lambda:item_value()=='0',20)
    prior=item_clock(secondary);wait(lambda:item_clock(secondary)>prior,10)
    trace.append({'phase':'main_unavailable','states':states(),'internal':item_value(),'other_interface_continues':True})
    docker('start',agents[0]);wait(lambda:states()=={ids[1]:1,ids[0]:1},25);wait(lambda:item_value()=='1',20)
    trace.append({'phase':'both_recovered','states':states(),'internal':item_value()})
    (run/'multi-interfaces.json').write_text(json.dumps({'passed':True,'version':version,'images':images,'interface_ids':ids,'trace':trace},indent=2))
    print('MULTI_INTERFACES',version,'passed',flush=True)
