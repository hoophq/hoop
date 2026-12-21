---
name: bench
description: Answer a project question with a measurement that someone else can run again - a Go benchmark, a latency or throughput run through the sidecar, an accuracy run on a labeled corpus, or a comparison of libraries, models or vendors - and file the result in the project dossier. Use when a decision depends on a number. Not for a question that reading can answer (use /lead:investigate).
argument-hint: <the question>
---

# Benchmark one question

Input: a question a number can answer. Output: `bench/<topic>.md` in the dossier, and a harness
that one command runs again.

Read `${CLAUDE_PLUGIN_ROOT}/references/dossier.md` first, then load the dossier.

## 1. Write the decision rule before the first run

Name the options, the metric, the load, and the threshold that decides: "A is chosen if the p99
overhead is under 2 ms at 1,000 queries a second. Otherwise B." Show the rule to the user. A
threshold written after the numbers is a justification, not a test.

## 2. Pick the harness

Extend what exists before you write a new one.

| The question | The harness |
|---|---|
| Is this Go change faster, or lighter? | `go test -run '^$' -bench <Name> -benchmem -count 10` on the base and on the change, compared with `benchstat` (`go install golang.org/x/perf/cmd/benchstat@latest`) |
| Accuracy or throughput of guardrails, masking, the analyzer, OCR | `hoophq/hoop-benchmarks`. Its README lists each command, what it measures and where its results are. It is private: its fixtures copy wire formats. |
| Latency or throughput through a running sidecar | `hoophq/sidecar-loadtest`. Read its README first. |
| Library, model or vendor A against B | A harness next to the closest existing one, on the same input |
| Wall time of a CLI command | `hyperfine`, when it is installed |

A harness for one project only lives in the dossier folder. One that the next project can use goes
to `hoophq/hoop-benchmarks`, as a PR.

## 3. Run it so the number means something

- One command runs it again. Write that command in the report.
- The input has a version: a file with its hash, or a generator with its seed.
- Both sides get the same input, the same machine and the same tuning effort. Never tune one side.
- Timing: warm up, then 10 runs or more. Report the median and the spread, never one run.
- Name the machine. A cloud sandbox is noisy: use it for A against B on that machine, never for an
  absolute number someone will quote.
- A run that cannot evaluate a case exits non-zero. Partial metrics are biased.
- A surprising result is a finding to check before it is a result to report. Run it again, read
  the harness, then believe it.

## 4. Write

From `${CLAUDE_PLUGIN_ROOT}/templates/bench.md`. The verdict first, against the rule from step 1.
Then:

- No number without the command that printed it.
- "Not measured" lists what a reader could assume and the run does not show.
- If the rule gives no clear winner, say that. Do not pick one with a new rule.
- A chart only when it shows what the table cannot. Use the `dataviz` skill for it.

## 5. Save and hand back

Add a row to `STATE.md`, "Evidence", with the harness location and commit. Set the unknown to
`closed` in `brief.md`. Save. Report the verdict, the table and what was not measured.
