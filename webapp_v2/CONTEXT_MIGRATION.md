# Migration Context: ClojureScript → React

This file exists to give Claude immediate context about the migration strategy
so research doesn't need to be repeated every session.

---

## The Big Picture

We have a monorepo. The original frontend (`/webapp`) is a ClojureScript SPA that
cannot be rewritten overnight. The strategy is a **React Shell**: `webapp_v2`
(React/Vite) wraps the old app — providing the global shell (Sidebar, CommandPalette)
while ClojureScript continues to render page content. Pages are migrated one by one
to React until the ClojureScript bundle can be removed entirely.

```
webapp/      → ClojureScript, Reagent, Re-frame, Tailwind, Bidi router (LEGACY)
webapp_v2/   → React 19, Vite, Mantine v8, Zustand, React Router v7, lucide-react (TARGET)
```

---

## How the Shell Works

### At Runtime

```
┌──────────────────────────────────────────────────┐
│  React App (Vite, port 5173)                     │
│  ┌────────────────────────────────────────────┐  │
│  │  Layout (Sidebar + CommandPalette)         │  │
│  │  ┌──────────────────────────────────────┐  │  │
│  │  │  React page  (fully migrated route)   │  │  │
│  │  │  – OR –                               │  │  │
│  │  │  <ClojureApp>  (catch-all  /*  )      │  │  │
│  │  │    └─ mounts /js/app.js bundle        │  │  │
│  │  │       renders content-only (no nav)   │  │  │
│  │  └──────────────────────────────────────┘  │  │
│  └────────────────────────────────────────────┘  │
└──────────────────────────────────────────────────┘
       ↓ Vite dev proxy /js /css /images
shadow-cljs dev server (port 8280) — serves ClojureScript bundle
       ↓ axios /api calls
Gateway backend (port 8009)
```

### Key Integration Contracts

| Mechanism | Description |
|-----------|-------------|
| `window.__hoopReactShellPresent = true` | Set per window by `main.jsx` before the CLJS bundle loads. Signals CLJS to skip its own sidebar/header (guards the double-render). Read via `webapp.shell/react-shell?`. Never a shared `localStorage` key: another tab removed it and caused double navbars |
| `window.hoopSetRoute(path)` | Called by `ClojureApp.jsx` on path change to sync React Router → Pushy (CLJS router) |
| `window.hoopRemount()` | Called on remount to re-render Reagent without refetching user data |
| `localStorage.jwt-token` | Shared auth token. Both apps read/write the same key |
| `hoop:session-executed` (DOM CustomEvent on `window`) | Emitted by the CLJS web terminal on exec success (`editor_plugin.cljs`); the React Config Status widget listens and refreshes instantly |
| `hoop:native-access-open` (DOM CustomEvent on `window`) | Emitted by `native_client_access/events.cljs` when `window.__hoopReactShellPresent` is set, so CLJS entry points (`/resources`, session details, the CLJS palette) open the React Native Connections drawer. Detail: `{connectionName, reopen?}`. Outlives the CLJS native-access code — those pages stay CLJS past B4.0 |
| `hoop:native-access-resume` (DOM CustomEvent on `window`) | Same bridge for the post-review resume. Detail: `{connectionName, sessionId, accessDurationSec}` — the duration travels in the event because it comes from the CLJS session-details payload |

### Routes and gates

One product: the gateway. `src/modes/gateway.jsx` holds the shell a page renders in and the
CLJS leaf `/*`. The per-org `experimental.agents` flag gates
the agent pages. Rule forms come in an agent and a sidecar variant, chosen in `Router.jsx`
with `<ByRuleTraffic>`. See `CLAUDE.md`, "Routing, gates and roles".

### Routing Split (Router.jsx)

`/*` is the CLJS leaf. `/` goes to `/client`; an unknown `/onboarding/*` path goes to `/onboarding`.

