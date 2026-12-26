import test from 'node:test';
import assert from 'node:assert/strict';
import {api,localOverride,sameValue,parseRoute,routeHash,filterRows,rowsFor,putObject,removeObject,boundHosts,parseCommaList,triggerIdentity,defaultScopedObject,REDACTED,cleanObject,hasDuplicateIdentity,normalizeCorrelation,initialForwardConfig,buildForwardPayload,submitForwardConfig} from './api.js';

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

test('dual-write localization strings format cleanly in English and Japanese', async () => {
 const {currentLanguage, selectLanguage, msg} = await import('./i18n.js');
 const previous = currentLanguage();
 try {
  selectLanguage('en');
  assert.equal(msg('Zabbix Server 双写'), 'Zabbix Server dual-write');
  assert.equal(msg('已连通 {0}（{1} ms，协议响应：{2}）', '10.0.0.5:10051', 12, 'success'), 'Connected to 10.0.0.5:10051 (12 ms, protocol response: success)');
  selectLanguage('ja');
  assert.equal(msg('Zabbix Server 双写'), 'Zabbix Server デュアルライト');
  assert.equal(msg('已连通 {0}（{1} ms，协议响应：{2}）', '10.0.0.5:10051', 12, 'success'), '10.0.0.5:10051 に接続しました（12 ms、プロトコル応答: success）');
 } finally {
  selectLanguage(previous);
 }
});

test('localOverride prunes inherited redacted SNMP and discovery sentinels while preserving local ones', () => {
 const initial = {
  host: 'sw1',
  snmp_interfaces: [{id: 'snmp1', address: '10.0.0.1:161', version: '2c', community: REDACTED, max_repetitions: 10}],
 };
 const edited = structuredClone(initial);
 edited.snmp_interfaces[0].max_repetitions = 20;
 // Inherited/imported interface (no local inline community): strip <redacted> so inheritance applies.
 const inheritedPatch = localOverride(initial, edited, {host: 'sw1'}, 'host');
 assert.equal(Object.hasOwn(inheritedPatch.snmp_interfaces[0], 'community'), false);
 assert.equal(inheritedPatch.snmp_interfaces[0].max_repetitions, 20);
 // Local inline secret (redacted in draft response): preserve <redacted> so backend restores from prior draft.
 const localPatch = localOverride(initial, edited, {host: 'sw1', snmp_interfaces: [{id: 'snmp1', community: REDACTED}]}, 'host');
 assert.equal(localPatch.snmp_interfaces[0].community, REDACTED);

 const discInitial = {
  key: 'lld.rule',
  discovery: {
   lifetime: '1d',
   host_prototypes: [{
    id: 'hp1',
    configuration: {
     host: '{#H}',
     snmp_interfaces: [{id: 'snmp1', community: REDACTED}],
     macros: {'{$SECRET}': REDACTED, '{$KEEP}': '1'},
    },
   }],
  },
 };
 const discEdited = structuredClone(discInitial);
 discEdited.discovery.lifetime = '7d';
 const discInherited = localOverride(discInitial, discEdited, {key: 'lld.rule'}, 'key');
 assert.equal(Object.hasOwn(discInherited.discovery.host_prototypes[0].configuration.snmp_interfaces[0], 'community'), false);
 assert.equal(Object.hasOwn(discInherited.discovery.host_prototypes[0].configuration.macros, '{$SECRET}'), false);
 assert.equal(discInherited.discovery.host_prototypes[0].configuration.macros['{$KEEP}'], '1');
});

