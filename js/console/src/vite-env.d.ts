/// <reference types="vite/client" />

// compiled at build time, see vite-plugin-ejs.ts
declare module '*.ejs' {
  const render: (locals: Record<string, unknown>) => string
  export default render
}
