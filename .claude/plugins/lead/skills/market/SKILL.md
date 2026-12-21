---
name: market
description: Find out if a feature already exists in the market, how each product does it, and how hoop's own product can hold it - what the code already has, what is missing, what the architecture allows and prevents - and write it into the feature's spec with a source on every line. Use when a spec has a market gap, or when asked "does anyone do this", "how do competitors do this", or "can our product support this".
argument-hint: [feature or folder] [the question]
---

# Market, against our product

Input: a spec with a `market` gap, or a question about a feature. Output: the `## Market` and
`## Our product` sections of the spec, an evidence row for each line, and the long notes in
`evidence/market-<topic>.md`.

Read `${CLAUDE_PLUGIN_ROOT}/references/files.md` first, then find the spec. With no spec, say that
`/lead:spec` starts one, and stop.

## 1. Say what you look for

Split the feature into the capabilities a product must have to offer it. "Listener health" is
three: it knows the state of each listener, it shows it, it alerts when one stops. A product can
have one and not the others. One row of the market table is one product and how it does each.

## 2. Find who does it

- The products the user names.
- The products customers name: customer requests in Linear, support conversations, Slack threads,
  meeting transcripts. Use the connectors this session has.
- The products in the same category, and the adjacent ones that solve the same pain another way.

Say which of these you could not read. An empty search and an unread source are different facts.

## 3. Read how each one does it

Use subagents in parallel, one for each product. Each returns the mechanism with its source.

- Read the primary source: the product's reference docs, its changelog, its API, its code when it
  is open. A comparison page or a blog post is marketing.
- Write the mechanism: what the user configures, where it runs, what it stores, what it cannot do.
  Not "real-time fleet visibility", but "the proxy sends a heartbeat every 30 s and the console
  shows green or red".
- Date every source. A doc can describe a version that no longer ships.
- If the docs do not say how it works, write "not documented". Never guess an internal.

## 4. Classify

For each capability: `standard` (most have it: a buyer expects it), `differentiator` (one or two
have it), `absent` (nobody has it). The first line of `## Market` says which it is for the feature
as a whole.

`absent` needs the most care: say where you searched. Nobody doing it can mean a gap in the
market, or a thing nobody wants.

## 5. Read our product

Do this in the main session. Open the code.

| Row | Answer from |
|---|---|
| Have | What exists today that the feature can stand on: the module, the data, the route, the wire message. `file:line`. |
| Missing | What the feature needs and hoop does not have. Say how you know: what you searched for and did not find. |
| Allows | What our architecture makes possible that the market's does not. The sidecar decodes the wire protocol in process, next to the resource: it sees statements, not only connections. |
| Prevents | What our architecture makes hard: a released sidecar refuses a config key it cannot decode; the sidecar forwards the client's own credential; an old agent must still work. |

The repo `CLAUDE.md` says which product gets a feature first (the sidecar) and what only the
gateway does. `sidecar/CLAUDE.md` and `gateway/CLAUDE.md` hold the constraints.

## 6. Write

- Each product is a row of `## Market`. Each row of `## Our product` is filled.
- Each line cites an evidence row: `source` with link and date, or `code` with `file:line`.
- The long version goes to `evidence/market-<topic>.md`: every product read, every quote, what was
  not found. The spec's table stays short.
- Close the gaps this answered, as `closed - E<n>`. Add the gaps it opened.

## 7. Hand back

In 5 lines: does it exist, who does it best and how, what hoop already has, what would set hoop
apart, and the gaps that are still open. Do not propose what to build: `/lead:proto` and the
user's decision do that.
