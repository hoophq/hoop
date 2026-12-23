# Migration Context: ClojureScript → React

React owns navigation and renders pages as they migrate from ClojureScript.
Use [the checklist](MIGRATION_CHECKLIST.md) for each page.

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
| `hoop:native-access-open` (DOM CustomEvent on `window`) | Emitted by `native_client_access/events.cljs` when `window.__hoopReactShellPresent` is set, so CLJS entry points (`/resources`, session details, the CLJS palette) open the React Native Connections drawer. Detail: `{connectionName, reopen?}`. |
| `hoop:native-access-resume` (DOM CustomEvent on `window`) | Same bridge for the post-review resume. Detail: `{connectionName, sessionId, accessDurationSec}` — the duration travels in the event because it comes from the CLJS session-details payload |

### Routes and gates

Sidecar pages are always available. `experimental.agents` gates agent pages.
See [routing, gates and roles](CLAUDE.md#routing-gates-and-roles) for rule forms and access checks.

### Routing Split (Router.jsx)

[Router.jsx](src/Router.jsx) defines React routes and redirects. `/*` falls through to CLJS.
Keep these deep links and compatibility rules when migrating callers:

- `/sessions`, `/sessions/:id`, `/sessions/filtered` and `/workflows/:correlationId` fall back to CLJS when `experimental.sessions_react` is off.
- `/resources/new?type=<catalog id>` uses `REACT_SETUP_SUBTYPES` in `pages/Resources/Setup/catalog.js`. Keep the MCP OAuth return (`?mcp_oauth=`) stable. Add-role falls back to metadata or no credentials.
- `/runbooks` uses the CLJS runner by default. Enable `experimental.new_runbooks_runner` for the React runner and Parallel Mode, which open React session details.
- `/client` uses the CLJS Web Terminal by default. Enable `experimental.new_web_terminal` for the React one; it shares `features/RunWorkspace` with the runner.
- `/features/runbooks/setup?tab=configurations` comes from the CLJS runner. Never prefill a saved Git secret or role credential.
- Access Control edits use `?group=<name>`; Access Request and analyzer edits put the rule name in the path. Analyzer `?tab=configure` opens provider settings; `?template=<name>&connections=<names-csv>` takes names, not Guardrails IDs.
- `/integrations/authentication` is a React page for self-hosted admins. It covers local, OIDC and SAML sign-in, roles and the service API key. Keep the CLJS panel and bidi entry for rollback.
- `/features/machine-identities/*` is React; the edit and roles pages put the identity name in the path. Keep the CLJS panels and bidi entries for rollback.
- Keep legacy plugin redirects, Slack linking callbacks and public `/logout` and `/idplogin` routes.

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
/sessions, /sessions/filtered, /sessions/:id, /workflows/:correlation-id (only with experimental.sessions_react off)
/provisioning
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

Keep the AI Session Analyzer `events.cljs`, `subs.cljs` and
  `views/{ai_analyzer_card,ai_block_card,session_analysis}.cljs` **stay**: the
  webclient (`webclient/panel.cljs`,
  `webclient/events/primary_connection.cljs`), the runbooks runner
  (`features/runbooks/runner/{main,events}.cljs`), session details
  (`audit/views/session_details.cljs`) and the activation journey all still
  dispatch `:ai-session-analyzer/*` and render those cards. `events.cljs` and
  `subs.cljs` are trimmed to that read path, and the two `app.cljs` requires
  that exist purely for their registration side effects stay with them.
Kept bidi entries whose panel was deleted because CLJS code still navigates to
them: `/` (`:home`: the default panel and the CLJS sidebar), `/login`
(`:login-hoop`) and `/logout` (`:logout-hoop`: `:auth->logout` and the 401
handler in `http/request.cljs`), `/guardrails` (`:guardrails`), `/guardrails/new` (`:create-guardrail`),
`/features/ai-session-analyzer` (`:ai-session-analyzer`) and
`/features/ai-session-analyzer/rules/new`
(`:create-ai-session-analyzer-rule`). React renders these routes, but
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
| Confirmation Dialog | `components/dialog.cljs` | 🔶 Partial: `components/ConfirmDialog` exists; older pages still build ad-hoc confirmations |
| Page loader | Re-frame `:page-loader-status` | ✅ Yes — `components/PageLoader` |
| Native client access + draggable card | `connections/native_client_access/`, `components/draggable_card.cljs` | ✅ Yes: `features/NativeConnections/` drawer + `stores/useNativeAccessStore`. The drawer and an active-session badge on the header button replace the draggable card. CLJS stands down via `react-shell?` |
| org-migration dialog | `features/users/views/org_migration_dialog.cljs` | ✅ Yes: `features/OrgInvitationDialog`, mounted in `GatewayLayout`. CLJS under the shell no longer renders its copy |
| Sentry / Clarity / Segment `track()` | `events/tracking.cljs`, `events/clarity.cljs`, `events/segment.cljs` | ✅ Yes: `services/sentry.js` and `services/clarity.js`, started by `useUserStore.initMonitoring`; `track()` in `services/analytics.js`. CLJS under the shell starts no Sentry client |
| Clipboard copy/cut blocking | `events/clipboard.cljs` | ✅ Yes: `hooks/useClipboardBlock`, mounted in `App.jsx`. CLJS under the shell adds no listeners |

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

## Gotchas & Non-Obvious Details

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
