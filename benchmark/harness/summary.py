"""Summarize the sanitized measurements without rerunning paid models."""

import csv
import itertools
import statistics
from pathlib import Path


def key(row):
    task = row['task'].split('-')[0]
    return row['phase'], ('short' if task.startswith('c') else task), row['variant']


def summarize(rows):
    observed = set()
    for row in rows:
        identity = (row['phase'], row['task'], row['model'], row['variant'], row['rep'])
        if identity in observed or int(row['input']) != int(row['cached']) + int(row['uncached']):
            raise ValueError(f'inconsistent row: {identity}')
        observed.add(identity)
    print('phase      suite variant  passed    secs rounds tools     input   uncached  output  API-sec')
    for (phase, suite, variant), group in itertools.groupby(sorted(rows, key=key), key):
        batch = list(group)
        totals = [sum(int(item[col]) for item in batch)
                  for col in ['passed', 'rounds', 'tools', 'input', 'uncached', 'output']]
        passed, rounds, tools, total, uncached, output = totals
        seconds = sum(float(item['seconds']) for item in batch)
        api = sum(float(item['api_seconds']) for item in batch)
        print(f'{phase:10} {suite:5} {variant:8} {passed:2}/{len(batch):<2} {seconds:7.1f} '
              f'{rounds:5} {tools:5} {total:9} {uncached:10} {output:7} {api:8.1f}')

    indexed = {(r['variant'], r['task'], r['model'], r['rep']): r for r in rows
               if r['phase'] in ('comparison', 'holdout') and r['variant'] in ('direct', 'reference')}
    pairs = sorted({k[1:] for k in indexed})
    both = wins = 0
    ratios = []
    for task in pairs:
        a, b = (indexed[(agent,) + task] for agent in ('direct', 'reference'))
        if a['passed'] == b['passed'] == '1':
            both += 1
            ratio = float(a['seconds']) / float(b['seconds'])
            wins += int(ratio < 1)
            ratios.append(ratio)
    print(f'Both passed {both}/{len(pairs)}. On those pairs Chronos finished first {wins} times. '
          f'Median paired time ratio: {statistics.median(ratios):.2f}.')


if __name__ == '__main__':
    with Path(__file__).with_name('live.csv').open(newline='') as handle:
        summarize(list(csv.DictReader(handle)))
