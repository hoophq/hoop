// The global CSS of every page that renders with the theme: the app
// (main.jsx) and the design-system pages (design-system/main.jsx).
//
// layers.css MUST come first. A cascade layer takes its position from where the
// name is FIRST seen, and `@mantine/core/styles.layer.css` opens with
// `@layer mantine {`. Imported after it, the `@layer legacy-reset, mantine, app;`
// statement cannot move `mantine` — it only appends the unseen names after it,
// which puts legacy-reset ABOVE mantine and silently inverts the whole point of
// the ordering (a filled Button renders transparent on CLJS routes).
import './layers.css';
import '@mantine/core/styles.layer.css';
import '@mantine/spotlight/styles.layer.css';
import '@mantine/dates/styles.layer.css';
import '@mantine/carousel/styles.layer.css';

// Inter, bundled: theme.js names it first, and nothing else loads it, so
// without this it shows only where Inter is installed. Self-hosted, not a
// font CDN: the gateway runs on customer networks without internet access.
// The browser fetches only the subsets (unicode-range) and the faces (the
// italic for fs="italic") a page uses.
import '@fontsource-variable/inter/wght.css';
import '@fontsource-variable/inter/wght-italic.css';
// JetBrains Mono, bundled the same way: theme.js fontFamilyMonospace names it
// first (code, terminals, table headers).
import '@fontsource-variable/jetbrains-mono/wght.css';
