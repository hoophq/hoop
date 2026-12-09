import { createTheme, Menu, Popover, rem } from '@mantine/core';
import { SpotlightTheme } from '@/components/Spotlight/theme';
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
// Spacing: Radix --space-* scale (4px base increment).
//
// Font sizes: Radix --font-size-* scale (12/14/16/18/20px for xs–xl).

export function cssVariablesResolver(theme) {
  return {
    variables: {
      // Brand navy — dark surface color for login and upsell visuals only
      // (EnterpriseBanner, AuthPageLoader) and the CLJS enterprise banner.
      // Never a selected state: that is indigo. Not tied to the sidebar,
      // which uses the gray scale.
      '--brand-navy': '#1F2D5C',

      // Pure white. theme.white is #FCFCFD — same as --mantine-color-body,
      // so it cannot separate a surface from the page.
      '--hoop-surface-raised': '#ffffff',

      // Surfaces and borders by role: a page names what a gray is for, and its
      // weight is set here once. The gray scale starts at Radix step 3, so a
      // CLJS `--gray-N` is not the theme's `gray-N` (CLJS_PATTERNS.md).
      // A card on the page or in a modal: halfway to gray-0, with a soft border.
      '--hoop-surface-subtle': 'color-mix(in srgb, var(--mantine-color-gray-0) 50%, var(--mantine-color-body))',
      // A row hover, an input row, a control strip, a "preview not available" card.
      '--hoop-surface-muted': 'var(--mantine-color-gray-0)',
      // A chip or a notice that sits on a subtle surface.
      '--hoop-surface-strong': 'var(--mantine-color-gray-1)',
      // A list: a block of rows (components/List) or a Table. Its corners
      // are square (brand) and one border color draws its edge and rows.
      '--hoop-list-radius': '0',
      '--hoop-list-border': 'var(--mantine-color-default-border)',
      // The corners of a surface: a card, a panel, a banner, a note, a code
      // block or a viewer (Paper, Card and the card components).
      // Square (brand). Buttons are pills; fields are square (--hoop-field-radius).
      '--hoop-card-radius': '0',
      // The fill of a card (Paper, Card and the card components): white, so a
      // card stands off the page whatever the page background is.
      '--hoop-card-bg': '#ffffff',
      // The corners of an icon tile (ThemeIcon). Square (brand).
      '--hoop-icon-radius': '0',
      // The corners of a sidebar or header nav item: the hover and active fill.
      // Square (brand), like list rows.
      '--hoop-nav-radius': '0',
      // The corners of a tab (Tabs): the hover fill and the focus ring. Square.
      '--hoop-tab-radius': '0',
      // The corners of a button and an icon button (Button, ActionIcon). Pill.
      '--hoop-button-radius': '9999px',
      // The corners of a badge: a status, a tag or a chip (Badge, Pill). Pill.
      '--hoop-badge-radius': '9999px',
      // The corners of a callout: a note on the page (Alert, Callout). Square
      // (brand), like fields and cards.
      '--hoop-callout-radius': '0',
      // The corners of a field: every input, select and the controls that sit
      // beside one (SourcedInput, the field Button). Square (brand).
      '--hoop-field-radius': '0',
      // The outline of a card, a viewer or a bar.
      '--hoop-border-subtle': 'var(--mantine-color-gray-1)',
      // A line between rows of a list.
      '--hoop-border-divider': 'var(--mantine-color-gray-0)',
      // Tertiary text, a step lighter than dimmed: table headers, an inactive tab,
      // a done step.
      '--hoop-text-faint': 'var(--mantine-color-gray-5)',
      // An accent identifier in a list (a managed attribute).
      '--hoop-text-accent': 'var(--mantine-color-indigo-7)',
      // Feature tints (the sidecar feature accordions).
      '--hoop-tint-pink': 'var(--mantine-color-pink-0)',
      '--hoop-tint-violet': 'var(--mantine-color-violet-0)',
      '--hoop-tint-indigo': 'var(--mantine-color-indigo-0)',
      // The header of an open settings card (the analyzer's risk level cards).
      '--hoop-tint-green': 'var(--mantine-color-green-0)',
      // A border that must stand out: a hovered card, a waiting frame, a form panel.
      '--hoop-border-strong': 'var(--mantine-color-gray-2)',
      // The outline of a selected option card (a radio card).
      '--hoop-border-selected': 'var(--mantine-color-indigo-6)',
      // The hover of a strong surface (the header's gray pill).
      '--hoop-surface-strong-hover': 'var(--mantine-color-gray-2)',
      // A faint alpha overlay that keeps its contrast on any fill: Figma Neutral
      // Alpha 2 (the connection icon tile of the Native connections rows).
      '--hoop-overlay-faint': 'rgba(0, 0, 85, 0.02)',
      // The sidebar's Figma overlays: Neutral Alpha (hover), Black Alpha (active, pressed).
      '--hoop-nav-hover': 'rgba(0, 0, 51, 0.06)',
      '--hoop-nav-active': 'rgba(0, 0, 0, 0.05)',
      '--hoop-nav-pressed': 'rgba(0, 0, 0, 0.08)',
      // On the brand navy (--brand-navy): a faint surface and its text.
      '--hoop-on-navy-surface': 'rgba(255, 255, 255, 0.1)',
      '--hoop-on-navy-text': 'rgba(255, 255, 255, 0.9)',
      '--hoop-on-navy-dimmed': 'rgba(255, 255, 255, 0.7)',
      // The dark terminal surface: CodeSnippet "black" and the session output viewers.
      '--hoop-terminal-bg': 'var(--mantine-color-dark-8)',
      '--hoop-terminal-text': 'var(--mantine-color-gray-2)',
      // The rest of the terminal palette (server logs): frame, rules, dim and
      // bright text, row tints and the level hues.
      '--hoop-terminal-border': 'var(--mantine-color-dark-5)',
      '--hoop-terminal-rule': 'var(--mantine-color-dark-4)',
      '--hoop-terminal-muted': 'var(--mantine-color-dark-2)',
      '--hoop-terminal-soft': 'var(--mantine-color-gray-3)',
      '--hoop-terminal-strong': 'var(--mantine-color-gray-1)',
      '--hoop-terminal-hover': 'rgba(255, 255, 255, 0.05)',
      '--hoop-terminal-quote': 'rgba(255, 255, 255, 0.03)',
      '--hoop-terminal-green': 'var(--mantine-color-green-5)',
      '--hoop-terminal-yellow': 'var(--mantine-color-yellow-6)',
      '--hoop-terminal-red': 'var(--mantine-color-red-5)',
      '--hoop-terminal-violet': 'var(--mantine-color-violet-4)',
      '--hoop-terminal-cyan': 'var(--mantine-color-cyan-4)',

      // Control height scale — the single source of truth for Button,
      // ActionIcon, and every Input-based component. md is the app-wide
      // default (no size prop at call sites); xs/sm/lg are the variants.
      // Consumed by the vars resolvers in components/{Button,ActionIcon,Input}/theme.js
      // and by CSS Modules that must match a control's height (SourcedInput).
      '--hoop-control-height-xs': rem(24),
      '--hoop-control-height-sm': rem(32),
      '--hoop-control-height-md': rem(40),
      '--hoop-control-height-lg': rem(48),
      // The smallest area a finger can hit on a touch screen. A smaller
      // control keeps its size and grows an invisible hit area to this.
      '--hoop-touch-target': rem(44),
      // The width of the ring around a focused field.
      '--hoop-focus-ring': rem(3),

      // Motion: one ease-out, no bounce. Hover in, hover out, press, and a
      // field's focus ring. Only transform, opacity and colors move.
      '--hoop-ease': 'cubic-bezier(0.2, 0.8, 0.2, 1)',
      '--hoop-motion-in': '150ms',
      '--hoop-motion-out': '120ms',
      '--hoop-motion-press': '90ms',
      '--hoop-motion-field': '140ms',
    },
    // Scheme-dependent semantic tokens. Mantine emits its own defaults for
    // these under :root[data-mantine-color-scheme="light"], which outranks a
    // plain :root declaration — so overrides MUST live in this bucket, not in
    // `variables`, to win deterministically.
    //
    // Note: component-scoped variables (--input-bd, --paper-border-color,
    // --tab-hover-color, ...) cannot be overridden here at all — Mantine
    // declares them directly on the component element, which beats any
    // inherited value. Override those via Component.extend() in
    // src/components/[Name]/theme.js (see components/Input/theme.js).
    light: {
      // Radix Slate steps 11/12 are not in the 10-slot gray array — wired here
      // as semantic tokens (see the gray scale comment below).
      '--mantine-color-body': '#fcfcfd', // near-white — page background (gray[0] #f0f0f3 is too tinted for body)
      '--mantine-color-text': '#212529', // slate12 — body text, headings
      '--mantine-color-dimmed': '#60646c', // slate11 — secondary text, icons
      '--mantine-color-default-border': theme.colors.gray[2],
      '--mantine-color-placeholder': '#807f8f', // gray[5] — placeholder text
      // Readable text for the status colors. Mantine paints `c="green"` and the
      // light variant's text (Badge, Alert, Button light) with the filled shade,
      // which fails WCAG AA on white. These match the weight of the CLJS app's
      // Radix soft text (step 11). Yellow has no readable step, so its text is
      // amber's (lead, 2026-11-03, ENG-994).
      '--mantine-color-green-text': 'var(--mantine-color-green-7)',
      '--mantine-color-green-light-color': 'var(--mantine-color-green-7)',
      '--mantine-color-red-text': 'var(--mantine-color-red-7)',
      '--mantine-color-red-light-color': 'var(--mantine-color-red-7)',
      '--mantine-color-blue-text': 'var(--mantine-color-blue-8)',
      '--mantine-color-blue-light-color': 'var(--mantine-color-blue-8)',
      '--mantine-color-amber-text': 'var(--mantine-color-amber-8)',
      '--mantine-color-amber-light-color': 'var(--mantine-color-amber-8)',
      '--mantine-color-yellow-text': 'var(--mantine-color-amber-8)',
      '--mantine-color-yellow-light-color': 'var(--mantine-color-amber-8)',
      '--mantine-color-orange-text': 'var(--mantine-color-orange-9)',
      '--mantine-color-orange-light-color': 'var(--mantine-color-orange-9)',
      '--mantine-color-indigo-text': 'var(--mantine-color-indigo-7)',
    },
    dark: {}
  };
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
  // (dropdowns, menus, tooltips, inline code, skeletons) is born square.
  // Round things say so in their own theme: Button and ActionIcon
  // (--hoop-button-radius), Badge (--hoop-badge-radius), Pill. Avatar, Radio,
  // Switch and Stepper icons are round by Mantine's own default.
  defaultRadius: 0,

  // What floats over the page (Menu, Combobox, Popover) takes `float`, so it
  // stands off the page. Mantine's own steps are too soft for that.
  shadows: {
    float: '0 2px 6px rgba(0, 0, 0, 0.10), 0 16px 40px -8px rgba(0, 0, 0, 0.30)',
  },

  fontFamily: "Inter, -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'Helvetica Neue', system-ui, sans-serif",
  fontFamilyMonospace: "Menlo, Consolas, 'Bitstream Vera Sans Mono', monospace",
  white: "#FCFCFD",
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

    // Slate-tinted neutral ramp (light mode), anchored on the Figma hoop/colors
    // gray tokens (gray/0 #f0f0f3 … gray/9 #4d4d60). The Radix Slate text steps
    // are not in this array — they are wired as semantic tokens in
    // cssVariablesResolver:
    //   --mantine-color-dimmed → slate11 #60646c (secondary text, icons)
    //   --mantine-color-text   → slate12 #1c2024 (body text, headings)
    gray: [
      '#f0f0f3',
      '#e5e5e5',
      '#c8c8cb',
      '#aaaab2',
      '#90909c',
      '#807f8f',
      '#77778a',
      '#666577',
      '#5a5a6c',
      '#4d4d60'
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
    ]
  },
  spacing: {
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