| Route | Handler | Status |
|-------|---------|--------|
| `/sidecars`, `/sidecars/connect`, `/sidecars/new`, `/sidecars/:id` | React | Done — control plane fleet on `/api/sidecars` (list, connect/create wizard with the one-time token, details) |
| `/reviews`, `/reviews/:sessionId` | React | Placeholder (control plane page; `NotImplemented`) |
| `/organization/users` | React | Done — with free-form groups |
| `/sessions` | React (`experimental.sessions_react`, on by default; off → CLJS) | Done (DES-261) — source and verdict per row, filters in the URL. No ID search or Workflow filter yet |
| `/runbooks` | React (`experimental.new_runbooks_runner`, off by default; off → CLJS) | Done (ENG-1313) — runner and Parallel Mode (`features/ParallelMode`); opens the React session details |
| `/client` | React (`experimental.new_web_terminal`, off by default; off → CLJS) | Done (ENG-1319) — Web Terminal: editor, schema tree, Parallel Mode; shares `features/RunWorkspace` with the runner; loads lazily |
| `/login` | React | Done |
| `/register`, `/signup` | React | Redirect to `/setup` |
| `/setup` | React | Done (first admin; `/login` once the instance has a user) |
| `/auth/callback`, `/signup/callback` | React | Done |
| `/agents` | React | Done |
| `/agents/new` | React | Done |
| `/settings/infrastructure` | React | Done |
| `/settings/license` | React | Done |
| `/settings/api-keys` | React | Done |
| `/settings/api-keys/new` | React | Done |
| `/settings/api-keys/created` | React | Done |
| `/settings/api-keys/:id/configure` | React | Done |
| `/settings/attributes` | React | Done |
| `/settings/attributes/new` | React | Done |
| `/settings/attributes/edit/:name` | React | Done |
| `/compliance-packs` | React | Done (`/settings/protection-rules` redirects here) |
| `/onboarding` | React | Done (ENG-919). Sends an admin of an org with no connection to the protection rules or the setup, everyone else to `/client` |
| `/onboarding/protection-rules` | React | Done (chrome-less) |
| `/onboarding/setup`, `/onboarding/setup/agent`, `/onboarding/setup/resource`, `/onboarding/resource-providers` | React | Done (ENG-919). The Agent check, the catalog with the demo, the wizard with its steps on the left |
| `/onboarding/aws-connect` | React | Done (ENG-920). The AWS discovery wizard, chrome-less |
| `/integrations/aws-connect`, `/integrations/aws-connect/setup` | React | Done (ENG-920). Jobs page and the wizard |
| `/integrations/authentication` | React | Done (ENG-1316). Self-hosted admins only; the CLJS panel and bidi entry stay for rollback |
| `/settings/audit-logs` | React | Done |
| `/settings/experimental` | React | Done |
| `/features/data-masking` | React | Done |
| `/features/data-masking/new` | React | Done |
| `/features/data-masking/edit/:id` | React | Done |
| `/roles/:connectionName/configure` | React | Done |
| `/resources` | React | Done (ENG-911) |
| `/resources/new?type=<catalog id>` | React per family | ENG-913: metadata-driven types and dev envs; ENG-914: SSH, TCP, Linux VM, HTTP proxy; ENG-915: Claude Code, MCP, MCP Gateway (`REACT_SETUP_SUBTYPES` in `pages/Resources/Setup/catalog.js`). `modes/ByResourceSetup` renders a message for every other type, and a stable page for the MCP OAuth popup return (`?mcp_oauth=`) |
| `/resources/:resourceName/add-role` | React | Done (ENG-917, ENG-1427). A subtype with no form of its own gets the metadata form, or no credentials |
| `/resources/configure/:resourceName` | React | Done (ENG-912) |
| `/resource-catalog` | React | Done (ENG-918) |
| `/rulepacks` | React | Done (gated by `experimental.rulepacks`) |
| `/rulepacks/:id` | React | Done (gated by `experimental.rulepacks`) |
| `/features/event-routing` | React | Done |
| `/features/event-routing/new` | React | Done |
| `/features/event-routing/:id/edit` | React | Done |
| `/features/event-routing/:id` | React | Done |
| `/ai-agents-identities` | React | Done |
| `/ai-agents-identities/new` | React | Done |
| `/ai-agents-identities/created` | React | Done |
| `/ai-agents-identities/:id/configure` | React | Done |
| `/features/runbooks/setup` | React | Done (ENG-1312). `?tab=configurations` opens the Configurations tab (the CLJS runner links to it). A saved Git secret never fills an input |
| `/features/runbooks/rules/new`, `/features/runbooks/rules/edit/:ruleId` | React | Done (ENG-1312) |
| `/jira-templates` | React | Done |
| `/jira-templates/new` | React | Done |
| `/jira-templates/edit/:id` | React | Done |
| `/settings/jira` | React | Done — absorbed into `/jira-templates?tab=configuration` |
| `/integrations/slack` | React | Done — `GatewaySlack` |
| `/slack/user/new/:slackId`, `/slack/organization/new` | React | Done (ENG-1315). The Slack app opens them after it links a user or a workspace |
| `/upgrade-plan` | React | Done (ENG-1315) |
| `/logout`, `/idplogin` | React | Done (ENG-1315). Public routes. `useAuthStore.signOut()` is the CLJS `:auth->logout`; the `:logout-hoop` bidi entry stays: CLJS navigates to it |
| `/integrations/webhooks` | React | Done |
| `/guardrails` | React | Done |
| `/guardrails/new` | React | Done |
| `/guardrails/edit/:id` | React | Done |
| `/features/access-control` | React | Done |
| `/features/access-control/new` | React | Done |
| `/features/access-control/edit` | React | Done — group name comes from `?group=<name>`, the legacy URL shape |
| `/features/access-request` | React | Done |
| `/features/access-request/new` | React | Done |
| `/features/access-request/edit/:ruleName` | React | Done — rule name stays a path segment, the legacy URL shape |
| `/features/ai-session-analyzer` | React | Done — `?tab=configure` opens the provider tab |
| `/features/ai-session-analyzer/rules/new` | React | Done — `?template=<name>&connections=<names-csv>` seeds a rule; note the analyzer journey carries connection **names**, unlike Guardrails, which carries ids |
| `/features/ai-session-analyzer/rules/edit/:ruleName` | React | Done — the rule name is a clean path segment, as in the legacy CLJS route |
| `/plugins/manage/jira` | React (redirect) | Done — legacy URL → `/jira-templates?tab=configuration` |
| `/plugins/manage/slack` | React (redirect) | Done — legacy URL → `/integrations/slack` |
| `/plugins/manage/webhooks` | React (redirect) | Done — legacy URL → `/integrations/webhooks` |
| `/*` (catch-all) | Product leaf (`modes/`) | ClojureApp (CLJS), ongoing — see the Linear project "Retire the ClojureScript webapp" |

