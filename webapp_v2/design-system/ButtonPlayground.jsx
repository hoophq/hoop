import { useLayoutEffect, useRef, useState } from 'react';
import { Box, Group, HoverCard, Stack, Text, UnstyledButton } from '@mantine/core';
import { ArrowRight, Plus } from 'lucide-react';
import Button from '@/components/Button';
import Code from '@/components/Code';
import { BUTTON_SIZES, BUTTON_SPACING, BUTTON_VARIANTS } from '@/components/Button/variants';
import classes from './design-system.module.css';
import { toHex } from './parts/helpers';

// One button on a canvas, drawn from a config the controls change. The props
// the button renders with, the JSX that writes it and the values the browser
// measures all come from the same config, so they cannot drift.

// When to use each variant. The list comes from the wrapper
// (components/Button/variants.js); a variant added there and not described
// here shows with its name only.
const VARIANT_USES = {
  primary: { label: 'Primary', use: 'The main action of a view. One per view.', text: 'Save changes' },
  secondary: { label: 'Secondary', use: 'A second action, a row action.', text: 'Configure' },
  subtle: { label: 'Subtle', use: 'A quiet action, such as Cancel or a back link.', text: 'Cancel' },
  outline: { label: 'Outline', use: 'An action that needs an edge but not a fill.', text: 'Export' },
  'outline-gray': {
    label: 'Outline gray',
    use: 'A neutral action beside indigo ones: white, with a gray edge and label.',
    text: 'Export',
  },
  danger: { label: 'Danger', use: 'A destructive action that cannot be undone.', text: 'Delete' },
  'danger-light': { label: 'Danger light', use: 'A softer destructive action: remove, revoke.', text: 'Remove' },
  'warning-light': { label: 'Warning light', use: 'The action in a warning that clears it: connect, authorize.', text: 'Connect' },
};

// `field` is the filter trigger beside a field, not a look of its own.
const VARIANTS = Object.keys(BUTTON_VARIANTS).filter((v) => v !== 'field');

const SIZE_LABELS = { md: 'Default', sm: 'sm' };

// Square first: it is the main button.
const CONTROLS = [
  {
    key: 'shape',
    label: 'Shape',
    options: [
      { value: 'square', label: 'Square', note: 'Every action, by default. Pass no shape prop.' },
      {
        value: 'pill',
        label: 'Pill',
        note: 'Only the add action in a page header, alone and away from a form, and the same action in its empty state.',
      },
    ],
  },
  {
    key: 'size',
    label: 'Size',
    options: BUTTON_SIZES.map((size) => ({ value: size, label: SIZE_LABELS[size] ?? size })),
  },
  {
    key: 'state',
    label: 'State',
    options: [
      { value: 'rest', label: 'Rest' },
      { value: 'disabled', label: 'Disabled' },
      { value: 'loading', label: 'Loading' },
    ],
  },
  {
    key: 'section',
    label: 'Icon',
    options: [
      { value: 'none', label: 'None' },
      { value: 'left', label: 'Left' },
      { value: 'right', label: 'Right' },
    ],
  },
];

const INITIAL = { variant: 'primary', shape: 'square', size: 'md', state: 'rest', section: 'none' };

// The props the config renders with. Defaults are left out, as at a call site.
function buttonProps({ variant, shape, size, state, section }) {
  return {
    variant: variant === 'primary' ? undefined : variant,
    size: size === 'md' ? undefined : size,
    pill: shape === 'pill' || undefined,
    disabled: state === 'disabled' || undefined,
    loading: state === 'loading' || undefined,
    leftSection: section === 'left' ? <Plus size={16} /> : undefined,
    rightSection: section === 'right' ? <ArrowRight size={16} /> : undefined,
  };
}

