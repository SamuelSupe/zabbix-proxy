import english from './locales/en.json' with {type: 'json'};
import chinese from './locales/zh-CN.json' with {type: 'json'};
import japanese from './locales/ja.json' with {type: 'json'};

export const languages = {en: 'English', 'zh-CN': '简体中文', ja: '日本語'};
const catalogs = {en: english, 'zh-CN': chinese, ja: japanese};
const storageKey = 'zabbix-proxy.console.language';

export function preferredLanguage() {
  try {
    const stored = globalThis.localStorage.getItem(storageKey);
    if (Object.hasOwn(languages, stored)) return stored;
  } catch { /* Storage may be disabled. Keep the selection for this session. */ }
  return 'en';
}

let language = preferredLanguage();
export function currentLanguage() { return language; }

export function selectLanguage(next) {
  if (!Object.hasOwn(languages, next)) return language;
  language = next;
  try { globalThis.localStorage.setItem(storageKey, next); } catch {}
  return next;
}

export function msg(source, ...values) {
  const catalog = catalogs[language];
  const text = Object.hasOwn(catalog, source) ? catalog[source] : source;
  return values.length ? text.replace(/\{(\d+)\}/g, (_, index) => values[index] ?? '') : text;
}

// Keep unrecognized engine diagnostics and external details in their original form.
export function diagnostic(text) {
  if (!text) return text;
  if (Object.hasOwn(english, text)) return msg(text);
  const split = text.indexOf(': ');
  if (split >= 0 && Object.hasOwn(english, text.slice(0, split))) {
    return msg(text.slice(0, split)).replace(/[.。]$/, '') + msg('：') + text.slice(split + 2);
  }
  const field = /^(\S+) 必须通过服务端配置文件管理$/.exec(text);
  if (field) return msg('{0} 必须通过服务端配置文件管理', field[1]);
  const imp = /^导入文件 (.+) 必须来自服务端已有配置或控制台导入目录$/.exec(text);
  return imp ? msg('导入文件 {0} 必须来自服务端已有配置或控制台导入目录', imp[1]) : text;
}
