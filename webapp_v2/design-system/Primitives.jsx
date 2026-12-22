import { Box, Group, SimpleGrid, Stack, Text, Title, useMantineTheme } from '@mantine/core';
import Badge from '@/components/Badge';
import Code from '@/components/Code';
import DarkScope from '@/components/DarkScope';
import Table from '@/components/Table';
import { theme as ownTheme, DARK_TOKENS, HOOP_TOKENS, LIGHT_TOKENS, TOKEN_GROUPS } from '@/theme';
import GrayScale from './GrayScale';
import { Section, SubSection, Swatch } from './parts';
import { useComputed } from './parts/helpers';
import classes from './design-system.module.css';

// Everything on this page is read from src/theme.js at runtime: `ownTheme` is
// what theme.js sets, `useMantineTheme()` is that merged over Mantine's
// defaults. A value in the second and not in the first is a Mantine default
// the theme does not own, and the page says so.

function Measured({ property, children }) {
  const [ref, value] = useComputed(property);
  return children(ref, value);
}

function MantineDefault() {
  return (
    <Badge size="xs" variant="outline" color="gray">
      Mantine default
    </Badge>
  );
}

function Colors() {
  const theme = useMantineTheme();
  const own = Object.keys(ownTheme.colors);
  const notOwned = Object.keys(theme.colors).filter((name) => !own.includes(name));
  const shade = theme.primaryShade.light ?? theme.primaryShade;

  return (
    <Section
      title="Colors"
      description={'Each palette in theme.colors, steps 0 to 9. A page names a semantic color (color="red", c="dimmed") or a role token, never a step: test/themeColors.test.js fails on a step outside src/components.'}
    >
      <SubSection
        title="Primary"
        description={`primaryColor is ${theme.primaryColor} and primaryShade is ${shade}: the filled button, the link, the focus ring and a selected option. Indigo is the action, never a status.`}
      >
        <SimpleGrid cols={{ base: 5, sm: 10 }} spacing="sm">
          {theme.colors[theme.primaryColor].map((color, i) => (
            <Swatch
              key={i}
              color={color}
              label={i === shade ? `${i} primary` : String(i)}
              sublabel={`${theme.primaryColor}.${i}`}
              marked={i === shade}
            />
          ))}
        </SimpleGrid>
      </SubSection>

      <GrayScale />

      {own
        .filter((name) => name !== theme.primaryColor && name !== 'gray')
        .map((name) => (
          <SubSection key={name} title={name}>
            <SimpleGrid cols={{ base: 5, sm: 10 }} spacing="sm">
              {theme.colors[name].map((color, i) => (
                <Swatch key={i} color={color} label={String(i)} sublabel={`${name}.${i}`} />
              ))}
            </SimpleGrid>
          </SubSection>
        ))}

      {notOwned.length > 0 && (
        <Text size="sm" c="dimmed">
          {`Mantine also ships ${notOwned.join(', ')}. They are not in theme.js: do not use them.`}
        </Text>
      )}
    </Section>
  );
}

// One row of the token table: the sample depends on what the token is.
function TokenSample({ name, group }) {
  const value = `var(${name})`;
  if (group === 'radius') return <Box className={classes.tokenRadius} __vars={{ '--sample-radius': value }} />;
  if (group === 'control') {
    return (
      <Measured property="width">
        {(ref, px) => (
          <Stack gap="xsAlt">
            <Box ref={ref} className={classes.bar} __vars={{ '--sample-size': value }} />
            <Text size="xs" ff="monospace" c="dimmed">
              {px}
            </Text>
          </Stack>
        )}
      </Measured>
    );
  }
  if (group === 'motion') {
    if (name === '--hoop-ease') return <Text size="xs" c="dimmed">curve</Text>;
    return (
      <Box className={classes.motionTrack} __vars={{ '--sample-duration': value }} aria-label="Hover to play">
        <Box className={classes.motionDot} />
      </Box>
    );
  }
  return <Box className={classes.tokenSample} bg={value} />;
}

function TokenRows({ tokens }) {
  const theme = useMantineTheme();
  return Object.entries(tokens).map(([name, token]) => (
    <Box key={name} className={classes.tokenRow}>
      <Stack gap={0}>
        <Text size="sm" ff="monospace" fw={600} className={classes.breakAll}>
          {name}
        </Text>
        <Text size="xs" ff="monospace" c="dimmed" className={classes.breakAll}>
          {typeof token.value === 'function' ? token.value(theme) : token.value}
        </Text>
      </Stack>
      <TokenSample name={name} group={token.group} />
      <Text size="sm" className={classes.tokenNote}>
        {token.note}
      </Text>
    </Box>
  ));
}