// The JSX that writes the config, one prop per line.
function jsxFor(config) {
  const text = VARIANT_USES[config.variant]?.text ?? config.variant;
  const props = Object.entries(buttonProps(config))
    .filter(([, value]) => value !== undefined)
    .map(([key, value]) => {
      if (value === true) return key;
      if (key === 'leftSection') return 'leftSection={<Plus size={16} />}';
      if (key === 'rightSection') return 'rightSection={<ArrowRight size={16} />}';
      return `${key}="${value}"`;
    });
  if (!props.length) return `<Button>${text}</Button>`;
  return `<Button\n${props.map((p) => `  ${p}`).join('\n')}\n>\n  ${text}\n</Button>`;
}

// The props on one line, for the hover preview.
function propsLine(config) {
  const props = Object.entries(buttonProps(config))
    .filter(([, value]) => value !== undefined)
    .map(([key, value]) => (typeof value === 'string' ? `${key}="${value}"` : key));
  return props.length ? props.join(' ') : 'no props';
}

function Specimen({ config, buttonRef }) {
  return (
    <Button {...buttonProps(config)} ref={buttonRef}>
      {VARIANT_USES[config.variant]?.text ?? config.variant}
    </Button>
  );
}

const px = (value) => `${Math.round(parseFloat(value) * 10) / 10}px`;

// What the browser draws, read after render.
function measure(el) {
  if (!el) return null;
  const s = getComputedStyle(el);
  return {
    zones: zones(el, s),
    height: el.offsetHeight,
    paddingX: s.paddingLeft === s.paddingRight ? px(s.paddingLeft) : `${px(s.paddingLeft)} / ${px(s.paddingRight)}`,
    iconSide: s.paddingLeft !== s.paddingRight,
    font: `${s.fontSize} / ${s.fontWeight}`,
    radius: s.borderTopLeftRadius,
    fill: toHex(s.backgroundColor),
    fillRaw: s.backgroundColor,
    text: toHex(s.color),
    textRaw: s.color,
    border: s.borderTopWidth === '0px' ? 'none' : `${s.borderTopWidth} ${toHex(s.borderTopColor)}`,
  };
}

// The spaces inside the button, in CSS px from its edge, inside the border:
// the padding on each side and the gap between an icon and the label. Not
// the space above and below the label: no token sets it, it is what the
// height leaves around the text.
// Read from the layout (offset and client sizes, computed padding and margin),
// not from screen geometry: at a page zoom the browser draws the 1px border as
// a fraction of a pixel, and the screen rects carry that fraction.
function zones(el, s) {
  const inner = el.querySelector('.mantine-Button-inner');
  const label = el.querySelector('.mantine-Button-label');
  if (!inner || !label) return [];
  const sections = [...inner.children].filter((child) => child !== label);
  const left = sections.find((child) => child.dataset.position === 'left');
  const right = sections.find((child) => child.dataset.position === 'right');
  const borderX = (el.offsetWidth - el.clientWidth) / 2;
  const padL = parseFloat(s.paddingLeft);
  const padR = parseFloat(s.paddingRight);
  const out = [
    { key: 'padding-left', x: borderX, w: padL },
    { key: 'padding-right', x: el.offsetWidth - borderX - padR, w: padR },
  ];
  if (left) {
    const gap = parseFloat(getComputedStyle(left).marginInlineEnd);
    out.push({ key: 'gap-left', gap: true, x: borderX + padL + left.offsetWidth, w: gap });
  }
  if (right) {
    const gap = parseFloat(getComputedStyle(right).marginInlineStart);
    out.push({ key: 'gap-right', gap: true, x: el.offsetWidth - borderX - padR - right.offsetWidth - gap, w: gap });
  }
  return out.filter((z) => z.w > 0).map((z) => ({ ...z, value: Math.round(z.w * 10) / 10 }));
}

// The theme value behind each measure.
function sources(config) {
  return {
    height: `--hoop-control-height-${config.size}`,
    paddingX: `--mantine-spacing-${BUTTON_SPACING[config.size]?.padding}`,
    paddingIcon: `--mantine-spacing-${BUTTON_SPACING[config.size]?.iconSide}`,
    gap: '--mantine-spacing-xsAlt (Button.module.css)',
    font: `--mantine-font-size-${config.size}`,
    radius: config.shape === 'pill' ? '--hoop-pill-radius' : '--hoop-button-radius',
    fill: `variant ${BUTTON_VARIANTS[config.variant]?.variant}${BUTTON_VARIANTS[config.variant]?.color ? ' red' : ''}`,
  };
}

