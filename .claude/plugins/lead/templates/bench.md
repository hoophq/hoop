<!-- lead:bench -->
# Benchmark: <the question>

**Run**: <YYYY-MM-DD>. **Feeds**: <the unknown or the decision it closes>.

## Verdict

<One line: which option, against the threshold below.>

## Decision rule

Written before the first run: <A is chosen if <metric> is <threshold> at <load>. Otherwise B.>

## Results

| Option | <metric> p50 | <metric> p95 | Spread | Runs | Command |
|---|---|---|---|---|---|
| <A> | | | | | `<the command that printed this row>` |

## Setup

- **Harness**: <repository, path and commit>. One command runs it again: `<command>`.
- **Input**: <corpus or dataset, its size and its hash>.
- **Machine**: <CPU, cores, memory, OS. Laptop, CI runner or cloud sandbox.>
- **Versions**: <hoop commit, the versions of each option>.

## Not measured

<Each thing a reader could assume and this run does not show.>

## Threats to validity

<Noise, warm-up, one machine, a corpus that favours one side, a setting tuned for one option only.>