function RoleTokens() {
  const all = { ...HOOP_TOKENS, ...LIGHT_TOKENS };
  return (
    <Section
      title="Role tokens"
      description="A page names what a value is for. Each token is set once in HOOP_TOKENS or LIGHT_TOKENS (theme.js). Hover a motion sample to play it."
    >
      {Object.entries(TOKEN_GROUPS).map(([group, label]) => {
        const tokens = Object.fromEntries(Object.entries(all).filter(([, t]) => t.group === group));
        if (!Object.keys(tokens).length) return null;
        return (
          <SubSection key={group} title={label}>
            <Box>
              <TokenRows tokens={tokens} />
            </Box>
          </SubSection>
        );
      })}
      <SubSection title="Dark scope" description="DARK_TOKENS: the values inside a DarkScope (components/DarkScope).">
        <DarkScope dark p="md" bg="var(--hoop-surface-raised)">
          <TokenRows tokens={DARK_TOKENS} />
        </DarkScope>
      </SubSection>
    </Section>
  );
}

const SPACING_COLUMNS = [
  { key: 'name', label: 'Name', width: 'minmax(0, 1fr)' },
  { key: 'size', label: 'Size', width: 'minmax(0, 1fr)' },
  { key: 'variable', label: 'CSS variable', width: 'minmax(0, 2fr)' },
  { key: 'sample', label: 'Sample', width: 'minmax(0, 3fr)' },
];

// A type sample: the prop, the text, and what the browser draws.
const TYPE_COLUMNS = [
  { key: 'prop', label: 'Prop', width: '140px' },
  { key: 'sample', label: 'Sample', width: 'minmax(0, 1fr)' },
  { key: 'measure', label: 'Measure', width: '220px' },
];

function SpacingScale({ keys }) {
  return (
    <Table columns={SPACING_COLUMNS} aria-label="Spacing scale">
      {keys.map((key) => (
        <Measured key={key} property="width">
          {(ref, px) => (
            <Table.Row>
              <Table.Cell column="name">
                <Code>{key}</Code>
              </Table.Cell>
              <Table.Cell column="size">{px}</Table.Cell>
              <Table.Cell column="variable">
                <Code>{`--mantine-spacing-${key}`}</Code>
              </Table.Cell>
              <Table.Cell column="sample">
                <Box ref={ref} className={classes.bar} __vars={{ '--sample-size': `var(--mantine-spacing-${key})` }} />
              </Table.Cell>
            </Table.Row>
          )}
        </Measured>
      ))}
    </Table>
  );
}

function Spacing() {
  const keys = Object.keys(ownTheme.spacing);
  return (
    <Section
      title="Spacing"
      description={'Two scales with names that look alike: gap="sm" is 12px, gap="smAlt" is 8px. Only md (16px) and xl (32px) are the same in both.'}
    >
      <SubSection title="Mantine scale" description="xs to xl. Most gaps and paddings in the app use these.">
        <SpacingScale keys={keys.filter((k) => !k.endsWith('Alt'))} />
      </SubSection>
      <SubSection title="Theme scale" description="The *Alt steps, a 4px base (Radix --space-*).">
        <SpacingScale keys={keys.filter((k) => k.endsWith('Alt'))} />
      </SubSection>
    </Section>
  );
}

