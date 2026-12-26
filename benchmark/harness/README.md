# Live harness benchmarks · 2026-12-26

**Quality tied. The reference agent was faster overall.** Against the original Chronos
build the optimized loop took 65% less time on the short suite and used 88%
fewer input tokens. This is not evidence of a general speed win over the reference agent.

## Matched tasks

The main comparison is `direct` (Chronos `9b20ee7`) versus `reference`
(external reference revision `dfe646a`). Counts include failed grades;
seconds are summed agent runtimes, not the elapsed time of the parallel batch.
The cache follow-up is a separate experiment below.

| Workload | Chronos passed | reference passed | Chronos s | reference s | Chronos / reference tools | Chronos / reference model calls |
|---|---:|---:|---:|---:|---:|---:|
| Short · GPT-6.2 Sol | 12/12 | 12/12 | 136.6 | 115.4 | 54 / 51 | 60 / 57 |
| Short · GPT-6.1 Terra | 10/12 | 10/12 | 176.4 | 130.1 | 49 / 58 | 61 / 61 |
| Warehouse · both | 2/2 | 2/2 | 62.3 | 49.1 | 21 / 14 | 23 / 16 |
| Ten-message session · both | 2/2 | 2/2 | 173.8 | 138.5 | 47 / 45 | 66 / 58 |
| Two held-out Go changes · Sol | 2/2 | 2/2 | 248.7 | 228.1 | 51 / 38 | 36 / 31 |
| **Total** | **28/30** | **28/30** | **797.8** | **661.1** | **222 / 206** | **246 / 223** |

Both passed the same 28 runs. On those, Chronos finished first 6 times;
median paired time ratio was 1.25. Both failed the Terra rename twice:
the tests and compatibility alias passed but the grader found an additional
reference to the old name. Don't count a successful process exit as a pass.

For 24 short runs Chronos used **103 vs 109 tool calls**, but **28,675 vs
20,694 output tokens**. Of the 67.5 s time gap, 62.8 s was in the measured
Azure request intervals. Fewer tool calls alone didn't buy lower latency.
For the two warehouse builds Chronos used **115,321 vs 293,271 input tokens**;
the ten-message sessions were more expensive (**1,263,930 vs 1,094,770**).

## What changed from the previous build?

Compare **one** short pass per model (12 tasks, repetition 1 only) for parity:

| Chronos | Passed | Seconds | Calls | Tool calls | Input | Uncached | Output |
|---|---:|---:|---:|---:|---:|---:|---:|
| `2a66ed5` | 10/12 | 453.0 | 178 | 260 | 1,369,458 | 786,108 | 27,616 |
| `9b20ee7` | 11/12 | 158.8 | 61 | 52 | 168,473 | 74,923 | 14,412 |

- A pilot exposed repeated invalid reads supplying both range conventions.
  Present only one range schema; keep legacy handler support for replay.
- Requiring plans and loading skills on routine work cost complete model
  rounds. Use them selectively. In normal permission mode the initial list
  fell from 17 to 8. The preapproved sandbox saw 3 (shell and dispatch).
- Full shell receipts stay in the journal and tool stream. The model gets
  compact successful foreground results. Failures, incomplete output,
  unfamiliar fields and background job IDs keep their original receipts.
- Don't rerun a task in advisory mode solely for a missing inferred test
  receipt. Report that gap; retain repairs for failed, stale, explicit or
  enforced verification. Direct Python unittest evidence must show a
  nonempty passing suite, not just exit zero.
- A failed data task used two computations that shared the same mistaken
  assumption. The policy now asks for representative inputs and investigation
  of surprising exclusions, not a second calculation by default.

## Project-context cache follow-up · `3ff62af`

The two independent Go tasks both had project instructions. Appending the
same scoped instructions **after** each new tool result broke prefix reuse.
The fix keeps those instructions and annotations beside the latest live request,
recomputing them on every model round. Changed rules still invalidate the
prefix. Tests cover stale rule replacement, trimming and intact tool pairs.

Both tasks were rerun on Sol after this change, including the hidden suites.
These measurements **do not replace** the earlier scores. The runner used
fresh HTTPS connections to avoid an idle relay timeout. No new repetitions
of the six short tasks or the warehouse are included in this follow-up.

| Go snapshot | Chronos before | Chronos after | reference | After: cached / total input |
|---|---:|---:|---:|---:|
| Header timeout | 72.9 s | 63.5 s | 73.2 s | 46,526 / 101,960 |
| Recursive subagent costs | 175.9 s | 130.9 s | 154.9 s | 643,434 / 704,731 |

