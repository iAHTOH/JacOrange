/**
 * Mirrors the config the three pages used to hand the Tailwind play CDN.
 * Keep `content` pointed at every file that can carry a class name — Tailwind
 * scans raw text, so classes assembled in JS string literals (stats.html builds
 * `boxClass`/`labelClass`/`valueClass` that way) are picked up as long as the
 * literal appears in the file. A class built by concatenation would NOT be.
 */
/**
 * Colours come from CSS variables (`--c-<family>-<shade>`, declared in
 * web/app.src.css) rather than literal hex, because the palette is the one thing
 * the two themes disagree about wholesale: the light theme is the Tailwind
 * palette the pages were written against, the dark theme is EOPDS's warm one
 * (brown-black surfaces, beige text, orange accent). With the default palette
 * baked into the utilities, retheming the dark side meant editing hundreds of
 * `dark:` classes; with variables the whole re-theme is one block in the
 * stylesheet. The `/ <alpha-value>` form keeps `bg-gray-900/50` working.
 */
const palette = (family) => {
  const shades = [50, 100, 200, 300, 400, 500, 600, 700, 800, 900, 950];
  return Object.fromEntries(
    shades.map((shade) => [shade, `rgb(var(--c-${family}-${shade}) / <alpha-value>)`]),
  );
};

// Every colour family the pages name. A class from a family missing here still
// works (it keeps the built-in palette) but would not follow the dark theme —
// add it here and to the variable block in app.src.css.
const themed = {
  gray: palette('gray'),
  // blue/cyan/indigo are the light theme's interactive and gradient colours; in
  // the dark theme they resolve to the orange accent.
  blue: palette('blue'),
  cyan: palette('cyan'),
  indigo: palette('indigo'),
  red: palette('red'),
  green: palette('green'),
  emerald: palette('emerald'),
  amber: palette('amber'),
  yellow: palette('yellow'),
  orange: palette('orange'),
  violet: palette('violet'),
  purple: palette('purple'),
};

module.exports = {
  darkMode: 'class',
  content: ['./server/wwwroot/*.html'],
  theme: {
    extend: {
      fontFamily: { sans: ['Inter', 'system-ui', '-apple-system', 'sans-serif'] },
      colors: themed,
      animation: {
        'fade-in': 'fadeIn 0.3s ease-in-out',
        'slide-up': 'slideUp 0.4s ease-out',
      },
      keyframes: {
        fadeIn: { '0%': { opacity: '0' }, '100%': { opacity: '1' } },
        slideUp: { '0%': { transform: 'translateY(10px)', opacity: '0' }, '100%': { transform: 'translateY(0)', opacity: '1' } },
      },
    },
  },
};