---

## Legacy App Summary (`/webapp`)

- **State**: Re-frame (Redux-like, event/subscription model)
- **Router**: Bidi + Pushy (HTML5 history)
- **Styling**: Tailwind CSS
- **HTTP**: Custom `http/api.cljs` wrapper — adds `Authorization: Bearer` header automatically, 401 → logout
- **Build**: `shadow-cljs` → outputs `resources/public/js/app.js`
- **Auth token key**: `localStorage.jwt-token` (must match React app)

### All CLJS Routes (what still lives in the old app)

```
/sessions (with experimental.sessions_react off), /sessions/filtered, /sessions/:id
/workflows/:correlation-id
/provisioning
/features/machine-identities/*   (decision gate vs React /ai-agents-identities)
/client (Web Terminal, with experimental.new_web_terminal off)
/runbooks (runner, with experimental.new_runbooks_runner off)
```

`scripts/dev/check-cljs-routes.py` fails when CLJS names a bidi route that
`routes.cljs` does not define: bidi returns `nil` for it, so the link or
navigation fails silently. CI does not run it: run it after you delete a bidi
entry or a CLJS namespace.

The Resources, Onboarding and AWS Connect panels are deleted. Their bidi entries `:resources`,
`:configure-resource`, `:configure-role`, `:resource-catalog`,
`:integrations-aws-connect`, `:onboarding` and `:onboarding-setup` stay because
CLJS still names them.

