import test from 'node:test';
import assert from 'node:assert/strict';
import {api,localOverride,sameValue,parseRoute,routeHash,filterRows,rowsFor,putObject,removeObject,boundHosts,parseCommaList,triggerIdentity,defaultScopedObject} from './api.js';

test('editing one inherited macro preserves future inheritance of untouched values',()=>{
 const initial={host:'h',macros:{'{$CPU}':'75','{$FS}':'85'},enabled:true};
 const local={host:'h',macros:{'{$CPU}':'75'}};
 const edited=structuredClone(initial);edited.macros['{$CPU}']='80';
 assert.deepEqual(localOverride(initial,edited,local,'host'),{host:'h',macros:{'{$CPU}':'80'}});
 assert.deepEqual(localOverride(initial,{...initial,macros:{}},local,'host'),{host:'h',macros:{}});
 assert.deepEqual(initial.macros,{'{$CPU}':'75','{$FS}':'85'});
});
test('false zero and empty overrides survive form save while removed local fields return to inheritance',()=>{
 const initial={id:'t',enabled:true,severity:4,dependencies:['parent'],name:'inherited'};
 const edited={id:'t',enabled:false,severity:0,dependencies:[]};
 assert.deepEqual(localOverride(initial,edited,{id:'t',name:'local'},'id'),{id:'t',enabled:false,severity:0,dependencies:[]});
 assert.ok(sameValue({a:1,b:{c:2}},{b:{c:2},a:1}));
 assert.ok(!sameValue([1,2],[2,1]));
});
test('resource scopes round trip without putting item key parameters or credentials in navigation',()=>{
 const target={page:'items',host:'host / 你好?env=prod',template:''};
 assert.deepEqual(parseRoute(routeHash(target)),target);
 for(const hash of ['', '#', '#/'])assert.deepEqual(parseRoute(hash),{page:'dashboard',host:'',template:''});
 assert.deepEqual(parseRoute('#/unknown?host=secret'),{page:'hosts',host:'',template:''});
 assert.equal(routeHash({page:'templates',host:'ignored'}),'#/templates');
 const template={page:'triggers',host:'',template:'T / 你好?scope=x'};
 assert.deepEqual(parseRoute(routeHash(template)),template);
 assert.deepEqual(parseRoute('#/items?host=h&template=T'),{page:'items',template:'T',host:''});
});
test('combined filters respect host disablement and distinguish empty filtered results',()=>{
 const rows=[{host:'a',value:{key:'cpu',enabled:true},local:{key:'cpu'}},{host:'b',value:{key:'cpu'},disabledByHost:true},{host:'a',value:{key:'agent.version'}}];
 assert.equal(filterRows(rows,{host:'a',source:'local',query:'CPU'}).length,1);
 assert.equal(filterRows(rows,{state:'disabled'})[0].host,'b');
 assert.equal(filterRows(rows,{host:'b',state:'enabled'}).length,0);
 assert.equal(filterRows(rows,{host:'a',source:'inherited'})[0].value.key,'agent.version');
 assert.equal(filterRows(rows,{query:'null'}).length,0);
});

test('template rule edits stay in the selected template and preserve host rules and imports',()=>{
 const document={imports:['original.yaml'],hosts:[{host:'T',items:[{key:'k',delay:'10s'}]}],templates:[{name:'T',items:[{key:'k',delay:'20s'},{key:'discover',discovery:{lifetime:'1d'}}],triggers:[{id:'t',expression:'last(//k)>1'}]}]};
 const workspace={draft:{document},effective:structuredClone(document)};
 const row=rowsFor(workspace,'items','T')[0];
 assert.equal(row.template,'T');assert.equal(row.host,undefined);
 const changed=putObject(document,'items',row,{key:'k',delay:'30s'});
 assert.deepEqual(changed.hosts,document.hosts);assert.deepEqual(changed.imports,document.imports);
 assert.equal(changed.templates[0].items[0].delay,'30s');
 assert.equal(document.templates[0].items[0].delay,'20s');
 const removed=removeObject(changed,'items',row);
 assert.deepEqual(removed.templates[0].items.map(i=>i.key),['discover']);
 assert.equal(rowsFor(workspace,'discovery','T').length,1);
 assert.equal(rowsFor(workspace,'triggers','T')[0].value.id,'t');
});
test('template trials find real host contexts through parent templates and terminate on cycles',()=>{
 const workspace={effective:{templates:[{name:'Child',templates:['Parent']},{name:'A',templates:['B']},{name:'B',templates:['A']}],hosts:[{host:'direct',templates:['Parent']},{host:'nested',templates:['Child']},{host:'cycle',templates:['A']}]}};
 assert.deepEqual(boundHosts(workspace,'Parent').map(h=>h.host),['direct','nested']);
 assert.deepEqual(boundHosts(workspace,'Unknown'),[]);
});

