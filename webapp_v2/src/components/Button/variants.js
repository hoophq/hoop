// The button set (components/Button). The design-system page and
// test/buttonUsage.test.js read it too.
export const BUTTON_VARIANTS = {
  primary: { variant: 'filled' },
  secondary: { variant: 'light' },
  subtle: { variant: 'subtle' },
  outline: { variant: 'outline' },
  'outline-gray': { variant: 'outline-gray' },
  danger: { variant: 'filled', color: 'red' },
  'danger-light': { variant: 'light', color: 'red' },
  'warning-light': { variant: 'light', color: 'amber' },
  field: { variant: 'field' },
}

// md (40px) is the default; sm (32px) is for dense places: a table row, a
// card header, a dialog.
export const BUTTON_SIZES = ['md', 'sm']

// The space inside a button, as theme spacing keys (theme.js `spacing`), so
// every value is a whole pixel. `padding` is each side; `iconSide` replaces it
// on the side that holds an icon (Mantine's own rule is padding / 1.5, a
// fraction). The gap between an icon and the label is `xsAlt`
// (Button.module.css). test/buttonUsage.test.js checks they are whole pixels.
export const BUTTON_SPACING = {
  md: { padding: 'mdAlt', iconSide: 'sm' },
  sm: { padding: 'sm', iconSide: 'smAlt' },
}
