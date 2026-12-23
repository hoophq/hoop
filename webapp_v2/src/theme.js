import { createTheme, defaultCssVariablesResolver, Menu, Popover, rem } from '@mantine/core';
import { SpotlightTheme, SpotlightRootTheme, SpotlightSearchTheme, SpotlightActionsListTheme } from '@/components/Spotlight/theme';
import { AppShellTheme } from '@/components/AppShell/theme';
import { BadgeTheme } from '@/components/Badge/theme';
import { PillTheme } from '@/components/Pill/theme';
import {
  InputTheme,
  InputBaseTheme,
  InputWrapperTheme,
  PasswordInputTheme,
  TextareaTheme,
  MultiSelectTheme,
  TagsInputTheme,
  PillsInputTheme,
  ComboboxTheme,
} from '@/components/Input/theme';
import { PaperTheme } from '@/components/Paper/theme'
import { AlertTheme } from '@/components/Alert/theme'
import { ThemeIconTheme } from '@/components/ThemeIcon/theme'
import { AccordionTheme } from '@/components/Accordion/theme'
import { TabsTheme } from '@/components/Tabs/theme'
import { PaginationTheme } from '@/components/Pagination/theme'
import { SegmentedControlTheme } from '@/components/SegmentedControl/theme'
import { CheckboxTheme, CheckboxIndicatorTheme } from '@/components/Checkbox/theme'
import { ModalTheme } from '@/components/Modal/theme'
import { DividerTheme } from '@/components/Divider/theme'
import { CodeTheme } from '@/components/Code/theme'
import { StepperTheme } from '@/components/Stepper/theme';
import { ButtonTheme } from '@/components/Button/theme';
import { ActionIconTheme } from '@/components/ActionIcon/theme';

// Design tokens mapped from the legacy webapp's Radix UI + Tailwind configuration.
//
// Color mapping: Radix uses a 12-step scale; Mantine uses 10 steps (indices 0–9).
// We map Radix shades 1–10, so index[8] = Radix shade 9 (the solid/saturated main color).
// primaryShade: 8 applies to all semantic palettes.
//
// Radius: Radix Theme uses radius="large" (factor 1.5).
// The resulting values match tailwind.config.js: { 1: 4.5px, 2: 6px, 3: 9px, 4: 12px, 5: 18px }
//
// Spacing: Mantine's xs–xl plus the *Alt scale (Radix --space-*, 4px base); see `spacing`.
//
// Font sizes: Radix --font-size-* scale (12/14/16/18/20px for xs–xl).

// The groups a role token belongs to. The design-system pages
// (design-system/, `npm run design`) show the tokens by group, in this order.
export const TOKEN_GROUPS = {
  brand: 'Brand',
  surface: 'Surfaces',
  border: 'Borders',
  text: 'Text',
  tint: 'Tints',
  overlay: 'Overlays',
  nav: 'Navigation',
  'on-navy': 'On the brand navy',
  terminal: 'Terminal',
  radius: 'Corners',
  control: 'Controls',
  motion: 'Motion',
};

