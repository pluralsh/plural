import basicSsl from '@vitejs/plugin-basic-ssl'
import react, { reactCompilerPreset } from '@vitejs/plugin-react'
import babel from '@rolldown/plugin-babel'
import { cpSync, createReadStream, existsSync, readFileSync } from 'node:fs'
import { Readable } from 'node:stream'
import { extname, resolve } from 'path'
import { defineConfig, type Plugin } from 'vite'
import { compileEjs } from './vite-plugin-ejs.ts'

const BASE_URL = process.env.BASE_URL || 'console.plrldemo.onplural.sh'
const API_URL = `https://${BASE_URL}`
const WS_URL = `wss://${BASE_URL}`

// Dev-only object-store proxy and agent run download shim for local dev.
const objectStoreDevProxy = {
  name: 'object-store-dev-proxy',
  apply: 'serve' as const,
  configureServer({ middlewares }) {
    const pipe = (res: import('node:http').ServerResponse, r: Response) => {
      res.writeHead(r.status, {
        'content-type':
          r.headers.get('content-type') ?? 'application/octet-stream',
      })
      if (r.body) {
        Readable.fromWeb(r.body as import('stream/web').ReadableStream).pipe(
          res
        )
        return
      }
      res.end()
    }
    const remote = (href: string, host?: string) => {
      const u = new URL(href.startsWith('http') ? href : `https://${href}`)
      const h = (host ?? u.host).replace(/^localstack/i, 'localhost')
      const base = /localhost|127\.0\.0\.1|localstack/i.test(h)
        ? `http://${h}`
        : `https://${host ?? u.host}`
      return fetch(`${base}${u.pathname}${u.search}`, {
        headers: { host: host ?? u.host },
      })
    }

    middlewares.use(async (req, res, next) => {
      if (req.url === '/__object_store/fetch-shim.js') {
        res.setHeader('Content-Type', 'application/javascript')
        return res.end(
          'const f=fetch.bind(window);window.fetch=(i,n)=>{try{const r=new URL(typeof i=="string"?i:i.url);if(r.origin!==location.origin&&/localhost|127\\.0\\.0\\.1|localstack|amazonaws|blob\\.core\\.windows\\.net|X-Amz-|sig=/i.test(r.hostname+r.search))return f("/__object_store/"+r.host+r.pathname+r.search,n)}catch{}return f(i,n)}'
        )
      }

      const path = req.url?.split('?')[0] ?? ''
      const dl = path.match(
        /^\/v1\/api\/ai\/runs\/([^/]+)\/downloads\/(patch|session|screen_recording)$/
      )

      if (dl && req.method === 'GET') {
        try {
          const auth = req.headers.authorization
          const upstream = await fetch(`${API_URL}${path}`, {
            headers: auth ? { Authorization: auth } : {},
          })
          if (
            upstream.ok &&
            !(upstream.headers.get('content-type') ?? '').includes('text/html')
          ) {
            return pipe(res, upstream)
          }

          const { data, errors } = await fetch(`${API_URL}/gql`, {
            method: 'POST',
            headers: {
              'Content-Type': 'application/json',
              ...(auth ? { Authorization: auth } : {}),
            },
            body: JSON.stringify({
              query:
                'query($id:ID!){agentRun(id:$id){upload{patch session screenRecording}}}',
              variables: { id: dl[1] },
            }),
          }).then((r) => r.json() as Promise<{ data?: any; errors?: any[] }>)
          const field = dl[2] === 'screen_recording' ? 'screenRecording' : dl[2]
          const upload = data?.agentRun?.upload?.[field]
          if (errors?.length || !upload) throw new Error()

          return pipe(res, await remote(upload))
        } catch {
          return res.writeHead(502).end()
        }
      }

      if (!path.startsWith('/__object_store/')) return next()

      const [host, ...rest] = path.slice('/__object_store/'.length).split('/')
      if (!host || !rest.length) return res.writeHead(400).end()

      try {
        pipe(res, await remote(`https://${host}/${rest.join('/')}`, host))
      } catch {
        res.writeHead(502).end()
      }
    })
  },
  transformIndexHtml: (html) =>
    html.replace(
      '<head>',
      '<head><script src="/__object_store/fetch-shim.js"></script>'
    ),
} satisfies Plugin

// Serves monaco's own prebuilt files, which its loader would otherwise fetch from a public cdn (see src/helpers/monaco.ts).
// The version in the path is for caches.
const monacoDir = resolve(import.meta.dirname, '../node_modules/monaco-editor')
const monacoPath = `/monaco/${JSON.parse(readFileSync(`${monacoDir}/package.json`, 'utf8')).version}`
const monacoTypes: Record<string, string> = {
  '.js': 'text/javascript',
  '.css': 'text/css',
}

const selfHostMonaco = {
  name: 'self-host-monaco',
  config: () => ({
    define: {
      'import.meta.env.VITE_MONACO_PATH': JSON.stringify(`${monacoPath}/vs`),
    },
  }),
  configureServer({ middlewares }) {
    middlewares.use(monacoPath, (req, res, next) => {
      const root = `${monacoDir}/min`
      const file = resolve(root, `.${req.url?.split('?')[0]}`)
      if (!file.startsWith(`${root}/`) || !existsSync(file)) return next()

      res.setHeader(
        'Content-Type',
        monacoTypes[extname(file)] ?? 'application/octet-stream'
      )
      createReadStream(file).pipe(res)
    })
  },
  writeBundle({ dir }) {
    cpSync(`${monacoDir}/min`, `${dir}${monacoPath}`, { recursive: true })
  },
} satisfies Plugin

// https://vitejs.dev/config/
export default defineConfig({
  plugins: [
    basicSsl(),
    react(),
    babel({
      presets: [reactCompilerPreset({ panicThreshold: 'all_errors' })],
      plugins: ['styled-components'],
      exclude: [/[/\\]node_modules[/\\]/, /[/\\]src[/\\]generated[/\\]/],
    }),
    objectStoreDevProxy,
    selfHostMonaco,
    compileEjs,
    // this was very memory intensive (from source maps) and ultimately not that useful
    // could consider reenabling in the future if we rework DS bundling/publishing
    // sentryVitePlugin({
    //   org: 'plural-labs',
    //   project: 'console-frontend',
    //   authToken: process.env.SENTRY_AUTH_TOKEN,
    // }),
  ],
  server: {
    // OIDC redirect URIs are registered for this exact port
    port: 3000,
    strictPort: true,
    proxy: {
      '/v1': API_URL,
      '/gql': API_URL,
      '/api/v1': API_URL,
      '/socket': WS_URL,
    },
  },
  preview: {
    port: 3000,
    proxy: {
      '/v1': API_URL,
      '/gql': API_URL,
      '/api/v1': API_URL,
      '/socket': WS_URL,
    },
  },
  build: {
    outDir: 'build',
    rollupOptions: {
      output: {
        manualChunks(id: string) {
          if (id.includes('/src/generated')) return 'generated'
          if (id.includes('elkjs')) return 'elkjs'
          if (id.includes('lodash')) return 'lodash'
          if (id.includes('apollo')) return 'apollo'
          if (id.includes('design-system/src')) return 'design-system'
        },
      },
    },
  },
  resolve: {
    tsconfigPaths: true,
    alias: {
      '@pluralsh/design-system': resolve(
        import.meta.dirname,
        '../design-system/src'
      ),
    },
  },
})
