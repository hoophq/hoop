# Hoop Rust Agent

The Rust agent proxies RDP over a WebSocket to the gateway. From `agentrs/`,
set `HOOP_KEY` to the agent key and `HOOP_GATEWAY_URL` to the gateway base URL
(`wss://` outside local tests). The agent appends `/api/ws`.

```bash
cargo run --bin agentrs
```

## Test with the example gateway

Use an isolated machine. The example listens on **all interfaces** on ports
8009 and 3389. Point the `fake` entry in [examples/gw.rs](examples/gw.rs)
at a disposable RDP server and use test credentials only.

Run these in separate terminals, in order:

```bash
cargo run --example gw
```

```bash
HOOP_GATEWAY_URL=ws://127.0.0.1:8009 HOOP_KEY=test cargo run --bin agentrs
```

```bash
xfreerdp /u:fake /p:fake /v:localhost:3389
```
