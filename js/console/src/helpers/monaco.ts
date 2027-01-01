import { loader } from '@monaco-editor/react'

// our own copy (see vite.config.ts), rather than the public cdn it defaults to
loader.config({ paths: { vs: import.meta.env.VITE_MONACO_PATH } })
