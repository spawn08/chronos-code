// @ts-check
// `@type` JSDoc annotations allow editor autocompletion and type checking
// (when paired with `@ts-check`).

import { readFile } from 'node:fs/promises';
import { themes as prismThemes } from 'prism-react-renderer';

/** @type {import('@docusaurus/types').Config} */
const config = {
  title: 'Chronos Code',
  tagline: 'A coding agent for your terminal',
  favicon: 'img/favicon.ico',

  // GitHub Pages deployment config
  url: 'https://spawn08.github.io',
  baseUrl: '/chronos-code/',

  organizationName: 'spawn08',
  projectName: 'chronos-code',
  deploymentBranch: 'gh-pages',
  trailingSlash: false,

  onBrokenLinks: 'throw',
  onBrokenAnchors: 'throw',
  onBrokenMarkdownLinks: 'throw',

  i18n: {
    defaultLocale: 'en',
    locales: ['en'],
  },

  // Only the search dialog loads the generated index. Keep queries local.
  plugins: [({siteDir}) => ({
    name: 'local-search',
    async allContentLoaded({allContent, actions}) {
      const content = /** @type {import('@docusaurus/plugin-content-docs').LoadedContent} */
        (allContent['docusaurus-plugin-content-docs'].default);
      const index = await Promise.all(content.loadedVersions[0].docs.filter(doc => !doc.unlisted).map(async doc => {
        const text = await readFile(doc.source.replace('@site', siteDir), 'utf8');
        return {
          title: doc.title, description: doc.description, url: doc.permalink,
          terms: [...new Set(text.toLowerCase().match(/[a-z0-9_/-]+/g))].join(' '),
        };
      }));
      await actions.createData('index.json', index);
    },
  })],

  presets: [
    [
      'classic',
      /** @type {import('@docusaurus/preset-classic').Options} */
      ({
        docs: {
          sidebarPath: './sidebars.js',
          editUrl: 'https://github.com/spawn08/chronos-code/tree/main/docs/',
          routeBasePath: '/',
          // Show last git update time on each page
          showLastUpdateTime: true,
          showLastUpdateAuthor: false,
        },
        blog: {
          onInlineAuthors: 'ignore',
          showReadingTime: true,
          editUrl: 'https://github.com/spawn08/chronos-code/tree/main/docs/',
          blogTitle: 'Chronos Code Announcements',
          blogDescription: 'Release notes and announcements for Chronos Code',
          postsPerPage: 10,
          feedOptions: {
            type: ['rss', 'atom'],
            xslt: true,
          },
        },
        theme: {
          customCss: './src/css/custom.css',
        },
      }),
    ],
  ],

  themeConfig:
    /** @type {import('@docusaurus/preset-classic').ThemeConfig} */
    ({
      // Social preview card (shown when sharing the link on social media / GitHub)
      image: 'img/chronos-code-social-card.png',

      // Meta tags for social sharing
      metadata: [
        { name: 'twitter:card', content: 'summary_large_image' },
        { name: 'twitter:site', content: '@spawn08' },
        { name: 'twitter:creator', content: '@spawn08' },
        {
          name: 'description',
          content:
            'Install Chronos Code, follow a task from prompt to passing test, and learn how to control context, tools and approvals.',
        },
        {
          property: 'og:description',
          content:
            'Install Chronos Code, follow a task from prompt to passing test, and learn how to control context, tools and approvals.',
        },
        { property: 'og:type', content: 'website' },
      ],

      navbar: {
        title: 'Chronos Code',
        logo: {
          alt: 'Chronos Code Logo',
          src: 'img/logo.svg',
        },
        items: [
          { to: '/getting-started', label: 'Get started', position: 'left' },
          { to: '/agent-loop', label: 'How it works', position: 'left' },
          { to: '/configuration', label: 'Configuration', position: 'left' },
          {
            href: 'https://github.com/spawn08/chronos-code',
            label: 'GitHub',
            position: 'right',
          },
        ],
      },

      footer: {
        style: 'dark',
        links: [
          {
            title: 'Docs',
            items: [
              { label: 'Getting Started',    to: '/getting-started' },
              { label: 'Using Chronos Code', to: '/using-chronos-code' },
              { label: 'Headless and Automation', to: '/headless' },
            ],
          },
          {
            title: 'Configure',
            items: [
              { label: 'Configuration',          to: '/configuration' },
              { label: 'Agents and Skills',      to: '/agents-and-skills' },
              { label: 'Permissions and Safety', to: '/security' },
              { label: 'Best Practices',         to: '/best-practices' },
            ],
          },
          {
            title: 'More',
            items: [
              { label: 'GitHub',      href: 'https://github.com/spawn08/chronos-code' },
              { label: 'Releases',    href: 'https://github.com/spawn08/chronos-code/releases' },
              { label: 'Blog',        to: '/blog' },
            ],
          },
        ],
        copyright: `Copyright © ${new Date().getFullYear()} spawn08. Built with Docusaurus.`,
      },

      prism: {
        theme: prismThemes.github,
        darkTheme: prismThemes.dracula,
        additionalLanguages: ['bash', 'powershell', 'yaml', 'go', 'json', 'toml', 'diff'],
      },

      colorMode: {
        defaultMode: 'light',
        disableSwitch: false,
        respectPrefersColorScheme: true,
      },

    }),
};

export default config;
