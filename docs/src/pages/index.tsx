import React, {useState} from 'react';
import Layout from '@theme/Layout';
import Link from '@docusaurus/Link';
import styles from './index.module.css';

const stages = [
  {label: 'Inspect', command: 'file_read  shipping.cjs', output: 'module.exports = cents => cents > 5000;',
    detail: 'The agent reads the rule. At exactly 5000 cents the comparison returns false.', control: '/inspect', action: 'See the source it read'},
  {label: 'Plan', command: 'Plan ready for review', output: '1. Test 4999, 5000 and 5001 cents.\n2. Fix the comparison.\n3. Run the same tests again.',
    detail: 'You can revise the plan before project edits begin. Individual tool permissions still apply.', control: '/plan', action: 'Check plan mode'},
  {label: 'Edit', command: 'file_edit  shipping.cjs', output: '- module.exports = cents => cents > 5000;\n+ module.exports = cents => cents >= 5000;',
    detail: 'After reproducing the failure at 5000, the agent changes one comparison. Review the test file too.', control: '/diff', action: 'Review the working tree'},
  {label: 'Verify', command: 'node --test shipping.test.cjs', output: '✓ 4999   below the threshold\n✓ 5000   exactly at the threshold\n✓ 5001   above the threshold',
    detail: 'All three boundary cases pass. This checks the shipping rule, not the rest of the checkout flow.', control: '/inspect operational', action: 'Review verification status'},
];
const guides = [
  ['using-chronos-code', 'Steer a running task', 'Change direction, inspect a tool call or stop a turn.'],
  ['best-practices', 'Write a better prompt', 'Give the agent a failing case and a clear finish line.'],
  ['memory-and-sessions', 'Pick up where you left off', 'Resume a task or keep a useful fact for next time.'],
  ['security', 'Decide what can run', 'Review an approval and set project boundaries.'],
  ['agents-and-skills', 'Teach project conventions', 'Turn recurring instructions into reusable skills.'],
  ['headless', 'Automate a workflow', 'Run once, cap spending and collect structured results.'],
];

function Walkthrough() {
  const [current, select] = useState(0);
  const step = stages[current];
  return <section className={styles.console} aria-label="Example agent session">
    <div className={styles.bar}><span>~/chronos-shipping</span><span>Example session</span></div>
    <div className={styles.prompt}><b>›</b> Free shipping should start at $50. Find the bug, fix it and test the boundary.</div>
    <div className={styles.steps} role="group" aria-label="Choose a step">
      {stages.map(({label}, i) => <button key={label} aria-pressed={i === current} onClick={() => select(i)}>{label}</button>)}
    </div>
    <div aria-live="polite" className={styles.turn}>
      <code>{step.command}</code><pre>{step.output}</pre><p>{step.detail}</p>
      <div className={styles.control}><code>{step.control}</code> {step.action}</div>
    </div>
  </section>;
}

export default function Home() {
  return <Layout title="Documentation" description="Learn to use Chronos Code in your terminal. Follow an example fix, review tool calls and verify the result.">
    <main className={styles.home}>
      <div className={styles.hero}>
        <div>
          <div className={styles.eyebrow}>Chronos Code / Documentation</div>
          <h1>From prompt to <em>passing test.</em></h1>
          <p>Chronos Code is a coding agent for your terminal. Follow a fix step by step, choose what the agent can run and check the result yourself.</p>
          <div className={styles.actions}>
            <Link to="/getting-started">Fix your first bug <span aria-hidden="true">→</span></Link>
            <Link to="/agent-loop">How it works</Link>
          </div>
        </div>
        <Walkthrough />
      </div>
      <section aria-labelledby="task-heading">
        <h2 id="task-heading">What would you like to do?</h2>
        <div className={styles.guides}>
          {guides.map(([path, title, description]) => <Link to={`/${path}`} key={path}>
            <strong>{title}<span aria-hidden="true">↗</span></strong>{description}
          </Link>)}
        </div>
      </section>
      <nav className={styles.references} aria-label="More guides">
        <strong>Quick links</strong>
        <Link to="/overview">Feature overview</Link><Link to="/web-search">Web search</Link><Link to="/mcp">MCP servers</Link>
        <Link to="/configuration">YAML settings</Link><Link to="/getting-started#troubleshooting">Troubleshooting</Link>
      </nav>
    </main>
  </Layout>;
}