// Role tokens: a page names what a value is for, and its value is set here
// once. `note` says when to use it; the design-system pages show it. Add a
// token here, never in a CSS Module. The theme's gray-N is Radix slate N+3
// for steps 0 to 6 (gray-8 is slate 11), so a CLJS `--gray-N` is the
// theme's gray-(N-3), not its gray-N (CLJS_PATTERNS.md).
export const HOOP_TOKENS = {
  '--brand-navy': {
    group: 'brand',
    value: '#1F2D5C',
    note: 'Dark surface for login and upsell visuals only (EnterpriseBanner, AuthPageLoader, the CLJS enterprise banner). Never a selected state: that is indigo.',
  },

  '--hoop-surface-raised': {
    group: 'surface',
    value: '#ffffff',
    note: 'Pure white: a field, a filter trigger, and a Table, List or standalone SimpleTable. theme.white (#FCFCFD) is the page color, so it cannot separate a surface from the page.',
  },
  '--hoop-surface-subtle': {
    group: 'surface',
    value: 'color-mix(in srgb, var(--mantine-color-gray-0) 50%, var(--mantine-color-body))',
    note: 'A card on the page or in a modal: halfway to gray-0, with a soft border.',
  },
  '--hoop-surface-muted': {
    group: 'surface',
    value: 'var(--mantine-color-gray-0)',
    note: 'A row hover, an input row, a control strip, a "preview not available" card.',
  },
  '--hoop-surface-strong': {
    group: 'surface',
    value: 'var(--mantine-color-gray-1)',
    note: 'A chip or a notice that sits on a subtle surface, or a fill stacked on a muted one (a selected row).',
  },
  '--hoop-list-radius': {
    group: 'radius',
    value: '0',
    note: 'A Table, a SimpleTable or a List (a block of rows). Square (brand).',
  },
  '--hoop-list-border': {
    group: 'border',
    value: 'var(--mantine-color-default-border)',
    note: 'The frame of a Table, a SimpleTable or a List, and the line under a Table header.',
  },
  '--hoop-card-radius': {
    group: 'radius',
    value: '0',
    note: 'A surface: a card, a panel, a banner, a note, a code block or a viewer (Paper, Card). Square (brand).',
  },
  '--hoop-card-bg': {
    group: 'surface',
    value: '#ffffff',
    note: 'The fill of a card (Paper, Card): white, so a card stands off the page whatever the page color is.',
  },
  '--hoop-icon-radius': {
    group: 'radius',
    value: '0',
    note: 'An icon tile (ThemeIcon). Square (brand).',
  },
  '--hoop-nav-radius': {
    group: 'radius',
    value: '0',
    note: 'A sidebar or header nav item: the hover and active fill. Square (brand), like list rows.',
  },
  '--hoop-tab-radius': {
    group: 'radius',
    value: '0',
    note: 'A tab (Tabs): the hover fill and the focus ring. Square.',
  },
  '--hoop-button-radius': {
    group: 'radius',
    value: '0',
    note: 'A button (Button). Square: the main shape of every action.',
  },
  '--hoop-pill-radius': {
    group: 'radius',
    value: '9999px',
    note: 'A Button with `pill` (an action that must catch the eye), an icon button (ActionIcon) and page numbers (Pagination).',
  },
  '--hoop-badge-radius': {
    group: 'radius',
    value: '9999px',
    note: 'A badge: a status, a tag or a chip (Badge, Pill). Pill.',
  },
  '--hoop-callout-radius': {
    group: 'radius',
    value: '0',
    note: 'A callout: a note on the page (Alert, Callout). Square (brand).',
  },
  '--hoop-field-radius': {
    group: 'radius',
    value: '0',
    note: 'A field: every input, select and the controls beside one (SourcedInput, Button variant="field"). Square (brand).',
  },
  '--hoop-border-subtle': {
    group: 'border',
    value: 'var(--mantine-color-gray-2)',
    note: 'The outline of a card, a viewer or a bar.',
  },
  '--hoop-border-divider': {
    group: 'border',
    value: 'var(--mantine-color-gray-1)',
    note: 'A line between rows of a list.',
  },
  '--hoop-text-faint': {
    group: 'text',
    value: 'var(--mantine-color-gray-7)',
    note: 'Tertiary text, a step lighter than dimmed (4.5:1 on the page): table headers, an inactive tab, a done step.',
  },
  '--hoop-text-accent': {
    group: 'text',
    value: 'var(--mantine-color-indigo-7)',
    note: 'An accent identifier in a list (a managed attribute).',
  },
  '--hoop-tint-pink': {
    group: 'tint',
    value: 'var(--mantine-color-pink-0)',
    note: 'A feature tint (the sidecar feature accordions).',
  },
  '--hoop-tint-violet': {
    group: 'tint',
    value: 'var(--mantine-color-violet-0)',
    note: 'A feature tint (the sidecar feature accordions).',
  },
  '--hoop-tint-indigo': {
    group: 'tint',
    value: 'var(--mantine-color-indigo-0)',
    note: 'A feature tint (the sidecar feature accordions).',
  },
  '--hoop-tint-green': {
    group: 'tint',
    value: 'var(--mantine-color-green-0)',
    note: 'The header of an open settings card (the analyzer risk level cards).',
  },
  '--hoop-border-strong': {
    group: 'border',
    value: 'var(--mantine-color-gray-4)',
    note: 'A border that must stand out: a hovered card, a waiting frame, a form panel.',
  },
  '--hoop-border-selected': {
    group: 'border',
    value: 'var(--mantine-color-indigo-6)',
    note: 'The outline of a selected option card (a radio card).',
  },
  '--hoop-surface-strong-hover': {
    group: 'surface',
    value: 'var(--mantine-color-gray-2)',
    note: 'The hover of a strong surface (the header gray pill): one step past it, not a jump.',
  },
  '--hoop-overlay-faint': {
    group: 'overlay',
    value: 'rgba(0, 0, 85, 0.02)',
    note: 'A faint alpha overlay that keeps its contrast on any fill (Figma Neutral Alpha 2): the connection icon tile.',
  },
  '--hoop-nav-hover': {
    group: 'nav',
    value: 'rgba(0, 0, 51, 0.06)',
    note: 'A sidebar item on hover (Figma Neutral Alpha).',
  },
  '--hoop-nav-active': {
    group: 'nav',
    value: 'rgba(0, 0, 0, 0.05)',
    note: 'The active sidebar item (Figma Black Alpha).',
  },
  '--hoop-nav-pressed': {
    group: 'nav',
    value: 'rgba(0, 0, 0, 0.08)',
    note: 'A sidebar item while pressed (Figma Black Alpha).',
  },
  '--hoop-on-navy-surface': {
    group: 'on-navy',
    value: 'rgba(255, 255, 255, 0.1)',
    note: 'A faint surface on the brand navy.',
  },
  '--hoop-on-navy-text': {
    group: 'on-navy',
    value: 'rgba(255, 255, 255, 0.9)',
    note: 'Text on the brand navy.',
  },
  '--hoop-on-navy-dimmed': {
    group: 'on-navy',
    value: 'rgba(255, 255, 255, 0.7)',
    note: 'Secondary text on the brand navy.',
  },
  '--hoop-terminal-bg': {
    group: 'terminal',
    value: 'var(--mantine-color-dark-8)',
    note: 'The dark terminal surface: CodeSnippet "black" and the session output viewers.',
  },
  '--hoop-terminal-text': {
    group: 'terminal',
    value: 'var(--mantine-color-gray-4)',
    note: 'Text on the terminal surface.',
  },
  '--hoop-terminal-border': {
    group: 'terminal',
    value: 'var(--mantine-color-dark-5)',
    note: 'The frame of a terminal viewer (server logs).',
  },
  '--hoop-terminal-rule': {
    group: 'terminal',
    value: 'var(--mantine-color-dark-4)',
    note: 'A rule between terminal rows.',
  },
  '--hoop-terminal-muted': {
    group: 'terminal',
    value: 'var(--mantine-color-dark-2)',
    note: 'Dim terminal text: a timestamp, a prefix.',
  },
  '--hoop-terminal-soft': {
    group: 'terminal',
    value: 'var(--mantine-color-gray-5)',
    note: 'Soft terminal text.',
  },
  '--hoop-terminal-strong': {
    group: 'terminal',
    value: 'var(--mantine-color-gray-2)',
    note: 'Bright terminal text.',
  },
  '--hoop-terminal-hover': {
    group: 'terminal',
    value: 'rgba(255, 255, 255, 0.05)',
    note: 'A terminal row on hover.',
  },
  '--hoop-terminal-quote': {
    group: 'terminal',
    value: 'rgba(255, 255, 255, 0.03)',
    note: 'A quoted block in the terminal.',
  },
  '--hoop-terminal-green': {
    group: 'terminal',
    value: 'var(--mantine-color-green-5)',
    note: 'Log level hue: success.',
  },
  '--hoop-terminal-yellow': {
    group: 'terminal',
    value: 'var(--mantine-color-yellow-6)',
    note: 'Log level hue: warning.',
  },
  '--hoop-terminal-red': {
    group: 'terminal',
    value: 'var(--mantine-color-red-5)',
    note: 'Log level hue: error.',
  },
  '--hoop-terminal-violet': {
    group: 'terminal',
    value: 'var(--mantine-color-violet-4)',
    note: 'Log level hue: debug.',
  },
  '--hoop-terminal-cyan': {
    group: 'terminal',
    value: 'var(--mantine-color-cyan-4)',
    note: 'Log level hue: info.',
  },

  // Control height scale: the single source of truth for Button, ActionIcon
  // and every Input-based component, read by the vars resolvers in
  // components/{Button,ActionIcon,Input}/theme.js.
  '--hoop-control-height-xs': {
    group: 'control',
    value: rem(24),
    note: 'size="xs" on a field or an icon button in dense chrome. Text 12px. Not a Button size.',
  },
  '--hoop-control-height-sm': {
    group: 'control',
    value: rem(32),
    note: 'size="sm": a dense place, such as a table row, a card header or a dialog. Text 14px.',
  },
  '--hoop-control-height-md': {
    group: 'control',
    value: rem(40),
    note: 'The default. Pass no size prop. Text 16px.',
  },
  '--hoop-control-height-lg': {
    group: 'control',
    value: rem(48),
    note: 'size="lg" on a field or an icon button. Text 18px. Not a Button size.',
  },
  '--hoop-touch-target': {
    group: 'control',
    value: rem(44),
    note: 'The smallest area a finger can hit. A smaller control keeps its size and grows an invisible hit area to this.',
  },
  '--hoop-focus-ring': {
    group: 'control',
    value: rem(3),
    note: 'The width of the ring around a focused field.',
  },

  // Motion: one ease-out, no bounce. Only transform, opacity and colors move.
  '--hoop-ease': {
    group: 'motion',
    value: 'cubic-bezier(0.2, 0.8, 0.2, 1)',
    note: 'The one easing curve: ease-out, no bounce.',
  },
  '--hoop-motion-in': {
    group: 'motion',
    value: '150ms',
    note: 'Hover in.',
  },
  '--hoop-motion-out': {
    group: 'motion',
    value: '120ms',
    note: 'Hover out.',
  },
  '--hoop-motion-press': {
    group: 'motion',
    value: '90ms',
    note: 'Press.',
  },
  '--hoop-motion-field': {
    group: 'motion',
    value: '140ms',
    note: 'The focus ring of a field.',
  },
};