`/guardrails/*` lost its CLJS pages in EVL-147; `/features/access-control/*`
and `/features/access-request/*` lost theirs in EVL-184;
`/features/ai-session-analyzer/*` lost its in EVL-228. The families were
cleaned up differently, and the difference matters:

- **Guardrails** keeps its bidi entries (see "Kept bidi entries" below) because
  surviving CLJS still `url-for`/`:navigate`s them. `events/guardrails.cljs`
  also stays, trimmed to the list read path.
- **Access Control / Access Request** removed their bidi entries outright —
  nothing in CLJS navigates to them. Both sets of panel defmethods, both
  sidebar entries and both promotion blocks went too, and
  `features/access_control/` was deleted whole (its `events.cljs` was the only
  registrar *and* only dispatcher of
  `:plugins->get-plugin-by-name-with-callback`).

- **AI Session Analyzer** is the partial removal. Its page files — `main.cljs`
  and `views/{rule_form,rule_list,configuration_view,empty_state}.cljs` — are
  gone, but `events.cljs`, `subs.cljs` and
  `views/{ai_analyzer_card,ai_block_card,session_analysis}.cljs` **stay**: the
  webclient (`webclient/panel.cljs`,
  `webclient/events/primary_connection.cljs`), the runbooks runner
  (`features/runbooks/runner/{main,events}.cljs`), session details
  (`audit/views/session_details.cljs`) and the activation journey all still
  dispatch `:ai-session-analyzer/*` and render those cards. `events.cljs` and
  `subs.cljs` are trimmed to that read path, and the two `app.cljs` requires
  that exist purely for their registration side effects stay with them.
  `features/access_request/` went whole in the same PR — it survived EVL-184
  only for the analyzer rule form's approval-rule picker, which React now
  reads from `services/accessRequests.js`.

Kept bidi entries whose panel was deleted because CLJS code still navigates to
them: `/` (`:home`: the default panel and the CLJS sidebar), `/login`
(`:login-hoop`) and `/logout` (`:logout-hoop`: `:auth->logout` and the 401
handler in `http/request.cljs`), `/guardrails` (`:guardrails`), `/guardrails/new` (`:create-guardrail`),
`/features/ai-session-analyzer` (`:ai-session-analyzer`) and
`/features/ai-session-analyzer/rules/new`
(`:create-ai-session-analyzer-rule`). React renders all four, but
`shared_ui/sidebar/constants.cljs`,
`features/promotion.cljs` and the activation-journey feature cards (via the
`:route-create`/`:route-list` keys in `activation_journey/templates.cljs`)
still `url-for`/`:navigate` them. `events/guardrails.cljs` also stays, trimmed
to `:guardrails->get-all` / `:guardrails->set-all` / the `:guardrails->list`
sub, which resource setup/configure and the activation journey still consume.

### Global Components in CLJS (need React equivalents before removal)

