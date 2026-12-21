import { Button } from '@mantine/core'
import classes from './Button.module.css'
import { BUTTON_SPACING } from './variants'

// Two heights: md=40px (the default, no size prop at call sites) and sm=32px.
// They come from the global --hoop-control-height-* variables (src/theme.js),
// so a button lines up with an input and an icon button. The wrapper
// (components/Button) refuses every other size.
//
// The shape is not set here: Button.module.css draws square from
// --hoop-button-radius, and a pill from --hoop-pill-radius when the wrapper
// gets `pill` (data-pill).
//
// Padding comes from theme spacing (BUTTON_SPACING), in whole pixels.
const space = (key) => `var(--mantine-spacing-${key})`

// Text on a tint (light, and subtle or outline on hover). Mantine paints it in
// the filled shade, under 4.5:1 there (indigo 4.32, red 4.20). These pass on
// the hover tint: indigo-6 5.04, red-8 5.08.
const TEXT_ON_TINT = { indigo: 'indigo-6', red: 'red-8' }
const TINTED = ['light', 'subtle', 'outline']

export const ButtonTheme = Button.extend({
  classNames: { root: classes.root, section: classes.section },
  defaultProps: { size: 'md' },
  vars: (_theme, props) => {
    const s = BUTTON_SPACING[props.size]
    if (!s) return { root: {} }
    const text = TINTED.includes(props.variant) && TEXT_ON_TINT[props.color ?? 'indigo']
    return {
      root: {
        '--button-height': `var(--hoop-control-height-${props.size})`,
        '--button-padding-x': space(s.padding),
        '--button-padding-x-icon': space(s.iconSide),
        '--button-fz': `var(--mantine-font-size-${props.size})`,
        ...(text && { '--button-color': `var(--mantine-color-${text})` }),
      },
    }
  },
})
