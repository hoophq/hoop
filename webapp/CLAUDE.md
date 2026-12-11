# HOOP WebApp Development Guidelines

> **Status:** This is the **legacy ClojureScript app**, being migrated to React in `../webapp_v2/`. New pages should be built in `webapp_v2/`; touch this codebase only to maintain not-yet-migrated pages. See the root `CLAUDE.md` ("Frontend Migration in Progress") and `webapp_v2/CONTEXT_MIGRATION.md` for the split.

## Commands
- Dev (shadow-cljs on :8280): `cd webapp && npm run dev`
- Tests (headless Chrome, needs Chrome or `CHROME_BIN`): `cd webapp && npm test`
- Build bundle into the gateway: `make build-dev-webapp` (from repo root)
- After a CLJS change, hard-reload the browser tab (Vite proxies the bundle and can't HMR it)

## Code Style Guidelines
- **ClojureScript**: Follow idiomatic ClojureScript style
- **Namespaces**: Organized by feature (connections, webclient, components)
- **Components**: Prefer small, reusable components in `webapp.components.*`
  - Use full Reagent (functional components) instead of `create-class`
  - Follow colocation pattern - keep related code close together (see newer code examples)
- **State Management**: Use re-frame for app state with proper subscriptions/events
  - Avoid dereferencing atoms (`@`) in the first layer - add atoms in the first layer and call them in the second layer
  - Keep code organization clean by maintaining proper atom usage patterns
- **CSS**: Use Tailwind utility classes, see tailwind.config.js
- **Error Handling**: Use re-frame effects for async error handling
- **Naming**: Use kebab-case for functions/variables, PascalCase for React components
- **Imports**: Group by source (external JS libraries first, then ClojureScript)
- **UI Components**: Prefer using existing components from the codebase
- **Modal/Dialog**: Use app's modal system with re-frame events (:modal->open/:modal->close)
- **Accessibility**: Ensure basic W3C accessibility standards
  - Add proper `label` attributes for form inputs
  - Include `alt` text for images
  - Follow W3C best practices for users with visual impairments

## Radix UI Components
- **Import Pattern**: Import Radix components from "@radix-ui/themes" using the `:refer` syntax
- **Usage Pattern**: Use Reagent interop syntax `[:> Component {}]` for Radix components
- **Common Components**:
  - `Box` - For layout containers with spacing (e.g., `:class "space-y-radix-7"`)
  - `Flex` - For flexbox layouts
  - `Grid` - For grid layouts, commonly using span patterns like `span-2`/`span-5`
  - `Table` - Use full table components (`Table.Root`, `Table.Header`, `Table.Body`)
  - `Text/Heading` - For typography with consistent sizing
  - `Badge` - For status indicators
  - `Button` - For actions with consistent styling
  - `Select` - For dropdown selections
- **Styling**: Use Radix's built-in props (`:size`, `:variant`, `:color`) and Tailwind for custom styling
- **Reference Components**: Copy only from a feature that is **still CLJS-owned**. Migrated trees stay on disk for a while after their React replacement ships, so "the file exists" is not evidence it is live — check the routing table in `../webapp_v2/CONTEXT_MIGRATION.md` ("All CLJS Routes") before using anything as a reference. As of this writing `webapp.features.runbooks.*` qualifies; guardrails, jira-templates, access-control, access-request and ai-session-analyzer do not — all five are React now. Only jira-templates still has a full dead tree on disk; the rest were deleted by EVL-147 / EVL-184 / EVL-228, and `webapp.features.ai-session-analyzer.*` is down to a trimmed `events.cljs`/`subs.cljs` plus the three session-analysis cards.

## Accessibility
- **Baseline**: Ship basic accessibility on every UI change—keyboard navigation and screen-reader support are not optional extras.
- **Keyboard**: Interactive controls must be reachable and operable with Tab / Shift+Tab; preserve a sensible focus order; visible focus states; avoid trapping focus except in modals (then follow the modal pattern and restore focus on close).
- **Screen readers**: Use semantic HTML and Radix primitives where they provide roles/labels; associate labels with inputs; use `aria-*` when semantics alone are insufficient.
- **Images and icons**: Meaningful images need descriptive `alt` text; decorative images/icons should use empty `alt=""` (or equivalent `aria-hidden` when appropriate) so assistive tech can skip them. Do not leave `img` without an intentional alt decision.
- **Mindset**: When implementing UI, default to asking whether keyboard and screen-reader users can complete the same tasks; fix gaps in the same change when feasible.

## Common Patterns
- New features should follow existing patterns in similar components
- Use existing UI components when possible before creating new ones
- Follow existing event/subscription patterns for state management
- For forms and tables, refer to the runbooks implementation (verify it is still CLJS-owned first — see "Reference Components" above)

## Module Organization
- **Feature Modules**: Organize features in their own directories with local `events.cljs` and `subs.cljs`
- **Structure Pattern**:
  ```
  src/webapp/
  ├── features/
  │   └── feature_name/
  │       ├── events.cljs     # re-frame events
  │       ├── subs.cljs       # re-frame subscriptions
  │       └── views/          # UI components
  └── module_name/
      ├── events.cljs         # Module-specific events
      ├── subs.cljs           # Module-specific subscriptions
      ├── main.cljs           # Main component
      └── *.cljs              # Other module files
  ```
- **Global vs Local**:
  - `/src/webapp/events/` and `/src/webapp/subs.cljs` are for GLOBAL events/subs only
  - Feature/module-specific events and subs should live within their module directory
- **Namespacing**: Use namespaced keywords (e.g., `:module-name/event-name`)
- **Initial State**: Define in `/src/webapp/db.cljs` under the module key
- **Examples**: See `webapp.features.runbooks.*` and `webapp.audit_logs.*`
  (`webapp.features.access_request.*` and `webapp.features.ai_session_analyzer.*` used to be
  the canonical examples; both moved to React — the first is gone, the second is down to a
  trimmed `events.cljs`/`subs.cljs`)

## Response Guidelines
- Prefer concise and objective responses
- Focus on project architecture and patterns (ClojureScript, Reagent, re-frame, Radix UI)
- Use real code examples from the project whenever possible
- When suggesting changes, consider the impact on existing structure
- Maintain colocation pattern and keep related code organized together