| Component | CLJS file | Migrated? |
|-----------|-----------|-----------|
| Sidebar | `shared_ui/sidebar/main.cljs` | ✅ Yes — `layout/Sidebar.jsx` |
| Command Palette (cmd+k) | `shared_ui/cmdk/command_palette.cljs` | ✅ Yes — `features/CommandPalette/` (Native Client action still bridges to CLJS) |
| Modal system | `components/modal.cljs` | ✅ Pattern replaced — `components/Modal` + colocated `useDisclosure` (no global registry by design) |
| Snackbar / Toast | `components/snackbar.cljs`, `components/toast.cljs` | ✅ Yes — `utils/snackbar.jsx` + `components/Snackbar/Toast.jsx` (sonner, top-right) |
| Confirmation Dialog | `components/dialog.cljs` | 🔶 Partial — `components/ConfirmDialog` exists (ENG-911); older pages still build ad-hoc confirmations |
| Page loader | Re-frame `:page-loader-status` | ✅ Yes — `components/PageLoader` |
| Native client access + draggable card | `connections/native_client_access/`, `components/draggable_card.cljs` | ✅ Yes — `features/NativeConnections/` drawer + `stores/useNativeAccessStore`. The draggable card is replaced by the drawer plus an active-session badge on the header button. CLJS stands down via `react-shell?`; the namespaces are deleted in a follow-up once the drawer has baked |
| org-migration dialog | `features/users/views/org_migration_dialog.cljs` | ✅ Yes — `features/OrgInvitationDialog`, mounted in `GatewayLayout` (ENG-1317). CLJS under the shell no longer renders its copy |
| Sentry / Clarity / Segment `track()` | `events/tracking.cljs`, `events/clarity.cljs`, `events/segment.cljs` | ✅ Yes — `services/sentry.js` and `services/clarity.js`, started by `useUserStore.initMonitoring` (ENG-1317); `track()` in `services/analytics.js`. CLJS under the shell starts no Sentry client |
| Clipboard copy/cut blocking | `events/clipboard.cljs` | ✅ Yes — `hooks/useClipboardBlock`, mounted in `App.jsx` (ENG-1317). CLJS under the shell adds no listeners |

---

## React App Summary (`/webapp_v2`)

One Zustand store per concern in `src/stores/`, one Axios service per API domain
in `src/services/` — **the filesystem is the source of truth**, don't trust any
enumerated list. Non-obvious notes (base API instance, bridge store methods,
pagination variants) live in `COMPONENTS.md` (Stores / Services sections).

Dev servers, ports, and env variables: see `README.md` (Development /
Environment Variables).

---

## Migration Pattern (Reference: `/pages/Agents/`)

The Agents page (`pages/Agents/`) is the reference implementation. Follow
`MIGRATION_CHECKLIST.md` for the full step-by-step — it includes Step 0
(read the CLJS source first) and Steps 7–8 (behavior-parity verification and
doc updates), which any shortened summary tends to skip.