// A button in a small grayscale canvas: shape and size, no color. Shown when
// an option is hovered, with the option applied.
function Blueprint({ config }) {
  return (
    <Stack gap="xsAlt">
      <Box className={classes.blueprint}>
        <Box className={classes.blueprintFrame}>
          <Specimen config={config} />
        </Box>
      </Box>
      <Code className={classes.propsLabel}>{propsLine(config)}</Code>
    </Stack>
  );
}

function Preview({ config, position, children }) {
  return (
    <HoverCard openDelay={250} closeDelay={0} position={position} withArrow shadow="md" withinPortal>
      <HoverCard.Target>{children}</HoverCard.Target>
      <HoverCard.Dropdown className={classes.previewDropdown}>
        <Blueprint config={config} />
      </HoverCard.Dropdown>
    </HoverCard>
  );
}

// A radio group's keys: Tab stops on the checked option only, and the arrows
// (Home, End) move to the next option and select it.
function radioKeys(values, current, pick) {
  return (event) => {
    const step = { ArrowDown: 1, ArrowRight: 1, ArrowUp: -1, ArrowLeft: -1 }[event.key];
    const at = values.indexOf(current);
    let next;
    if (step) next = (at + step + values.length) % values.length;
    else if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = values.length - 1;
    else return;
    event.preventDefault();
    pick(values[next]);
    event.currentTarget.closest('[role=radiogroup]').querySelectorAll('[role=radio]')[next]?.focus();
  };
}

function VariantMenu({ config, onChange }) {
  const onKeyDown = radioKeys(VARIANTS, config.variant, (variant) => onChange({ variant }));
  return (
    <Stack gap={0} className={classes.variantMenu} role="radiogroup" aria-label="Variant">
      <Text className={classes.controlLabel}>Variant</Text>
      {VARIANTS.map((variant) => {
        const active = config.variant === variant;
        return (
          <Preview key={variant} config={{ ...config, variant }} position="right">
            <UnstyledButton
              role="radio"
              aria-checked={active}
              tabIndex={active ? 0 : -1}
              data-active={active || undefined}
              className={classes.variantItem}
              onClick={() => onChange({ variant })}
              onKeyDown={onKeyDown}
            >
              <Text size="sm" fw={600}>
                {VARIANT_USES[variant]?.label ?? variant}
              </Text>
              <Text size="xs" ff="monospace" c="dimmed">
                {variant}
              </Text>
            </UnstyledButton>
          </Preview>
        );
      })}
    </Stack>
  );
}

function Control({ control, config, onChange }) {
  const onKeyDown = radioKeys(
    control.options.map((option) => option.value),
    config[control.key],
    (value) => onChange({ [control.key]: value }),
  );
  return (
    <Stack gap="xsAlt">
      <Text className={classes.controlLabel}>{control.label}</Text>
      <Group gap={0} className={classes.optionGroup} role="radiogroup" aria-label={control.label}>
        {control.options.map((option) => {
          const active = config[control.key] === option.value;
          return (
            <Preview key={option.value} config={{ ...config, [control.key]: option.value }} position="top">
              <UnstyledButton
                role="radio"
                aria-checked={active}
                tabIndex={active ? 0 : -1}
                data-active={active || undefined}
                className={classes.option}
                onClick={() => onChange({ [control.key]: option.value })}
                onKeyDown={onKeyDown}
              >
                {option.label}
              </UnstyledButton>
            </Preview>
          );
        })}
      </Group>
    </Stack>
  );
}

