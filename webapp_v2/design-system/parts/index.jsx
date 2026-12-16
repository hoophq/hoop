import { createContext, useContext } from 'react';
import { Box, Stack, Text, Title } from '@mantine/core';
import Code from '@/components/Code';
import classes from '../design-system.module.css';
import { formatProps, slugify, toHex, useComputed } from './helpers';

// The id of the Section around a SubSection, so two "States" subsections in
// different sections get different ids.
const SectionId = createContext('');

// A titled block of the page. `data-toc` puts it in the page nav (PageNav).
export function Section({ title, description, children }) {
  const id = slugify(title);
  return (
    <SectionId.Provider value={id}>
      <Stack gap="md" component="section" id={id} data-toc="1" data-toc-title={title} className={classes.anchor}>
        <Stack gap="xsAlt">
          <Title order={2}>{title}</Title>
          {description && (
            <Text size="sm" c="dimmed">
              {description}
            </Text>
          )}
        </Stack>
        {children}
      </Stack>
    </SectionId.Provider>
  );
}

export function SubSection({ title, description, children }) {
  const id = `${useContext(SectionId)}-${slugify(title)}`;
  return (
    <Stack gap="sm" id={id} data-toc="2" data-toc-title={title} className={classes.anchor}>
      <Stack gap={0}>
        <Title order={3}>{title}</Title>
        {description && (
          <Text size="sm" c="dimmed">
            {description}
          </Text>
        )}
      </Stack>
      {children}
    </Stack>
  );
}

// A color sample. `color` is any CSS color, a theme color or a var().
export function Swatch({ color, label, sublabel, marked }) {
  const [ref, computed] = useComputed('backgroundColor');
  return (
    <Stack gap="xsAlt" className={classes.swatchCell}>
      <Box ref={ref} bg={color} className={classes.swatch} data-marked={marked || undefined} />
      {label && (
        <Text size="xs" fw={600}>
          {label}
        </Text>
      )}
      <Text size="xs" ff="monospace" c="dimmed">
        {toHex(computed)}
      </Text>
      {sublabel && (
        <Text size="xs" ff="monospace" c="dimmed" className={classes.breakAll}>
          {sublabel}
        </Text>
      )}
    </Stack>
  );
}

export function PropsLabel({ props }) {
  return (
    <Code className={classes.propsLabel}>{formatProps(props)}</Code>
  );
}

// An example with the props that drew it under it.
export function Example({ props, children }) {
  return (
    <Stack gap="xsAlt" align="flex-start">
      {children}
      <PropsLabel props={props} />
    </Stack>
  );
}
