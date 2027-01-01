import { Flex, MarkdocContextProvider } from '@pluralsh/design-system'
import { Suspense, useRef } from 'react'
import styled, { createGlobalStyle } from 'styled-components'

import { BillingSubscriptionProvider } from 'components/billing/BillingSubscriptionProvider'
import BreadcrumbsProvider from 'components/contexts/BreadcrumbsProvider'
import ConsoleNavContextProvider from 'components/contexts/NavigationContext'
import { Outlet } from 'react-router-dom'

import LoadingIndicator, {
  FullPageLoadingIndicator,
} from 'components/utils/LoadingIndicator'

import { DeploymentSettingsProvider } from 'components/contexts/DeploymentSettingsContext'
import { AwaitingReviewProvider } from 'components/contexts/AwaitingReviewContext'

import { EnsureLogin } from '../login/Login'
import TerminalThemeProvider from '../terminal/TerminalThemeProvider'
import { CursorPositionProvider } from '../utils/CursorPosition'

import { SelectedProjectProvider } from '../contexts/ProjectsContext'

import { ShareSecretProvider } from '../sharesecret/ShareSecretContext'

import { useChatbot } from 'components/ai/AIContext'
import { CommandPaletteProvider } from 'components/commandpalette/CommandPaletteContext'
import { FeatureFlagProvider } from 'components/flows/FeatureFlagContext'
import { useNativeDomEvent } from 'components/hooks/useNativeDomEvent'
import { AccessTokenProvider } from 'components/profile/access-tokens/AccessTokenContext'
import { SimpleToastProvider } from 'components/utils/SimpleToastContext'
import { SudoProvider } from 'components/sudo/SudoProvider'
import { QoveScriptLoader } from '../QoveScriptLoader'
import { SentryInitializer } from '../SentryInitializer'
import Header from './Header'
import { Sidebar, SidebarProvider } from './Sidebar'
import {
  TopLevelSidePanel,
  TopLevelSidePanelProviders,
} from './TopLevelSidePanel'

export default function Console() {
  return (
    <CursorPositionProvider>
      <MarkdocContextProvider value={{ variant: 'console' }}>
        <ConsoleNavContextProvider>
          <EnsureLogin>
            <SentryInitializer>
              <QoveScriptLoader>
                {/* committed outside the subscription query's suspense so both fetch at once */}
                <DeploymentSettingsProvider>
                  <SelectedProjectProvider>
                    <Suspense fallback={<FullPageLoadingIndicator />}>
                      <BillingSubscriptionProvider>
                        <BreadcrumbsProvider>
                          <TerminalThemeProvider>
                            <ShareSecretProvider>
                              <SudoProvider>
                                <AccessTokenProvider>
                                  <AwaitingReviewProvider>
                                    <SidebarProvider>
                                      <TopLevelSidePanelProviders>
                                        <FeatureFlagProvider>
                                          <CommandPaletteProvider>
                                            <SimpleToastProvider>
                                              <ConsoleContent />
                                            </SimpleToastProvider>
                                          </CommandPaletteProvider>
                                        </FeatureFlagProvider>
                                      </TopLevelSidePanelProviders>
                                    </SidebarProvider>
                                  </AwaitingReviewProvider>
                                </AccessTokenProvider>
                              </SudoProvider>
                            </ShareSecretProvider>
                          </TerminalThemeProvider>
                        </BreadcrumbsProvider>
                      </BillingSubscriptionProvider>
                    </Suspense>
                  </SelectedProjectProvider>
                </DeploymentSettingsProvider>
              </QoveScriptLoader>
            </SentryInitializer>
          </EnsureLogin>
        </ConsoleNavContextProvider>
      </MarkdocContextProvider>
    </CursorPositionProvider>
  )
}

function ConsoleContent() {
  const { setActionsPanelOpen } = useChatbot()

  // need to do this natively instead of using onPointerDown so that clicking portaled elements like modals don't close the actions panel
  const wrapperRef = useRef<HTMLDivElement>(null)
  useNativeDomEvent(wrapperRef, 'pointerdown', () => {
    setActionsPanelOpen(false)
  })

  return (
    <Flex
      height="100vh"
      flexGrow={1}
      minHeight={0}
      alignItems="stretch"
      overflow="clip"
    >
      <ConsoleBodyStyle />
      <Sidebar />
      <Flex
        ref={wrapperRef}
        position="relative"
        height="100%"
        overflow="hidden"
        flexDirection="column"
        flexGrow={1}
        minWidth={0}
        zIndex={0} // needed so chatbot flyovers render over main console content
      >
        <Header />
        <Flex
          width="100%"
          minWidth={0}
          minHeight={0}
          flexGrow={1}
          alignItems="stretch"
        >
          <ConsoleRoutesSC
            direction="column"
            flexGrow={1}
            overflowX="hidden"
            position="relative"
            css={{ container: 'console / inline-size' }}
          >
            <Suspense fallback={<LoadingIndicator />}>
              <Outlet />
            </Suspense>
          </ConsoleRoutesSC>
        </Flex>
      </Flex>
      <TopLevelSidePanel />
    </Flex>
  )
}

// the shell is pinned to the viewport, so anything overflowing it (eg portaled popovers)
// must not make the page itself scrollable, or wheel scrolls chain out and shift the whole app
const ConsoleBodyStyle = createGlobalStyle({ body: { overflow: 'hidden' } })

const ConsoleRoutesSC = styled(Flex)(({ theme }) => ({
  backgroundColor:
    theme.mode === 'light'
      ? theme.colors['page-background']
      : theme.colors['fill-zero'],
}))
