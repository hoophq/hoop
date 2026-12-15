// A click inside one of these is the control's own, not the row's.
export const INTERACTIVE =
  'a, button, input, select, textarea, label, [role="menuitem"], [role="checkbox"], [role="switch"], [data-list-stop]'

// Whether a click on `target` opens the row. React bubbles clicks out of
// portals (a menu, a modal opened from the row): those are not in the row's
// DOM, so they are not the row's. A click on a control inside the row (a
// button, a link, a switch) is the control's.
export function rowOwnsClick(row, target) {
  if (!target || !row.contains(target)) return false
  const control = typeof target.closest === 'function' ? target.closest(INTERACTIVE) : null
  return !(control && control !== row && row.contains(control))
}