// Scheme-dependent semantic tokens. Mantine emits its own defaults for these
// under :root[data-mantine-color-scheme="light"], which outranks a plain :root
// declaration, so they MUST live in the `light` bucket to win. A value can be
// a function of the theme.
//
// Readable status text: Mantine paints `c="green"` and the light variant's
// text (Badge, Alert, Button light) with the filled shade, which fails WCAG AA
// on white. These match the CLJS app's Radix soft text (step 11). Yellow has no
// readable step, so its text is amber's.
const STATUS_TEXT = 'Readable status text: the filled shade fails WCAG AA on white.';
const GRAY_INK =
  'Ink of color="gray" (an icon button, an outline or light badge, a filled control): gray-7, 4.5:1 on white. The primary shade, gray-5, is a dot.';
export const LIGHT_TOKENS = {
  '--mantine-color-body': {
    group: 'surface',
    value: '#fbfcfd',
    note: 'The page background: near-white, on the gray hue (gray-0 is a hover fill, too tinted for a page).',
  },
  '--mantine-color-text': {
    group: 'text',
    value: '#212529',
    note: 'Body text and headings (Radix slate12). Omit c= to get it.',
  },
  '--mantine-color-dimmed': {
    group: 'text',
    value: '#60646c',
    note: 'Secondary text and icons: c="dimmed" (Radix slate11, 5.7:1 on white).',
  },
  '--mantine-color-default-border': {
    group: 'border',
    value: (theme) => theme.colors.gray[4],
    note: 'The default border of Mantine components, a field, a card and a list (gray-4).',
  },
  '--mantine-color-placeholder': {
    group: 'text',
    value: 'var(--mantine-color-gray-7)',
    note: 'Placeholder text in a field (gray-7, 4.5:1 on the page).',
  },
  '--mantine-color-green-text': { group: 'text', value: 'var(--mantine-color-green-7)', note: STATUS_TEXT },
  '--mantine-color-green-light-color': { group: 'text', value: 'var(--mantine-color-green-7)', note: STATUS_TEXT },
  '--mantine-color-red-text': { group: 'text', value: 'var(--mantine-color-red-7)', note: STATUS_TEXT },
  '--mantine-color-red-light-color': { group: 'text', value: 'var(--mantine-color-red-7)', note: STATUS_TEXT },
  '--mantine-color-blue-text': { group: 'text', value: 'var(--mantine-color-blue-8)', note: STATUS_TEXT },
  '--mantine-color-blue-light-color': { group: 'text', value: 'var(--mantine-color-blue-8)', note: STATUS_TEXT },
  '--mantine-color-amber-text': { group: 'text', value: 'var(--mantine-color-amber-8)', note: STATUS_TEXT },
  '--mantine-color-amber-light-color': { group: 'text', value: 'var(--mantine-color-amber-8)', note: STATUS_TEXT },
  '--mantine-color-yellow-text': {
    group: 'text',
    value: 'var(--mantine-color-amber-8)',
    note: 'Readable status text. Yellow has no readable step, so it takes amber.',
  },
  '--mantine-color-yellow-light-color': {
    group: 'text',
    value: 'var(--mantine-color-amber-8)',
    note: 'Readable status text. Yellow has no readable step, so it takes amber.',
  },
  '--mantine-color-orange-text': { group: 'text', value: 'var(--mantine-color-orange-9)', note: STATUS_TEXT },
  '--mantine-color-orange-light-color': { group: 'text', value: 'var(--mantine-color-orange-9)', note: STATUS_TEXT },
  '--mantine-color-indigo-text': { group: 'text', value: 'var(--mantine-color-indigo-7)', note: STATUS_TEXT },
  // Mantine draws an unshaded gray (color="gray") with gray-5, the primary
  // shade: on this ramp a dot, about 2:1 on white. Its ink takes gray-7.
  '--mantine-color-gray-text': { group: 'text', value: 'var(--mantine-color-gray-7)', note: GRAY_INK },
  '--mantine-color-gray-light-color': { group: 'text', value: 'var(--mantine-color-gray-7)', note: GRAY_INK },
  '--mantine-color-gray-outline': { group: 'text', value: 'var(--mantine-color-gray-7)', note: GRAY_INK },
  '--mantine-color-gray-filled': { group: 'text', value: 'var(--mantine-color-gray-7)', note: GRAY_INK },
  '--mantine-color-gray-filled-hover': {
    group: 'text',
    value: 'var(--mantine-color-gray-8)',
    note: 'A filled gray control on hover: one ink step darker than gray-filled.',
  },
  '--hoop-on-tint-indigo': {
    group: 'text',
    value: 'var(--mantine-color-indigo-6)',
    note: 'Indigo text of a light, subtle or outline button: 5.04:1 on the hover tint (the filled shade is 4.32).',
  },
  '--hoop-on-tint-red': {
    group: 'text',
    value: 'var(--mantine-color-red-8)',
    note: 'Red text of a light, subtle or outline button: 5.08:1 on the hover tint (the filled shade is 4.20).',
  },
};