test('cleanObject strips all runtime yaml-ignored fields recursively while preserving user maps', () => {
 const host = {
  host: 'web-1',
  semantics_version: '7.0',
  api_source_id: '101',
  api_selection_name: 'web-1',
  state_identity: 'sid',
  macro_priority: {'{$A}': 1},
  discovery_owner: 'owner',
  discovery_prototype: 'proto',
  timezone: 'UTC',
  regular_expressions: {re: []},
  tags: {timezone: 'Asia/Shanghai', base: '/srv', tls: 'yes'},
  items: [
   {key: 'host.obj', host_object_item: true},
   {
    id: 42,
    key: 'lld.fs',
    original_key: 'lld.fs',
    semantics_version: '7.0',
    api_source_id: '202',
    manual_enabled: true,
    discovery_key: 'dk',
    discovery_macros: {'{#FS}': '/'},
    discovery: {
     lifetime: '1d',
     lld_context: {a: 'b'},
     trigger_prototypes: [{id: 'tp1', auto_id: true, api_source_id: '303', expression: 'last(//k)>0'}],
     host_prototypes: [{
      id: 'hp1',
      tls: {ca: '/etc/ca.pem', cert: '/etc/c.pem', key: '/etc/k.pem'},
      timezone: 'UTC',
      base: '/etc/zabbix',
      template_catalog: [{name: 'Linux'}],
      global_macros: {'{$G}': '1'},
      configuration: {host: '{#H}', api_source_id: '404', snmp_interfaces: [{id: 'snmp1', address: '1.2.3.4:161'}]},
     }],
    },
   },
  ],
 };
 const cleaned = cleanObject(host);
 assert.equal(cleaned.semantics_version, '7.0');
 assert.deepEqual(cleaned.tags, {timezone: 'Asia/Shanghai', base: '/srv', tls: 'yes'});
 for (const k of ['api_source_id', 'api_selection_name', 'state_identity', 'macro_priority', 'discovery_owner', 'discovery_prototype', 'timezone', 'regular_expressions']) {
  assert.equal(Object.hasOwn(cleaned, k), false, `expected host.${k} to be stripped`);
 }
 assert.equal(cleaned.items.length, 1);
 const item = cleaned.items[0];
 for (const k of ['id', 'original_key', 'semantics_version', 'api_source_id', 'manual_enabled', 'discovery_key', 'discovery_macros']) {
  assert.equal(Object.hasOwn(item, k), false, `expected item.${k} to be stripped`);
 }
 assert.equal(Object.hasOwn(item.discovery, 'lld_context'), false);
 assert.equal(item.discovery.trigger_prototypes[0].id, 'tp1');
 assert.equal(Object.hasOwn(item.discovery.trigger_prototypes[0], 'auto_id'), false);
 const hp = item.discovery.host_prototypes[0];
 assert.equal(hp.id, 'hp1');
 for (const k of ['tls', 'timezone', 'base', 'template_catalog', 'global_macros']) {
  assert.equal(Object.hasOwn(hp, k), false, `expected host_prototype.${k} to be stripped`);
 }
 assert.equal(Object.hasOwn(hp.configuration, 'api_source_id'), false);
 assert.equal(hp.configuration.snmp_interfaces[0].id, 'snmp1');
});

test('null draft document is handled safely by rowsFor, putObject and removeObject', () => {
 const workspace = {draft: {document: null}, effective: {hosts: [{host: 'h1', items: [{key: 'cpu'}]}]}};
 assert.equal(rowsFor(workspace, 'hosts').length, 1);
 assert.equal(rowsFor(workspace, 'items').length, 1);
 assert.deepEqual(putObject(null, 'hosts', {value: {host: ''}, isNew: true}, {host: 'h1'}), {hosts: [{host: 'h1'}]});
 assert.deepEqual(removeObject(null, 'hosts', {value: {host: 'h1'}}), {hosts: []});
});

test('dual-write config helpers handle null heartbeat, explicit zero, and safe disable with hidden invalid fields', () => {
 assert.equal(initialForwardConfig({zabbix_forward: {forward_heartbeat: null}}).forward_heartbeat, true);
 assert.equal(initialForwardConfig({zabbix_forward: {forward_heartbeat: false}}).forward_heartbeat, false);
 const zeroPayload = buildForwardPayload({enabled: true, address: ' 10.0.0.1:10051 ', timeout: '', max_queue: 0, batch: 0, workers: 0, forward_heartbeat: false, tls_mode: 'unencrypted', psk_identity: '', psk_file: '', hosts: ['b', 'a', 'b']});
 assert.equal(zeroPayload.max_queue, 0);
 assert.equal(zeroPayload.batch, 0);
 assert.equal(zeroPayload.workers, 0);
 assert.deepEqual(zeroPayload.hosts, ['a', 'b']);

 const initialPersisted = initialForwardConfig({zabbix_forward: {enabled: true, address: '10.0.0.5:10051', timeout: '5s'}});
 const dirtyDisabled = {...initialPersisted, enabled: false, address: 'invalid-no-port', timeout: '999s'};
 const disabled = submitForwardConfig(dirtyDisabled, initialPersisted);
 assert.equal(disabled.enabled, false);
 assert.equal(disabled.address, '10.0.0.5:10051');
 assert.equal(disabled.timeout, '5s');

 const emptyInitial = initialForwardConfig({});
 assert.equal(submitForwardConfig({...emptyInitial, enabled: false, address: 'bad'}, emptyInitial), null);
});

