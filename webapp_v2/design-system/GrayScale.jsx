import { Box, Group, SimpleGrid, Stack, Text, useMantineTheme } from '@mantine/core';
import { SubSection, Swatch } from './parts';
import { contrast, useComputed } from './parts/helpers';
import classes from './design-system.module.css';

// The gray ramp, read as two families. The roles are the ones theme.js gives
// each step (its comment above `gray`): keep the two in step.
const FILLS = [
  { step: 0, role: 'Hover' },
  { step: 1, role: 'Stacked fill, row line' },
  { step: 2, role: 'Pressed, light outline' },
  { step: 3, role: 'Strong fill' },
  { step: 4, role: 'Border' },
];
const INK = [
  { step: 5, role: 'Dot, disabled icon' },
  { step: 6, role: 'Quiet icon' },
  { step: 7, role: 'Faint text' },
  { step: 8, role: 'Dimmed text' },
  { step: 9, role: 'Strong secondary' },
];

function Family({ title, description, steps }) {
  const theme = useMantineTheme();
  return (
    <Stack gap="xs">
      <Stack gap={0}>
        <Text size="sm" fw={600}>
          {title}
        </Text>
        <Text size="xs" c="dimmed">
          {description}
        </Text>
      </Stack>
      <SimpleGrid cols={5} spacing="sm">
        {steps.map(({ step, role }) => (
          <Swatch key={step} color={theme.colors.gray[step]} label={`${step} ${role}`} sublabel={`gray.${step}`} />
        ))}
      </SimpleGrid>
    </Stack>
  );
}

// Text in an ink step on the page color, with the contrast the browser draws.
// theme-exception: this page shows the raw gray ramp, so it names numbered
// steps (gray.N, theme.colors.gray[N]) a page would take from role tokens.
function InkSample({ step }) {
  const [ref, color] = useComputed('color');
  const [pageRef, page] = useComputed('backgroundColor');
  const ratio = color && page ? contrast(color, page) : null;
  return (
    <Box ref={pageRef} className={classes.grayInkRow}>
      <Text ref={ref} size="sm" c={`gray.${step}`}>
        {`gray.${step}: Session pg-prod ended`}
      </Text>
      {ratio && (
        <Text size="xs" ff="monospace" c="dimmed">
          {`${ratio.toFixed(2)}:1${ratio >= 4.5 ? ' text' : ''}`}
        </Text>
      )}
    </Box>
  );
}

export default function GrayScale() {
  return (
    <SubSection
      title="gray"
      description="One hue, gray with a little blue. Steps 0 to 4 are fills and lines and stack one on another; 5 to 9 are ink. Body text is --mantine-color-text, off the ramp."
    >
      <Stack gap="lg">
        <Family
          title="Fills and lines, 0 to 4"
          description="Each step is a small move from the one before, so a hover on a selected row still reads as one step more."
          steps={FILLS}
        />
        <Family
          title="Ink, 5 to 9"
          description="7 is the lightest step that reads as text (4.5:1 on the page). 8 is --mantine-color-dimmed."
          steps={INK}
        />

        <Stack gap="xs">
          <Text size="sm" fw={600}>
            Stacking
          </Text>
          <Text size="xs" c="dimmed">
            Each box is one step on the one around it, from the white card to gray.3. A state adds one step: rest, hover, selected,
            selected and hovered.
          </Text>
          <Group gap="lg" align="stretch" wrap="wrap">
            <Box className={classes.grayStack} data-step="card">
              <Box className={classes.grayStack} data-step="0">
                <Box className={classes.grayStack} data-step="1">
                  <Box className={classes.grayStack} data-step="2">
                    <Box className={classes.grayStack} data-step="3">
                      <Text size="xs" ff="monospace">
                        3
                      </Text>
                    </Box>
                  </Box>
                </Box>
              </Box>
            </Box>
            <Stack gap={0} className={classes.grayStates}>
              {[
                ['Rest', 'card'],
                ['Hover', '0'],
                ['Selected', '1'],
                ['Selected and hovered', '2'],
              ].map(([label, step]) => (
                <Box key={label} className={classes.grayState} data-step={step}>
                  <Text size="sm">{label}</Text>
                  <Text size="xs" ff="monospace" c="dimmed">
                    {step === 'card' ? '--hoop-card-bg' : `gray.${step}`}
                  </Text>
                </Box>
              ))}
            </Stack>
          </Group>
        </Stack>

        <Stack gap="xs">
          <Text size="sm" fw={600}>
            Ink on the page
          </Text>
          <Stack gap={0}>
            {[5, 6, 7, 8, 9].map((step) => (
              <InkSample key={step} step={step} />
            ))}
          </Stack>
        </Stack>
      </Stack>
    </SubSection>
  );
}