All three builds passed both. Chronos went from zero cached tokens out of
911,347 to **689,960 cached** out of **806,691**. Uncached input fell to
116,731 (vs 77,253 for reference). Chronos took 194.4 s and 27 model calls versus
228.1 s and 31 calls for reference. Different trajectories and small samples mean
these are observed results, not a claim that caching alone caused the improvement.

## Method and limits

- Original `eval/prompt/tasks/c1`–`c6` from the comparison checkout: inventory
  fixes, SemVer (145 cases), data report, Git regression, rename and log analysis.
  Two passes per model with reversed order. `eval/long/tasks/l1` and `l2` ran
  once per model. `l2` resumed one session for all ten messages. Memory disabled
  on long tasks. Short tasks had clean homes, default memory, no prior records.
- `r3` and `r4` from the 2026-12-25 real-task archive: streamed header timeout
  and recursive subagent cost accounting. Sol only. Original Go snapshots and
  graders. Graders and hidden tests copied in **after** each agent exited.
  `go vet`, package tests and held-out tests required. Memory off. One interrupted
  reference r3 connection was discarded and retried with fresh HTTPS connections;
  the retry is the only scored r3 for the reference agent. A 0.3 s difference is a tie in practice.
- Linux arm64 Docker, short/long image (2 CPUs, 1800 MiB) and
  repository image (3 CPUs, 2300 MiB). No container internet. A host relay
  forwarded the agents' requests to Azure OpenAI `/openai/v1/responses` with
  `gpt-6.2-sol` or `gpt-6.1-terra`, medium effort. The key stayed on the host.
  Native serialization differs: the reference agent sends a prompt cache key; Chronos's
  Azure adapter requests a reasoning summary but doesn't send that key.
  Chronos used shipping grammar tags, `run --thinking medium --strict-mcp-config
  --dangerously-skip-permissions --output-format stream-json` in the disposable
  sandbox; the reference agent used a trusted project, `-p --json` and `-c` for continuation.
  This does not benchmark interactive approvals or an active MCP fleet.
- Run the original task setup, use its working directory and prompt unchanged,
  then run `check.sh`. The six short and two long fixtures mount the original task
  directory, as in the original runners. Their checks are not blind. Short and
  long tasks were used while tuning; the two repository changes were new to the
  candidate. No task-specific prompts or model-specific grading adjustments.
- The reported candidate and reference runs were **not all simultaneous**.
  Concurrency, toolchain cache, sampling and provider load vary. No fixed seeds,
  confidence claims, invoice estimates or comparisons to other hardware.

## Evidence

[Raw measurements](live.csv) contain no conversations, code, tool arguments or
credentials. Run `python3 benchmark/harness/summary.py` (Python 3.11+) to
recalculate grouped totals and paired times offline. Repeating the paid agent
runs requires the separate task checkout, archive, container images and Azure
access. The CSV is a measurement ledger, not a replay of model completions.

- `seconds` sums subprocess runtimes over messages, excluding fixture setup and
  grading. `api_seconds` sums measured upstream HTTP intervals within those
  runtimes. `rounds` counts model requests and `tools` counts returned function
  calls, not the number of commands inside a shell script.
- Azure `input` includes `cached`; `uncached` is their difference. `output`
  includes reasoning. `first_input` and `schemas` describe the first call.
- `baseline` is the original measurement. `ablation` includes the smaller
  prompt with normal (`next`) vs shell-oriented (`fast`) tools on Sol, then
  `slim` and `lean` context experiments. `comparison/final` is the earlier
  frozen prompt (`38aea56`), **not** the shipped `direct` revision. `holdout`
  records the independent snapshots. Follow-ups are labeled `recheck`.


## Azure routing and reasoning follow-up

[Eight additional live runs](azure.csv) used the same warehouse and ten-message
session workloads, the new framework cache routing (`fa4d3ac`), and a stable
opaque key on every call in each session. All eight passed. Both groups used
the Azure Responses API. The medium group ran first. The auto group also had
the shorter delivery guidance, so this does **not** isolate reasoning as the
only change. No provider-side cache status was inferred from local hashes.

On the two ten-message tasks combined, fixed medium reused 1,022,405 out of
1,133,741 input tokens (90.2%). Auto reused 1,030,922 out of 1,234,072 (83.5%)
and generated 13,271 vs 15,717 output tokens. Auto took longer on both single
warehouse builds. Use fixed medium for repeatability; auto is opt-in. Neither
setting guarantees a cache hit or improved latency. No raw keys were recorded
in this table.
