import starlight from '@astrojs/starlight';
import { defineConfig } from 'astro/config';

export default defineConfig({
  site: process.env.DOCS_SITE_URL,
  base: process.env.DOCS_BASE_PATH || '/',
  trailingSlash: 'always',
  integrations: [
    starlight({
      title: 'zabbix-proxy',
      description: 'Documentation for the Zabbix Agent and SNMP gateway for Guance DataWay.',
      logo: { src: './public/terminal.svg' },
      favicon: '/terminal.svg',
      locales: {
        root: { label: '简体中文', lang: 'zh-CN' },
        en: { label: 'English', lang: 'en' },
      },
      social: [
        { icon: 'gitlab', label: 'GitLab', href: 'https://gitlab.jiagouyun.com/guance/zabbix_proxy' },
      ],
      customCss: ['./src/docs.css'],
      components: { SocialIcons: './src/components/SourceLink.astro' },
      disable404Route: true,
      expressiveCode: { defaultProps: { frame: 'none' } },
      sidebar: [
        {
          label: '入门',
          translations: { en: 'Getting started' },
          items: [
            { slug: 'index', label: '概览', translations: { en: 'Overview' } },
            'quickstart',
            'deployment',
          ],
        },
        {
          label: '数据采集',
          translations: { en: 'Collection' },
          items: ['agent', 'snmp'],
        },
        {
          label: '配置与迁移',
          translations: { en: 'Configuration' },
          items: ['console', 'configuration', 'workflow', 'migration', 'server-sync'],
        },
        {
          label: '运行与维护',
          translations: { en: 'Operations' },
          items: ['dataway', 'storage', 'high-availability', 'troubleshooting'],
        },
        {
          label: '参考',
          translations: { en: 'Reference' },
          items: ['compatibility', 'cli', 'validation'],
        },
      ],
    }),
  ],
});
