import { createRoot } from 'react-dom/client'

import '@docsearch/css/dist/style.css'

import './index.css'

import './helpers/monaco'

import * as Sentry from '@sentry/react'
import { StrictMode } from 'react'

import App from './App'
import { restoreSession } from './helpers/refreshToken'

const container = document.getElementById('root') as Element
const root = createRoot(container, {
  onUncaughtError: Sentry.reactErrorHandler((error, errorInfo) => {
    console.warn('Uncaught error', error, errorInfo.componentStack)
  }),
  onCaughtError: Sentry.reactErrorHandler(),
  onRecoverableError: Sentry.reactErrorHandler(),
})

// if the server can't be reached, requests try again themselves
restoreSession()
  .catch(console.error)
  .finally(() =>
    root.render(
      <StrictMode>
        <App />
      </StrictMode>
    )
  )
