import { readFileSync } from 'node:fs'
import ejs from 'ejs'
import type { Plugin } from 'vite'

// Compiles .ejs templates into functions of their `locals` at build time. Compiling them in the browser takes eval, which
// our content security policy blocks (see ConsoleWeb.Plugs.SecureHeaders).
//
// The result is a strict module, so a template has to destructure what it uses from `locals` first.
export const compileEjs = {
  name: 'compile-ejs',
  enforce: 'pre',
  load(id) {
    if (!id.endsWith('.ejs')) return

    const render = ejs.compile(readFileSync(id, 'utf8'), {
      client: true,
      strict: true,
      compileDebug: false,
    })

    return { code: `export default ${render.toString()}`, moduleType: 'js' }
  },
} satisfies Plugin
