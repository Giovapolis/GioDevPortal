/** @type {import('tailwindcss').Config} */
module.exports = {
  content: ["./web/templates/**/*.html", "./web/static/js/**/*.js"],
  // StatusBadgeClass (internal/domain/helpers.go) returns these Tailwind classes
  // from Go, where the content scanner cannot see them. Without this safelist
  // they are purged and the "Completado"/"Testeo"/"Archivado" badges lose their
  // colour, border and glow.
  safelist: [
    "border-emerald-400/30",
    "bg-emerald-400/10",
    "text-emerald-300",
    "shadow-[0_0_12px_rgba(52,211,153,0.12)]",
    "border-amber-400/30",
    "bg-amber-400/10",
    "text-amber-300",
    "shadow-[0_0_12px_rgba(251,191,36,0.12)]",
    "border-sky-400/30",
    "bg-sky-400/10",
    "text-sky-300",
    "shadow-[0_0_12px_rgba(56,189,248,0.12)]",
    "border-purple-400/25",
    "bg-purple-500/10",
    "text-purple-200",
  ],
  theme: {
    extend: {
      colors: {
        primary: {
          50: "#f5f3ff",
          100: "#ede9fe",
          200: "#ddd6fe",
          300: "#c4b5fd",
          400: "#a78bfa",
          500: "#8b5cf6",
          600: "#6d28d9",
          700: "#5b21b6",
          800: "#4c1d95",
          900: "#3b0f7a",
          950: "#240a4d"
        }
      }
    }
  },
  plugins: [],
};
