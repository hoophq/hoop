import { useLayoutEffect, useRef, useState } from 'react';

// The computed value of a CSS property on an element, read after it renders.
// The page shows what the browser draws, not a value retyped from theme.js.
export function useComputed(property) {
  const ref = useRef(null);
  const [value, setValue] = useState('');
  useLayoutEffect(() => {
    if (ref.current) setValue(getComputedStyle(ref.current)[property]);
  }, [property]);
  return [ref, value];
}

// The props an example renders with, as JSX: variant="light" size="sm".
export function formatProps(props) {
  const parts = Object.entries(props)
    .filter(([, value]) => value !== undefined && value !== false)
    .map(([key, value]) => {
      if (value === true) return key;
      if (typeof value === 'string') return `${key}="${value}"`;
      return `${key}={…}`;
    });
  return parts.length ? parts.join(' ') : 'no props';
}

// A computed color as hex, with its alpha as a percent. The browser gives
// rgb()/rgba() for plain colors and color(srgb ...) for color-mix().
export function toHex(color) {
  const rgb = color.match(/^rgba?\((\d+),\s*(\d+),\s*(\d+)(?:,\s*([\d.]+))?\)$/);
  const srgb = color.match(/^color\(srgb ([\d.]+) ([\d.]+) ([\d.]+)(?: \/ ([\d.]+))?\)$/);
  if (!rgb && !srgb) return color;
  const channels = rgb ? rgb.slice(1, 4).map(Number) : srgb.slice(1, 4).map((n) => Math.round(Number(n) * 255));
  const alpha = (rgb ?? srgb)[4];
  const hex = '#' + channels.map((n) => n.toString(16).padStart(2, '0')).join('');
  if (alpha === undefined || Number(alpha) === 1) return hex;
  if (Number(alpha) === 0) return 'transparent';
  return `${hex} at ${Math.round(Number(alpha) * 100)}%`;
}

// A title as an id: "Radius and shadows" -> "radius-and-shadows".
export function slugify(text) {
  return String(text)
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-|-$/g, '');
}

// The WCAG contrast ratio of two computed colors (rgb() or color(srgb ...)).
// Alpha is ignored: pass opaque colors.
export function contrast(a, b) {
  const channels = (color) => {
    const rgb = color.match(/^rgba?\((\d+),\s*(\d+),\s*(\d+)/);
    if (rgb) return rgb.slice(1, 4).map((n) => Number(n) / 255);
    const srgb = color.match(/^color\(srgb ([\d.]+) ([\d.]+) ([\d.]+)/);
    return srgb ? srgb.slice(1, 4).map(Number) : null;
  };
  const luminance = (color) => {
    const c = channels(color);
    if (!c) return null;
    const [r, g, b] = c.map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  const x = luminance(a);
  const y = luminance(b);
  if (x === null || y === null) return null;
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}
