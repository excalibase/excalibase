/** @type {import('tailwindcss').Config} */
export default {
  darkMode: 'class',
  content: [
    "./index.html",
    "./src/**/*.{js,ts,jsx,tsx}",
  ],
  theme: {
    extend: {
      keyframes: {
        'slide-in-right': {
          '0%': { transform: 'translateX(100%)' },
          '100%': { transform: 'translateX(0)' },
        },
      },
      animation: {
        'slide-in-right': 'slide-in-right 0.2s ease-out',
      },
      // Text and icons only: each shade has one value per look. Backgrounds and borders keep the palette's own.
      textColor: {
        red: { 300: 'var(--on-red-300)', 400: 'var(--on-red-400)', 500: 'var(--on-red-500)' },
        amber: { 200: 'var(--on-amber-200)', 300: 'var(--on-amber-300)', 400: 'var(--on-amber-400)', 500: 'var(--on-amber-500)' },
        yellow: { 400: 'var(--on-yellow-400)' },
        orange: { 400: 'var(--on-orange-400)' },
        green: { 400: 'var(--on-green-400)', 500: 'var(--on-green-500)' },
        emerald: { 400: 'var(--on-emerald-400)' },
        blue: { 300: 'var(--on-blue-300)', 400: 'var(--on-blue-400)' },
        sky: { 400: 'var(--on-sky-400)' },
        'color-error': 'var(--on-color-error)',
      },
      colors: {
        // Layout tokens — hex CSS vars, switch on :root / .dark
        'bg-primary':       'var(--bg-primary)',
        'bg-secondary':     'var(--bg-secondary)',
        'bg-tertiary':      'var(--bg-tertiary)',
        'surface-card':     'var(--surface-card)',
        // Older forms still say bg-surface-primary; without a value they fell back to the browser's white.
        'surface-primary':  'var(--bg-secondary)',
        'surface-hover':    'var(--surface-hover)',
        'border-primary':   'var(--border-primary)',
        'border-secondary': 'var(--border-secondary)',
        'text-primary':     'var(--text-primary)',
        'text-secondary':   'var(--text-secondary)',
        'text-tertiary':    'var(--text-tertiary)',
        // Accent — RGB channels so /10 /30 opacity modifiers work
        'accent-primary':       'rgb(var(--accent-primary)       / <alpha-value>)',
        'accent-primary-hover': 'rgb(var(--accent-primary-hover) / <alpha-value>)',
        // The Design system board's accent: #6946e6 buttons and tabs; 300 and 400 are link text and follow the look.
        purple: {
          50: '#f4f0ff', 100: '#e8e0ff', 200: '#d6caff',
          300: 'rgb(var(--purple-300) / <alpha-value>)', 400: 'rgb(var(--purple-400) / <alpha-value>)',
          500: '#6946e6', 600: '#6946e6', 700: '#5a3bd0', 800: '#4a30ad', 900: '#3a2688', 950: '#1f1a33',
        },
        // Semantic surfaces, borders and text of the board (badges, notices, toasts)
        'ok-surface': 'var(--ok-surface)', 'ok-border': 'var(--ok-border)', 'ok-text': 'var(--ok-text)',
        'warn-surface': 'var(--warn-surface)', 'warn-header': 'var(--warn-header)', 'warn-border': 'var(--warn-border)', 'warn-text': 'var(--warn-text)',
        'bad-surface': 'var(--bad-surface)', 'bad-border': 'var(--bad-border)', 'bad-text': 'var(--bad-text)',
        'bg-input': 'var(--bg-input)',
        // Semantic — fixed
        'color-success': '#22c55e',
        'color-warning': '#f59e0b',
        'color-error':   '#ef4444',
      },
    },
  },
  plugins: [],
}
