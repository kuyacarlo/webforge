/** @type {import('tailwindcss').Config} */
module.exports = {
  content: ["./src/**/*.html", "./src/**/*.js"],
  theme: {
    extend: {
      // Canvas sets font sizes only; line height stays the browser default.
      fontSize: {
        base: ["1rem", { lineHeight: "normal" }],
        lg: ["1.125rem", { lineHeight: "normal" }],
        xl: ["1.25rem", { lineHeight: "normal" }],
        "4xl": ["2.25rem", { lineHeight: "normal" }],
      },
      colors: {
        bg: "#0C1017",
        raised: "#10151D",
        surface: "#151B24",
        "surface-hover": "#1C2430",
        border: "#242D3A",
        "border-strong": "#33404F",
        text: "#E7ECF2",
        "text-2": "#B3BDCA",
        "text-3": "#95A1B0",
        accent: "#4C9AFF",
        "on-accent": "#04101F",
        link: "#8EC2FF",
        "accent-soft": "#0F2340",
        running: "#5EE0A0",
        "running-bg": "#0F2A1F",
        building: "#F5C46B",
        "building-bg": "#2D2410",
        failed: "#FCA5A5",
        "failed-bg": "#2E1517",
        "failed-border": "#5B2A2D",
      },
      fontFamily: {
        sans: ["Inter", "system-ui", "sans-serif"],
        display: ["Space Grotesk", "Inter", "sans-serif"],
        mono: ["JetBrains Mono", "ui-monospace", "monospace"],
      },
    },
  },
  plugins: [],
};