function SpecRow({ name, value, source, color }) {
  return (
    <Box className={classes.specRow}>
      <Text className={classes.specKey}>{name}</Text>
      <Stack gap={0} className={classes.specValue}>
        <Group gap="xsAlt" wrap="nowrap">
          {color && <Box className={classes.colorChip} bg={color} />}
          <Text size="xs" ff="monospace">
            {value}
          </Text>
        </Group>
        {source && (
          <Text size="xs" ff="monospace" c="dimmed">
            {source}
          </Text>
        )}
      </Stack>
    </Box>
  );
}

export default function ButtonPlayground() {
  const [config, setConfig] = useState(INITIAL);
  const [measured, setMeasured] = useState(null);
  const ref = useRef(null);
  const update = (patch) => setConfig((c) => ({ ...c, ...patch }));

  // Measure now, and again when a transition ends: the button fades its
  // colors (Button.module.css), so a read at once can catch them halfway.
  useLayoutEffect(() => {
    const el = ref.current;
    const read = () => setMeasured(measure(el));
    read();
    el?.addEventListener('transitionend', read);
    return () => el?.removeEventListener('transitionend', read);
  }, [config]);

  const src = sources(config);
  const shapeNote = CONTROLS[0].options.find((o) => o.value === config.shape)?.note;

  return (
    <Box className={classes.playground}>
      <VariantMenu config={config} onChange={update} />

      <Stack gap={0} className={classes.stage}>
        <Box className={classes.canvas}>
          <Text className={classes.canvasZoom}>100%</Text>
          <Specimen config={config} buttonRef={ref} />
        </Box>
        <Box className={classes.canvas} data-marked>
          <Text className={classes.canvasZoom}>200%, spacing inside the border</Text>
          <Box className={classes.measured}>
            {measured && (
              <>
                {measured.zones.map((z) => (
                  <Box
                    key={z.key}
                    className={classes.zone}
                    data-gap={z.gap || undefined}
                    __vars={{ '--zone-x': `${z.x}px`, '--zone-w': `${z.w}px` }}
                  >
                    <Text className={classes.zoneLabel}>{z.value}</Text>
                  </Box>
                ))}
                <Box className={classes.dimY}>
                  <Text className={classes.dimLabel}>{measured.height}</Text>
                </Box>
              </>
            )}
            <Specimen config={config} />
          </Box>
        </Box>
        <Group gap="lg" align="flex-start" justify="space-between" className={classes.controls}>
          {CONTROLS.map((control) => (
            <Control key={control.key} control={control} config={config} onChange={update} />
          ))}
        </Group>
      </Stack>

      <Stack gap="md" className={classes.spec}>
        <Stack gap="xsAlt">
          <Text className={classes.controlLabel}>Use</Text>
          <Text size="sm">{VARIANT_USES[config.variant]?.use}</Text>
          <Text size="sm" c="dimmed">
            {shapeNote}
          </Text>
        </Stack>
        <Stack gap="xsAlt">
          <Text className={classes.controlLabel}>JSX</Text>
          <Code block display="block" w="auto" className={classes.jsx}>
            {jsxFor(config)}
          </Code>
        </Stack>
        {measured && (
          <Stack gap={0}>
            <Text className={classes.controlLabel}>Measured</Text>
            <SpecRow name="height" value={`${measured.height}px`} source={src.height} />
            <SpecRow
              name="padding-x"
              value={measured.paddingX}
              source={measured.iconSide ? `${src.paddingX}, ${src.paddingIcon} on the icon side` : src.paddingX}
            />
            {measured.zones.some((z) => z.gap) && (
              <SpecRow
                name="gap"
                value={`${measured.zones.find((z) => z.gap).value}px`}
                source={src.gap}
              />
            )}
            <SpecRow name="font" value={measured.font} source={src.font} />
            <SpecRow name="radius" value={measured.radius} source={src.radius} />
            <SpecRow name="fill" value={measured.fill} source={src.fill} color={measured.fillRaw} />
            <SpecRow name="text" value={measured.text} color={measured.textRaw} />
            <SpecRow name="border" value={measured.border} />
          </Stack>
        )}
      </Stack>
    </Box>
  );
}
