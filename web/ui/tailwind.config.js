export default {
  darkMode: ['class'],
  content: ['./index.html', './src/**/*.{js,jsx}'],
  theme: {
    extend: {
      colors: {
        background: '#0B0D11',
        sidebar: '#0E1117',
        card: '#131720',
        raised: '#181D27',
        border: '#232936',
        'border-strong': '#323A4B',
        foreground: '#F3F5F8',
        secondary: '#9BA3B4',
        muted: '#646E82',
        amber: {
          DEFAULT: '#F5A623',
          hover: '#F7B343',
          ink: '#101216',
        },
      },
      borderRadius: {
        lg: '0.5rem',
        md: '0.375rem',
        sm: '0.25rem',
      },
    },
  },
  plugins: [],
};
