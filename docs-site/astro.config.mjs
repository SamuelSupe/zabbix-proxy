import { readdirSync } from 'node:fs';
import starlight from '@astrojs/starlight';
import { defineConfig } from 'astro/config';

const base = '/' + (process.env.DOCS_BASE_PATH || '').split('/').filter(Boolean).join('/');

export default defineConfig({
  site: process.env.DOCS_SITE_URL,
  base,
  // Preserve bookmarks to the former English routes.
  redirects: Object.fromEntries(readdirSync(new URL('./src/content/docs/', import.meta.url))
    .filter(name => /\.mdx?$/.test(name)).map(name => {
      const topic = name === 'index.mdx' ? '' : name.replace(/\.mdx?$/, '') + '/';
      return ['/en/' + topic, base.replace(/\/$/, '') + '/' + topic];
    })),
  trailingSlash: 'always',
  integrations: [
    starlight({
      title: 'zabbix-proxy',
      description: 'Documentation for the Zabbix Agent and SNMP gateway for Guance DataWay.',
      logo: { src: './public/terminal.svg' },
      favicon: '/terminal.svg',
      locales: {
        root: { label: 'English', lang: 'en' },
        'zh-cn': { label: '简体中文', lang: 'zh-CN' },
        ja: { label: '日本語', lang: 'ja' },
      },
      social: [
        { icon: 'github', label: 'GitHub', href: 'https://github.com/SamuelSupe/zabbix-proxy' },
      ],
      customCss: ['./src/docs.css'],
      components: { SocialIcons: './src/components/SourceLink.astro' },
      disable404Route: true,
      expressiveCode: { defaultProps: { frame: 'none' } },
      sidebar: [
        {
          label: 'Getting started',
          translations: { 'zh-CN': '入门', ja: 'はじめに' },
          items: [
            { slug: 'index', label: 'Overview', translations: { 'zh-CN': '概览', ja: '概要' } },
            'quickstart',
            'deployment',
          ],
        },
        {
          label: 'Collection',
          translations: { 'zh-CN': '数据采集', ja: 'データ収集' },
          items: ['agent', 'snmp'],
        },
        {
          label: 'Configuration',
          translations: { 'zh-CN': '配置与迁移', ja: '設定と移行' },
          items: ['console', 'configuration', 'workflow', 'migration', 'server-sync'],
        },
        {
          label: 'Operations',
          translations: { 'zh-CN': '运行与维护', ja: '運用' },
          items: ['dataway', 'storage', 'high-availability', 'troubleshooting'],
        },
        {
          label: 'Reference',
          translations: { 'zh-CN': '参考', ja: 'リファレンス' },
          items: ['compatibility', 'cli', 'validation'],
        },
      ],
    }),
  ],
});
