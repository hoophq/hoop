import { Button as MantineButton } from '@mantine/core'
import { BUTTON_SIZES, BUTTON_VARIANTS } from './variants'

// The app's button set: eight variants, two sizes, two shapes. A call site
// names a variant, never a Mantine variant or a color.
//
//   primary       the main action (the default: pass no variant)
//   secondary     a second action, a row action ("Configure")
//   subtle        a quiet action ("Cancel")
//   outline       an action that needs an edge but not a fill
//   outline-gray  the same in neutral: white, a gray edge ("Export")
//   danger        a destructive action ("Delete")
//   danger-light  a softer destructive action ("Remove")
//   warning-light an action that clears a warning ("Connect Google account")
//   field         a filter trigger beside a field (ValueFilter, FilterPopover)
//
// Square is the main shape. `pill` is for an action that must catch the eye:
// the add action in a page header, alone and away from a form, and the same
// action in its empty state. The sidebar license card is the one exception,
// not a precedent for other cards.
export default function Button({ variant = 'primary', size = 'md', pill = false, mod, ...props }) {
  const mapped = BUTTON_VARIANTS[variant]
  if (!mapped) throw new Error(`Button: unknown variant "${variant}". Use one of: ${Object.keys(BUTTON_VARIANTS).join(', ')}.`)
  if (!BUTTON_SIZES.includes(size)) throw new Error(`Button: unknown size "${size}". Use sm, or no size.`)
  if ('color' in props || 'radius' in props) {
    throw new Error('Button: pass a variant, not a color or a radius.')
  }
  return <MantineButton {...props} {...mapped} size={size} mod={[{ pill, 'button-variant': variant }, mod]} />
}
