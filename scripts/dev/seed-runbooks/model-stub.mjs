#!/usr/bin/env node
// An OpenAI-compatible chat completions stub for the AI session analyzer. It
// calls the high risk tool, or the level a `hoop_stub_risk=<level>` line of the
// analyzed script names. No LLM, no key.
//
//   node model-stub.mjs [port]     default 18781; POST <any>/chat/completions
import { createServer } from 'node:http'
import { pathToFileURL } from 'node:url'

const RISKS = ['low', 'medium', 'high']

// The tool names of the gateway's classifier (common/aianalyzer/engine.go),
// and of the sidecar's (sidecar/e2e/review_test.go startHighRiskModel).
const GATEWAY_TOOLS = { low: 'LowRiskAISessionAnalyzer', medium: 'MediumRiskAISessionAnalyzer', high: 'HighRiskAISessionAnalyzer' }
const SIDECAR_TOOLS = { low: 'report_low_risk', medium: 'report_medium_risk', high: 'report_high_risk' }

export function riskOf(text) {
  const m = /hoop_stub_risk\s*=\s*'?(low|medium|high)\b/.exec(text ?? '')
  return m ? m[1] : 'high'
}

const contentText = (content) => (Array.isArray(content)
  ? content.map((p) => p?.text ?? '').join('\n')
  : String(content ?? ''))

export function completion(request) {
  const messages = request.messages ?? []
  const user = [...messages].reverse().find((m) => m.role === 'user')
  const risk = riskOf(contentText(user?.content))
  const offered = new Set((request.tools ?? []).map((t) => t.function?.name))
  const names = offered.has(SIDECAR_TOOLS.high) ? SIDECAR_TOOLS : GATEWAY_TOOLS
  const args = { title: `Stub ${risk} risk`, explanation: `The seed's stub model answers ${risk} risk.` }
  return {
    id: 'chatcmpl-seed-stub',
    object: 'chat.completion',
    created: 1767225600,
    model: request.model ?? 'seed-stub',
    choices: [{
      index: 0,
      finish_reason: 'tool_calls',
      message: {
        role: 'assistant',
        content: null,
        tool_calls: [{ id: 'call_seed_stub', type: 'function', function: { name: names[risk], arguments: JSON.stringify(args) } }],
      },
    }],
    usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 },
  }
}

function serve(port, host) {
  const server = createServer((req, res) => {
    const send = (status, body) => {
      res.writeHead(status, { 'content-type': 'application/json' })
      res.end(JSON.stringify(body))
    }
    if (req.method === 'GET' && req.url === '/healthz') return send(200, { ok: true, risks: RISKS })
    if (req.method !== 'POST' || !req.url.endsWith('/chat/completions')) return send(404, { error: 'not found' })
    let body = ''
    req.on('data', (c) => { body += c })
    req.on('end', () => {
      try {
        const out = completion(JSON.parse(body))
        console.log(`${new Date().toISOString()} ${out.choices[0].message.tool_calls[0].function.name}`)
        send(200, out)
      } catch (err) {
        send(400, { error: { message: err.message } })
      }
    })
  })
  server.listen(port, host, () => console.log(`model-stub: listening on ${host}:${port}`))
}

if (import.meta.url === pathToFileURL(process.argv[1]).href) serve(Number(process.argv[2] || 18781), process.argv[3] || '127.0.0.1')
