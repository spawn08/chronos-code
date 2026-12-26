// @ts-check
/** @type {import('@docusaurus/plugin-content-docs').SidebarsConfig} */
const sidebars = {
  mainSidebar: [
    {type: 'category', label: 'Start here', collapsed: false, items: [
      'getting-started', 'agent-loop', 'using-chronos-code', 'best-practices',
    ]},
    {type: 'category', label: 'Control the agent', collapsed: false, items: [
      'memory-and-sessions', 'security', 'agents-and-skills', 'web-search', 'mcp',
    ]},
    {type: 'category', label: 'Reference', collapsed: false, items: [
      'configuration', 'rollback', 'headless', 'headless-integration', 'deployment',
    ]},
    {type: 'category', label: 'Explore', items: [
      'overview', 'use-cases', 'why-chronos-code', 'comparison',
    ]},
  ],
};
export default sidebars;