// The dark scheme of a DarkScope (components/DarkScope): the runbooks runner's
// theme toggle, as the CLJS `.dark` runner. The app itself stays light.
export const DARK_TOKENS = {
  '--mantine-color-text': {
    group: 'text',
    value: 'var(--mantine-color-gray-1)',
    note: 'Body text in a dark scope.',
  },
  '--mantine-color-dimmed': {
    group: 'text',
    value: 'var(--mantine-color-dark-1)',
    note: 'Secondary text in a dark scope (6.9:1 on the raised surface; dark-2 fails AA).',
  },
  '--hoop-surface-raised': {
    group: 'surface',
    value: 'var(--mantine-color-dark-6)',
    note: 'A form and a field in a dark scope.',
  },
  '--hoop-surface-subtle': {
    group: 'surface',
    value: 'var(--mantine-color-dark-8)',
    note: 'A side panel in a dark scope.',
  },
  '--hoop-surface-muted': {
    group: 'surface',
    value: 'var(--mantine-color-dark-7)',
    note: 'A toolbar and a row hover in a dark scope.',
  },
  '--hoop-surface-strong': {
    group: 'surface',
    value: 'var(--mantine-color-dark-5)',
    note: 'A filled control in a dark scope.',
  },
  '--hoop-surface-strong-hover': {
    group: 'surface',
    value: 'var(--mantine-color-dark-4)',
    note: 'A filled control on hover in a dark scope.',
  },
  '--hoop-border-subtle': {
    group: 'border',
    value: 'var(--mantine-color-dark-5)',
    note: 'Pane and bar borders in a dark scope.',
  },
  '--hoop-border-divider': {
    group: 'border',
    value: 'var(--mantine-color-dark-6)',
    note: 'A divider between rows in a dark scope.',
  },
  '--hoop-border-strong': {
    group: 'border',
    value: 'var(--mantine-color-dark-4)',
    note: 'A strong border in a dark scope.',
  },
  '--hoop-on-tint-indigo': {
    group: 'text',
    value: 'var(--mantine-color-indigo-2)',
    note: 'Indigo text of a tinted button in a dark scope.',
  },
  '--mantine-color-amber-light-color': {
    group: 'text',
    value: 'var(--mantine-color-amber-4)',
    note: 'Amber text and icons in a dark scope (7:1 on the raised surface); Mantine draws amber-0, near white.',
  },
  '--hoop-on-tint-red': {
    group: 'text',
    value: 'var(--mantine-color-red-2)',
    note: 'Red text of a tinted button in a dark scope.',
  },
};

