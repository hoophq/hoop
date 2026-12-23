import { Spotlight, SpotlightActionsList, SpotlightRoot, SpotlightSearch } from '@mantine/spotlight'
import classes from './Spotlight.module.css'

export const SpotlightTheme = Spotlight.extend({
  classNames: {
    content: classes.content,
    search: classes.search,
    actionsGroup: classes.actionsGroup,
    actionLabel: classes.actionLabel,
    actionSection: classes.actionSection,
    actionsList: classes.actionsList,
    action: classes.action,
  },
})

// The size and place of the CLJS command dialog: 672px wide, 20% from the top, 384px high.
export const SpotlightRootTheme = SpotlightRoot.extend({
  defaultProps: {
    size: 672,
    yOffset: '20vh',
    maxHeight: 384,
    scrollable: true,
    overlayProps: { backgroundOpacity: 0.1, blur: 4 },
  },
})

export const SpotlightSearchTheme = SpotlightSearch.extend({
  defaultProps: { size: 'md' },
})

export const SpotlightActionsListTheme = SpotlightActionsList.extend({
  defaultProps: { type: 'auto', offsetScrollbars: 'present' },
})
