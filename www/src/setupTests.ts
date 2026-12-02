import { fetch } from 'cross-fetch'
import 'regenerator-runtime/runtime'
import styled from 'styled-components'

// Polyfill fetch
globalThis.fetch = fetch

globalThis.styled = styled

// node 25+ ships global web storage that is undefined without --localstorage-file
// and shadows jsdom's, so fall back to the jsdom instance vitest exposes
for (const key of ['localStorage', 'sessionStorage'] as const) {
  if (!globalThis[key]) {
    Object.defineProperty(globalThis, key, {
      value: (globalThis as any).jsdom.window[key],
      configurable: true,
    })
  }
}