function tokenValues(tokens, theme) {
  return Object.fromEntries(
    Object.entries(tokens).map(([name, { value }]) => [name, typeof value === 'function' ? value(theme) : value])
  );
}

// Note: component-scoped variables (--input-bd, --paper-border-color,
// --tab-hover-color, ...) cannot be overridden here: Mantine declares them on
// the component element, which beats any inherited value. Override those with
// Component.extend() in src/components/[Name]/theme.js.
export function cssVariablesResolver(theme) {
  return {
    variables: tokenValues(HOOP_TOKENS, theme),
    light: tokenValues(LIGHT_TOKENS, theme),
    dark: tokenValues(DARK_TOKENS, theme),
  };
}

// Mantine declares the scheme on :root only. A DarkScope takes Mantine's dark
// values and re-declares every root variable that reads them, so each resolves
// inside the scope.
export function darkScopeVariables(theme) {
  const base = defaultCssVariablesResolver(theme);
  const own = cssVariablesResolver(theme);
  const readsVariables = (vars) => Object.fromEntries(Object.entries(vars).filter(([, v]) => String(v).includes('var(')));
  return { ...readsVariables(base.variables), ...readsVariables(own.variables), ...base.dark, ...own.dark };
}

export const theme = createTheme({
  // Mantine defaults this to false, which means a reader who set "reduce
  // motion" in their OS still gets every transition. Turned on when the
  // combobox dropdown gained one (components/Input/theme.js): the setting is
  // the reader's answer to exactly that, and honouring it is not optional
  // once the app animates anything.
  respectReducedMotion: true,
  primaryColor: 'indigo',
  primaryShade: 5, // → Radix shade 9, the solid/saturated action color
  // Square by default (brand): a component with no shape rule of its own
  // (dropdowns, menus, tooltips, inline code, skeletons) is born square, and
  // so is Button. Round things say so in their own theme: a `pill` Button,
  // ActionIcon and Pagination (--hoop-pill-radius), Badge (--hoop-badge-radius), Pill. Avatar, Radio,
  // Switch and Stepper icons are round by Mantine's own default.
  defaultRadius: 0,

  // What floats over the page (Menu, Combobox, Popover) takes `float`, so it
  // stands off the page. Mantine's own steps are too soft for that.
  // xs–xl are Mantine's own steps, kept here so the theme is complete. Page
  // content has no shadow.
  shadows: {
    xs: `0 ${rem(1)} ${rem(3)} rgba(0, 0, 0, 0.05), 0 ${rem(1)} ${rem(2)} rgba(0, 0, 0, 0.1)`,
    sm: `0 ${rem(1)} ${rem(3)} rgba(0, 0, 0, 0.05), rgba(0, 0, 0, 0.05) 0 ${rem(10)} ${rem(15)} ${rem(-5)}, rgba(0, 0, 0, 0.04) 0 ${rem(7)} ${rem(7)} ${rem(-5)}`,
    md: `0 ${rem(1)} ${rem(3)} rgba(0, 0, 0, 0.05), rgba(0, 0, 0, 0.05) 0 ${rem(20)} ${rem(25)} ${rem(-5)}, rgba(0, 0, 0, 0.04) 0 ${rem(10)} ${rem(10)} ${rem(-5)}`,
    lg: `0 ${rem(1)} ${rem(3)} rgba(0, 0, 0, 0.05), rgba(0, 0, 0, 0.05) 0 ${rem(28)} ${rem(23)} ${rem(-7)}, rgba(0, 0, 0, 0.04) 0 ${rem(12)} ${rem(12)} ${rem(-7)}`,
    xl: `0 ${rem(1)} ${rem(3)} rgba(0, 0, 0, 0.05), rgba(0, 0, 0, 0.05) 0 ${rem(36)} ${rem(28)} ${rem(-7)}, rgba(0, 0, 0, 0.04) 0 ${rem(17)} ${rem(17)} ${rem(-7)}`,
    float: '0 2px 6px rgba(0, 0, 0, 0.10), 0 16px 40px -8px rgba(0, 0, 0, 0.30)',
  },

  // Mantine's own breakpoints. postcss.config.js repeats them as
  // $mantine-breakpoint-* for CSS Modules: change both together.
  breakpoints: {
    xs: '36em',
    sm: '48em',
    md: '62em',
    lg: '75em',
    xl: '88em',
  },

  fontFamily: "'Inter Variable', Inter, -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'Helvetica Neue', system-ui, sans-serif",
  // JetBrains Mono, bundled in themeStyles.js; the rest is the fallback while
  // it loads.
  fontFamilyMonospace: "'JetBrains Mono Variable', 'JetBrains Mono', Menlo, Consolas, monospace",
  white: "#FBFCFD",
  black: "#212529",

  colors: {
    // Radix Indigo — primary action color
    indigo: [
      '#eaf1ff',
      '#d5defd',
      '#a9bbf3',
      '#7b95e9',
      '#5475e1',
      '#3e63dd',
      '#2c56db',
      '#1d47c3',
      '#153fb0',
      '#02359c'
    ],

    // Slate-tinted neutral ramp (light mode): one hue (OKLCH 258, the hue of
    // the dimmed text), chroma 0.003 to 0.013, so every step reads gray with
    // a little blue. Two families:
    //   0-4 fills and lines. Lightness falls 0.02 to 0.04 a step, so a fill
    //       can stack on the one before it: 0 hover, 1 a stacked fill or the
    //       line between rows, 2 a pressed fill or a light outline, 3 a strong
    //       fill, 4 the border of a field, a button, a card and a list.
    //   5-9 ink. 5 a dot or a disabled icon, 6 a quiet icon, 7 faint text and
    //       placeholders (4.5:1 on the page), 8 = --mantine-color-dimmed,
    //       9 strong secondary text.
    // The steps follow the roles Mantine's own components give gray 0-6
    // (default hover 0, menu hover 1, divider 3, checkbox border 4), so a
    // Mantine default looks the way Mantine meant it. Body text is
    // --mantine-color-text (#212529), off this ramp.
    gray: [
      '#f2f4f6',
      '#ebedf0',
      '#e4e6ea',
      '#dadde1',
      '#cdd1d6',
      '#afb3b9',
      '#8f949c',
      '#6f747b',
      '#60646c',
      '#4d5158'
    ],

    // Radix Green — success / positive feedback
    green: [
      "#e9fbf0",
      "#d1f1dd",
      "#b9e6cb",
      "#8bcea5",
      "#5cb67f",
      "#1f9d57",   // shade 5 — primary in light
      "#1a8c4e",
      "#157c45",
      "#116c3c",
      "#0d5c33"
    ],

    // Radix Amber — warning / caution
    amber: [
      "#fff8e1",
      "#fcefc5",
      "#f8e6a8",
      "#efd180",
      "#e7bb53",
      "#e0a400",
      "#c59100",
      "#ab7e00",
      "#926c00",
      "#7a5a00"
    ],

    // Radix Red — error / destructive actions
    red: [
      "#ffe9ea",
      "#fdbdbe",
      "#faa0a1",
      "#f86b6d",
      "#f64141",
      "#f52825",
      "#f61a17",
      "#db0f0d",
      "#c40609",
      "#ab0004"
    ],

    // Radix Sky — informational / neutral highlight
    sky: [
      "#e5faff",
      "#d5eff9",
      "#a9daed",
      "#82c8e3",
      "#5fb7da",
      "#48acd5",
      "#39a7d3",
      "#2792bc",
      "#1582a9",
      "#007196"
    ],
    // Radix Pink and Violet. Defined only so the sidecar feature chips stop
    // falling through to stock Mantine: the Figma gives the AI Analyzer and
    // Data Masking chips these hues, and an undefined palette silently
    // resolves outside the theme.
    pink: [
      "#fdf0f7",
      "#fbe4ef",
      "#f6cee4",
      "#f0b7d7",
      "#e79ec8",
      "#d6409f",
      "#c7308f",
      "#b02481",
      "#991a72",
      "#651249"
    ],
    violet: [
      "#f5f2ff",
      "#ede9fe",
      "#ddd6fc",
      "#c9bcf9",
      "#b29df5",
      "#8e4ec6",
      "#7f3fb8",
      "#6f31a6",
      "#5f2793",
      "#402060"
    ],

    // Mantine's default palettes, with Mantine's values. The app uses them
    // (color="yellow", color="blue", the terminal's dark surface and cyan hue,
    // the orange status text), so they are kept here to make the theme
    // complete. Change a value here, never at a call site.
    blue: [
      "#e7f5ff",
      "#d0ebff",
      "#a5d8ff",
      "#74c0fc",
      "#4dabf7",
      "#339af0",
      "#228be6",
      "#1c7ed6",
      "#1971c2",
      "#1864ab"
    ],
    yellow: [
      "#fff9db",
      "#fff3bf",
      "#ffec99",
      "#ffe066",
      "#ffd43b",
      "#fcc419",
      "#fab005",
      "#f59f00",
      "#f08c00",
      "#e67700"
    ],
    orange: [
      "#fff4e6",
      "#ffe8cc",
      "#ffd8a8",
      "#ffc078",
      "#ffa94d",
      "#ff922b",
      "#fd7e14",
      "#f76707",
      "#e8590c",
      "#d9480f"
    ],
    cyan: [
      "#e3fafc",
      "#c5f6fa",
      "#99e9f2",
      "#66d9e8",
      "#3bc9db",
      "#22b8cf",
      "#15aabf",
      "#1098ad",
      "#0c8599",
      "#0b7285"
    ],
    dark: [
      "#C9C9C9",
      "#b8b8b8",
      "#828282",
      "#696969",
      "#424242",
      "#3b3b3b",
      "#2e2e2e",
      "#242424",
      "#1f1f1f",
      "#141414"
    ]
  },
  // Two scales, with names that look alike and sizes that do not.
  // xs–xl are Mantine's own steps (gap="md" is 16px, gap="xs" is 10px), kept
  // here so the theme holds every value the app uses. The *Alt steps are the
  // theme's 4px-based scale (Radix --space-*).
  spacing: {
    xs: rem(10),
    sm: rem(12),
    md: rem(16),
    lg: rem(20),
    xl: rem(32),
    xsAlt: rem(4),
    smAlt: rem(8),
    mdAlt: rem(16),
    lgAlt: rem(24),
    xlAlt: rem(32),
    xxlAlt: rem(48),
    xxxlAlt: rem(64)
  },

  // Radix radius="large" (radius-factor: 1.5 × base values).
  // Exact values from tailwind.config.js borderRadius: { 1–5 }
  radius: {
    xs: '4.5px',
    sm: '6px',
    md: '9px',
    lg: '12px',
    xl: '18px'
  },

  // Radix --font-size-* scale
  fontSizes: {
    xs: rem(12), // --font-size-1
    sm: rem(14), // --font-size-2
    md: rem(16), // --font-size-3 (body default)
    lg: rem(18), // --font-size-4
    xl: rem(20) // --font-size-5
  },

  lineHeights: {
    xs: '1.4',
    sm: '1.45',
    md: '1.5',
    lg: '1.55',
    xl: '1.6'
  },

  // h1=--font-size-8 (36px) … h6=--font-size-2 (14px) — mirrors Radix size="8" used in CLJS page titles
  headings: {
    sizes: {
      h1: { fontSize: rem(36), fontWeight: '700', lineHeight: '1.3' },
      h2: { fontSize: rem(24), fontWeight: '700', lineHeight: '1.35' },
      h3: { fontSize: rem(20), fontWeight: '600', lineHeight: '1.4' },
      h4: { fontSize: rem(18), fontWeight: '600', lineHeight: '1.45' },
      h5: { fontSize: rem(16), fontWeight: '500', lineHeight: '1.5' },
      h6: { fontSize: rem(14), fontWeight: '500', lineHeight: '1.5' }
    }
  },

  components: {
    Spotlight: SpotlightTheme,
    SpotlightRoot: SpotlightRootTheme,
    SpotlightSearch: SpotlightSearchTheme,
    SpotlightActionsList: SpotlightActionsListTheme,
    // A menu floats over the page, like a combobox dropdown
    // (components/Input/theme.js): it keeps the same shadow.
    Menu: Menu.extend({ defaultProps: { shadow: 'float' } }),
    // The filter dropdowns (ValueFilter, FilterPopover, the date picker) are
    // Popovers. Without a shadow they read as part of the page.
    Popover: Popover.extend({
      defaultProps: { shadow: 'float', transitionProps: { transition: 'fade', duration: 120 } },
    }),
    AppShell: AppShellTheme,
    Badge: BadgeTheme,
    Pill: PillTheme,
    Input: InputTheme,
    // Input-family components with local `size: 'sm'` defaults that would
    // otherwise beat the Input theme default — see components/Input/theme.js.
    InputBase: InputBaseTheme,
    InputWrapper: InputWrapperTheme,
    PasswordInput: PasswordInputTheme,
    Textarea: TextareaTheme,
    MultiSelect: MultiSelectTheme,
    TagsInput: TagsInputTheme,
    PillsInput: PillsInputTheme,
    // The dropdown panel those fields open. Mantine ships it without a
    // shadow; see components/Input/theme.js.
    Combobox: ComboboxTheme,
    // PickerInputBase (under @mantine/dates DatePickerInput) is not exported,
    // so a plain theme entry stands in for Component.extend().
    PickerInputBase: { defaultProps: { size: 'md' } },
    Paper: PaperTheme,
    Alert: AlertTheme,
    ThemeIcon: ThemeIconTheme,
    Accordion: AccordionTheme,
    Tabs: TabsTheme,
    Pagination: PaginationTheme,
    SegmentedControl: SegmentedControlTheme,
    Checkbox: CheckboxTheme,
    CheckboxIndicator: CheckboxIndicatorTheme,
    Modal: ModalTheme,
    Divider: DividerTheme,
    Code: CodeTheme,
    Stepper: StepperTheme,
    Button: ButtonTheme,
    ActionIcon: ActionIconTheme,
  }
});

