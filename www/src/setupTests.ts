import { fetch } from 'cross-fetch'
import 'regenerator-runtime/runtime'
import styled from 'styled-components'

// Polyfill fetch
globalThis.fetch = fetch

globalThis.styled = styled

// Newer Node versions ship an experimental global `localStorage` that shadows jsdom's and is unusable without
// --localstorage-file, so fall back to a simple in-memory implementation.
if (typeof globalThis.localStorage?.getItem !== 'function') {
  const store = new Map<string, string>()

  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      get length() {
        return store.size
      },
      key: (i: number) => [...store.keys()][i] ?? null,
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, String(v)),
      removeItem: (k: string) => void store.delete(k),
      clear: () => store.clear(),
    },
  })
}
