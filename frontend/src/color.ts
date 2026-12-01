import { theme } from './theme';

// Accent colours become text, links and button fills on a card.
// readable() lightens (dark theme) or darkens (light theme) any that would fall
// under WCAG AA (4.5:1) there, so a picked colour can never make a name unreadable.
const CARD = [0x23, 0x23, 0x23];
const LIGHT_CARD = [0xff, 0xff, 0xff];

function luminance(rgb: number[]) {
  const [r, g, b] = rgb.map((c) => {
    const s = c / 255;
    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!;
}

export function contrast(a: number[], b: number[] = CARD) {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi! + 0.05) / (lo! + 0.05);
}

export function readable(hex: string): string {
  const m = /^#([0-9a-f]{6})$/i.exec(hex);
  if (!m) return hex;
  const light = theme.value === 'light';
  const card = light ? LIGHT_CARD : CARD;
  let rgb = [0, 2, 4].map((i) => parseInt(m[1]!.slice(i, i + 2), 16));
  for (let i = 0; i < 30 && contrast(rgb, card) < 4.5; i++)
    rgb = rgb.map((c) => Math.round(light ? c * 0.9 : c + (255 - c) * 0.1));
  return '#' + rgb.map((c) => c.toString(16).padStart(2, '0')).join('');
}