function Typography() {
  const theme = useMantineTheme();
  return (
    <Section title="Typography" description="fontFamily, fontSizes with their lineHeights, and headings.">
      <SimpleGrid cols={{ base: 1, sm: 2 }} spacing="lg">
        <Stack gap="xsAlt">
          <Text size="xs" c="dimmed">
            Sans (fontFamily)
          </Text>
          <Text size="xl">The quick brown fox jumps over the lazy dog</Text>
          <Text size="xs" ff="monospace" c="dimmed">
            {theme.fontFamily}
          </Text>
        </Stack>
        <Stack gap="xsAlt">
          <Text size="xs" c="dimmed">
            Mono (fontFamilyMonospace)
          </Text>
          <Text size="xl" ff="monospace">
            SELECT * FROM users;
          </Text>
          <Text size="xs" ff="monospace" c="dimmed">
            {theme.fontFamilyMonospace}
          </Text>
        </Stack>
      </SimpleGrid>

      <SubSection title="Headings" description="Title order={1} is the page title, order={2} a section, order={3} a part of one.">
        <Table columns={TYPE_COLUMNS} header={false} aria-label="Headings">
          {Object.entries(theme.headings.sizes).map(([tag, h], i) => (
            <Table.Row key={tag}>
              <Table.Cell column="prop">
                <Code>{`order={${i + 1}}`}</Code>
              </Table.Cell>
              <Table.Cell column="sample">
                <Title order={i + 1}>Session details</Title>
              </Table.Cell>
              <Table.Cell column="measure">
                <Text size="xs" ff="monospace" c="dimmed">
                  {`${tag} · weight ${h.fontWeight} · line ${h.lineHeight}`}
                </Text>
              </Table.Cell>
            </Table.Row>
          ))}
        </Table>
      </SubSection>

      <SubSection title="Text sizes" description={'Text size="…". md is the body default. c="dimmed" is secondary text.'}>
        <Table columns={TYPE_COLUMNS} header={false} aria-label="Text sizes">
          {Object.keys(theme.fontSizes).map((size) => (
            <Measured key={size} property="fontSize">
              {(ref, px) => (
                <Table.Row>
                  <Table.Cell column="prop">
                    <Code>{`size="${size}"`}</Code>
                  </Table.Cell>
                  <Table.Cell column="sample">
                    <Text ref={ref} size={size}>
                      Grant access to pg-prod
                    </Text>
                    <Text size={size} c="dimmed">
                      Secondary text in the same size
                    </Text>
                  </Table.Cell>
                  <Table.Cell column="measure">
                    <Text size="xs" ff="monospace" c="dimmed">
                      {`${px} · line ${theme.lineHeights[size]}`}
                    </Text>
                  </Table.Cell>
                </Table.Row>
              )}
            </Measured>
          ))}
        </Table>
      </SubSection>
    </Section>
  );
}

function RadiusAndShadows() {
  const theme = useMantineTheme();
  return (
    <Section
      title="Radius and shadows"
      description="defaultRadius is 0: what has no shape rule is square, a Button included. A pill Button, ActionIcon and pagination are round (--hoop-pill-radius); badges and pills too (--hoop-badge-radius). A page never passes radius."
    >
      <SubSection title="Radius steps" description="theme.radius. Kept for Mantine parts; the app's shapes come from the --hoop-*-radius tokens.">
        <Group gap="lg">
          {Object.entries(theme.radius).map(([key, value]) => (
            <Stack key={key} gap="xsAlt" align="center">
              <Box className={classes.radius} __vars={{ '--sample-radius': `var(--mantine-radius-${key})` }} />
              <Text size="xs" ff="monospace" c="dimmed">{`${key} · ${value}`}</Text>
            </Stack>
          ))}
        </Group>
      </SubSection>
      <SubSection title="Shadows" description="float is for what opens over the page (menus, dropdowns, popovers). The theme sets it: a page passes no shadow. Page content has no shadow.">
        <SimpleGrid cols={{ base: 2, sm: 6 }} spacing="lg">
          {Object.keys(theme.shadows).map((key) => (
            <Stack key={key} gap="xsAlt">
              <Box className={classes.shadow} __vars={{ '--sample-shadow': `var(--mantine-shadow-${key})` }} />
              <Group gap="xsAlt">
                <Text size="xs" ff="monospace">
                  {key}
                </Text>
                {!ownTheme.shadows?.[key] && <MantineDefault />}
              </Group>
            </Stack>
          ))}
        </SimpleGrid>
      </SubSection>
    </Section>
  );
}

function Breakpoints() {
  const theme = useMantineTheme();
  return (
    <Section title="Breakpoints" description="For responsive props (cols={{ base: 1, sm: 2 }}) and $mantine-breakpoint-* in CSS Modules.">
      <Group gap="lg">
        {Object.entries(theme.breakpoints).map(([key, value]) => (
          <Group key={key} gap="xsAlt">
            <Code>{key}</Code>
            <Text size="sm">{value}</Text>
          </Group>
        ))}
        {!ownTheme.breakpoints && <MantineDefault />}
      </Group>
    </Section>
  );
}

export default function Primitives() {
  return (
    <Stack gap="xxlAlt">
      <Colors />
      <RoleTokens />
      <Spacing />
      <Typography />
      <RadiusAndShadows />
      <Breakpoints />
    </Stack>
  );
}