test('normalizeCorrelation pre-populates used formula IDs to avoid duplicates', () => {
 const normalized = normalizeCorrelation({
  name: 'r1',
  filter: {evaltype: '1', conditions: [{type: '1', tag: 'a'}, {type: '1', tag: 'b', formulaid: 'A'}]},
  operations: [{type: '0'}],
 });
 assert.deepEqual(normalized.filter.conditions.map(c => c.formulaid), ['B', 'A']);
});

test('hasDuplicateIdentity detects existing objects across draft and effective scopes', () => {
 const workspace = {
  draft: {document: {hosts: [{host: 'local-h', items: [{key: 'local.k'}]}], templates: [{name: 'local-t'}]}},
  effective: {hosts: [{host: 'eff-h', triggers: [{id: 't1', name: 'T1'}]}], templates: []},
 };
 assert.equal(hasDuplicateIdentity(workspace, 'hosts', {isNew: true}, {host: 'local-h'}), true);
 assert.equal(hasDuplicateIdentity(workspace, 'hosts', {isNew: true}, {host: 'eff-h'}), true);
 assert.equal(hasDuplicateIdentity(workspace, 'hosts', {isNew: true}, {host: 'new-h'}), false);
 assert.equal(hasDuplicateIdentity(workspace, 'templates', {isNew: true}, {name: 'local-t'}), true);
 assert.equal(hasDuplicateIdentity(workspace, 'items', {host: 'local-h', isNew: true}, {key: 'local.k'}), true);
 assert.equal(hasDuplicateIdentity(workspace, 'triggers', {host: 'eff-h', isNew: true}, {id: 't1', name: 'Other'}), true);
 assert.equal(hasDuplicateIdentity(workspace, 'triggers', {host: 'eff-h', isNew: true}, {id: 't2', name: 'Other'}), false);
});

test('locale catalogs stay synchronized and translate all console diagnostics', async () => {
 const fs = await import('node:fs');
 const enRaw = fs.readFileSync(new URL('./locales/en.json', import.meta.url), 'utf8');
 const jaRaw = fs.readFileSync(new URL('./locales/ja.json', import.meta.url), 'utf8');
 const en = JSON.parse(enRaw);
 const ja = JSON.parse(jaRaw);
 const countKeys = raw => [...raw.matchAll(/^\s*"((?:\\.|[^"])+)":/gm)].length;
 assert.equal(countKeys(enRaw), Object.keys(en).length, 'duplicate keys in en.json');
 assert.equal(countKeys(jaRaw), Object.keys(ja).length, 'duplicate keys in ja.json');
 assert.deepEqual(Object.keys(en).sort(), Object.keys(ja).sort());
 const {currentLanguage, selectLanguage, diagnostic} = await import('./i18n.js');
 const previous = currentLanguage();
 try {
  selectLanguage('en');
  assert.equal(diagnostic('导入文件不能超过 2 MiB。'), 'Import files must be 2 MiB or smaller.');
  assert.equal(diagnostic('登录尝试过于频繁，请稍后再试'), 'Too many sign-in attempts. Please try again later.');
  assert.equal(diagnostic('PSK 凭据文件路径必须来自服务端已有配置'), 'PSK credential file path must come from the existing server configuration.');
  assert.equal(diagnostic('源文件写入失败且源文件恢复失败: disk full'), 'Writing and restoring the source file both failed: disk full');
  assert.equal(diagnostic('导入文件 "/etc/passwd" 必须来自服务端已有配置或控制台导入目录'), 'Import file "/etc/passwd" must come from the existing server configuration or the console import directory.');
  selectLanguage('ja');
  assert.equal(diagnostic('登录尝试过于频繁，请稍后再试'), 'ログイン試行が多すぎます。しばらくしてから再試行してください。');
  assert.equal(diagnostic('导入文件 "/etc/passwd" 必须来自服务端已有配置或控制台导入目录'), 'インポートファイル "/etc/passwd" はサーバー側の既存設定またはコンソールのインポートディレクトリにある必要があります。');
 } finally {
  selectLanguage(previous);
 }
});
