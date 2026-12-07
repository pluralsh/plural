import { fetch } from 'cross-fetch'
import 'regenerator-runtime/runtime'
import styled from 'styled-components'

// Polyfill fetch
globalThis.fetch = fetch

globalThis.styled = styled

// Node's global storage can shadow jsdom's even when the storage API is unavailable.
for (const key of ['localStorage', 'sessionStorage'] as const) {
  if (typeof globalThis[key]?.getItem !== 'function') {
    Object.defineProperty(globalThis, key, {
      value: (globalThis as any).jsdom.window[key],
      configurable: true,
    })
  }
}