Recurring CLJS features already have shared React building blocks
(FeaturePromotion, ValueFilter, PaginatedMultiSelect, …) — the mapping table
lives in `CLJS_PATTERNS.md` ("Recurring CLJS features → shared React building
blocks"); full props in `COMPONENTS.md`.

---

## What's Done vs Pending

### Done ✅
- React shell architecture (Layout, Sidebar, Header)
- Global application header (EVL-171) — search that opens the command palette, the
  Native Connections button with an active-session badge, and the user menu that moved
  out of the sidebar footer. `AppShell` runs `layout="alt"`; the header renders on React
  routes and on the ClojureApp catch-all alike
- Native Connections drawer (EVL-171) — `features/NativeConnections/`,
  the single surface for native access. Lists every natively-connectable role, runs the
  duration → credentials → countdown → disconnect flow inline, and reads live sessions
  from `GET /connection-credentials` instead of localStorage
- CommandPalette (cmd+k / Spotlight) — fully functional with search and connection actions
- Sidebar — collapsible, persists state, synced with CLJS sidebar hiding via `window.__hoopReactShellPresent`
- Auth pages — Login, Setup, Callback
- Agents page (list + create wizard)
- Configure Role page (`/roles/:connectionName/configure`) — write-only credentials, four tabs (Details, Credentials, Terminal Access, Native Access). Backward-compat Review section deliberately omitted. Carries the CLJS features added after the migration started: `application/ssh-local` (proxy/local Connection Type radio in the SSH renderer, PR #1576), the Google Vertex AI provider for `httpproxy/claude-code` (PR #1560, gated by `experimental.claude_code_vertex`) and IAM federation for `custom/bigquery` (ENG-910).
- Settings pages — Infrastructure, License, API Keys, Attributes, Protection Rules, Audit Logs, Experimental
- Organization Users, Rulepacks (flag-gated), Event Routing, Data Masking, AI Agents Identities, Jira Templates (incl. the Jira integration Configuration tab), Runbooks Setup (rules and Git repositories; the CLJS panels stay until ENG-1320)
- Onboarding (`/onboarding/*`): the entry check, Protection Rules, the Agent check, the catalog with the demo, the resource wizard, the providers and the AWS Connect wizard
- AWS Connect (`/integrations/aws-connect`, `/integrations/aws-connect/setup`)
- Authentication (`/integrations/authentication`): local, OIDC and SAML, the roles and the service API key
- Toast/snackbar parity — `utils/snackbar.jsx` + `Toast.jsx` (same sonner library as CLJS)
- Page loaders (`PageLoader`, `AuthPageLoader`)
- Auth store, User store, UI store, Agent store
- ClojureApp bridge component
- Re-frame dispatch bridge — React can trigger CLJS actions via `window.hoopDispatch` (wrapped in Zustand stores)
- Vite proxy setup for CLJS and backend
- Slack & Webhooks integration pages (`/integrations/slack`, `/integrations/webhooks`) — legacy `/plugins/manage/*` route removed from CLJS

### In Progress / Known Gaps 🔄
- Older pages build ad-hoc confirmations instead of `components/ConfirmDialog`

### Migration order

The remaining work, in order, is the Linear project "Retire the ClojureScript webapp". Schedule migration work
there, not in this file.

---

## Gotchas & Non-Obvious Details

- **Token key is `jwt-token`** not `token`. Both apps must use the same key.
- **CLJS sidebar hidden via `window.__hoopReactShellPresent`**, per window. Do not use `localStorage` for it: it is shared by all tabs.
- **`window.hoopSetRoute`** must be called after every React Router navigation when ClojureApp is mounted — otherwise Pushy stays on the old route and content doesn't update.
- **CLJS runs inside a `<div id="app">`** created by ClojureApp. React renders its own tree elsewhere. They don't share React context.
- **Mantine is the only styling tool** — no Tailwind, no custom CSS files. The old app uses Tailwind; don't bleed it into `webapp_v2`.
- **Sidebar collapse state** is persisted to `localStorage.sidebar` (`"opened"/"closed"`). The CLJS sidebar also used to do this — keep the key the same.
- **Free vs Enterprise license** is checked from `/api/serverinfo` in `useUserStore`. Some nav items are hidden or locked for free tier.
- **`isAdmin` is derived** from user data (`user.role === 'admin'`). Admin-only routes are guarded in Sidebar and ProtectedRoute.
- **`window.hoopRemount()`** must be called on ClojureApp remount (not initial mount) to avoid re-fetching user data when React Router re-renders the component.
- **Radix → Mantine gray mapping**: the gray scale is slate-tinted; `dimmed`/`text` are semantic tokens set in `cssVariablesResolver()` — see `CLAUDE.md` "Text color".
- **CSS Layers**: Mantine loads via `styles.layer.css` + `@layer mantine, app;` so CSS Modules always win the cascade — see `CLAUDE.md` "CSS Layers — do not disable".
- **CLJS stylesheet toggle**: `ClojureApp.jsx` toggles the `<link data-cljs-css>` on mount/unmount so Tailwind/Radix rules never leak into React-only routes — see `CLAUDE.md` "CLJS stylesheet isolation".
