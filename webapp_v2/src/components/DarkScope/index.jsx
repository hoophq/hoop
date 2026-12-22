import { Box, convertCssVariables, useMantineTheme } from '@mantine/core'
import { useMemo } from 'react'

import { darkScopeVariables } from '@/theme'

import classes from './DarkScope.module.css'

const SELECTOR = '[data-hoop-dark-scope]'

// Mantine's component rules read the nearest data-mantine-color-scheme, so
// the children draw dark while the app stays light.
export default function DarkScope({ dark, className, children, ...props }) {
  const theme = useMantineTheme()
  const css = useMemo(
    () => convertCssVariables({ variables: {}, light: {}, dark: darkScopeVariables(theme) }, SELECTOR),
    [theme],
  )
  return (
    <Box
      data-hoop-dark-scope
      data-mantine-color-scheme={dark ? 'dark' : undefined}
      className={className ? `${classes.root} ${className}` : classes.root}
      {...props}
    >
      <style href="hoop-dark-scope" precedence="default">
        {css}
      </style>
      {children}
    </Box>
  )
}