test('SNMP has independent device navigation and preserves the unified configuration on edits',()=>{
 const document={hosts:[{host:'agent',items:[{key:'cpu'}],allowed_ips:['127.0.0.1']},{host:'switch',snmp_interfaces:[{id:'snmp1',address:'device:161',version:'2c'}],items:[{key:'uptime',mode:'snmp'}]}]};
 const workspace={draft:{document},effective:structuredClone(document)};
 assert.deepEqual(rowsFor(workspace,'hosts').map(row=>row.host),['agent']);
 const row=rowsFor(workspace,'snmp')[0];assert.equal(row.host,'switch');
 const next=putObject(document,'snmp',row,{...row.value,snmp_interfaces:[{...row.value.snmp_interfaces[0],version:'3'}]});
 assert.deepEqual(next.hosts[0],document.hosts[0]);assert.deepEqual(next.hosts[1].items,document.hosts[1].items);
 assert.equal(next.hosts[1].snmp_interfaces[0].version,'3');assert.equal(document.hosts[1].snmp_interfaces[0].version,'2c');
 assert.deepEqual(parseRoute('#/snmp'),{page:'snmp',host:'',template:''});
 assert.equal(routeHash({page:'snmp'}),'#/snmp');
});


test('Zabbix Server settings have a standalone management route without a host scope',()=>{
 assert.deepEqual(parseRoute('#/zabbix?host=ignored'),{page:'zabbix',host:'',template:''});
 assert.equal(routeHash({page:'zabbix',host:'ignored'}),'#/zabbix');
});

test('editing a multi-valued tag preserves untouched imported tags and future inheritance',()=>{
 const initial={host:'h',tags:{role:['a','b'],region:'east'}};
 const edited={...initial,tags:{role:['a','c'],region:'east'}};
 const patch=localOverride(initial,edited,{host:'h'},'host');
 assert.deepEqual(patch,{host:'h',tags:{role:['a','c']}});
 assert.deepEqual(initial.tags.role,['a','b']);
});

test('console language survives reload and keeps diagnostic details and field values intact', async () => {
 const {currentLanguage, preferredLanguage, selectLanguage, diagnostic, msg} = await import('./i18n.js');
 const previous = currentLanguage();
 let stored = 'unsupported';
 const originalStorage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage');
 Object.defineProperty(globalThis, 'localStorage', {configurable: true, value: {
  getItem: () => stored,
  setItem: (_key, value) => { stored = value; }
 }});
 try {
  assert.equal(preferredLanguage(), 'en');
  selectLanguage('ja');
  assert.equal(preferredLanguage(), 'ja');
  assert.equal(msg('显示 {0} / {1}', 2, 7), '7 件中 2 件を表示');
  const name = 'prod-ホスト-{0}';
  assert.equal(msg('主机 · {0}', name), 'ホスト · ' + name);
  assert.equal(diagnostic('配置目录不可写，无法预览或发布: ' + name),
   '設定ディレクトリに書き込めないため、プレビューと適用ができません：' + name);
  selectLanguage('zh-CN');
  assert.equal(diagnostic('管理员令牌不正确'), '管理员令牌不正确');
  selectLanguage('en');
  assert.equal(diagnostic('管理员令牌不正确'), 'Incorrect administrator token.');
 } finally {
  selectLanguage(previous);
  if (originalStorage) Object.defineProperty(globalThis, 'localStorage', originalStorage);
  else delete globalThis.localStorage;
 }
});

test('api preserves HTTP status on non-JSON error responses and passes AbortSignal', async () => {
 const originalFetch = globalThis.fetch;
 let seenSignal = null;
 const controller = new AbortController();
 globalThis.fetch = async (_url, init) => {
  seenSignal = init.signal;
  return {
   ok: false,
   status: 502,
   text: async () => '<html>Bad Gateway</html>',
  };
 };
 try {
  await assert.rejects(
   api('status', 'GET', undefined, {signal: controller.signal}),
   err => err.status === 502 && err.message.includes('Bad Gateway')
  );
  assert.equal(seenSignal, controller.signal);
 } finally {
  globalThis.fetch = originalFetch;
 }
});

test('scoped item defaults follow selected owner and comma/trigger helpers stay stable', () => {
 const workspace = {
  effective: {
   hosts: [
    {host: 'agent-only', allowed_ips: ['127.0.0.1']},
    {host: 'switch-1', snmp_interfaces: [{id: 'snmp1', address: '10.0.0.1:161', version: '2c'}]},
   ],
   templates: [{name: 'Base'}],
  },
 };
 assert.equal(defaultScopedObject('items', workspace, {host: 'agent-only'}).mode, 'active');
 assert.equal(defaultScopedObject('items', workspace, {host: 'switch-1'}).mode, 'snmp');
 assert.equal(defaultScopedObject('items', workspace, {template: 'Base'}).mode, 'active');
 assert.deepEqual(parseCommaList('127.0.0.1, 10.0.0.0/24, '), ['127.0.0.1', '10.0.0.0/24']);
 assert.equal(triggerIdentity({name: 'High CPU'}), 'High CPU');
 assert.equal(triggerIdentity({id: 'trig-1', name: 'High CPU'}), 'trig-1');
});
