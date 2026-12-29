import { MockedProvider } from '@apollo/client/testing'
import { styledThemeDark } from '@pluralsh/design-system'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { SimpleToastProvider } from 'components/utils/SimpleToastContext'
import { MemoryRouter } from 'react-router-dom'
import { ThemeProvider } from 'styled-components'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type {
  DevboxInstanceFragment,
  DevboxPullRequestFragment,
  DevboxThreadFragment,
} from 'generated/graphql'
import {
  DevboxAgentType,
  DevboxInstanceStatus,
  DevboxThreadKind,
  DevboxThreadStage,
  PrStatus,
} from 'generated/graphql'
import {
  DevboxImportableSessionsDocument,
  ImportDevboxThreadDocument,
} from 'generated/graphql-documents'

import {
  DevboxThreadList,
  ImportThreadModal,
  ThreadRow,
} from './DevboxThreadList'

const pr = (n: number, status: PrStatus) =>
  ({
    id: `pr-${n}`,
    title: `PR ${n}`,
    url: `https://github.com/pluralsh/console/pull/${n}`,
    status,
  }) as DevboxPullRequestFragment

function renderRow(
  prs: DevboxPullRequestFragment[],
  {
    nested = false,
    actions,
    thread = {},
  }: {
    nested?: boolean
    actions?: React.ReactNode
    thread?: Partial<DevboxThreadFragment>
  } = {}
) {
  const onSelect = vi.fn()
  render(
    // the PR list's title column links within the app
    <MemoryRouter>
      <ThemeProvider theme={styledThemeDark}>
        <ThreadRow
          thread={
            {
              id: 't-1',
              title: 'Docker daemon',
              agent: DevboxAgentType.Claude,
              ...thread,
            } as DevboxThreadFragment
          }
          state={'idle' as never}
          nested={nested}
          actions={actions}
          selected={false}
          unread={false}
          prs={prs}
          onSelect={onSelect}
        />
      </ThemeProvider>
    </MemoryRouter>
  )
  return onSelect
}

describe('ThreadRow', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('shows a single pull request as just its icon in the meta line, after the age, opening it without selecting the thread', () => {
    vi.useFakeTimers({ now: new Date('2026-12-21T12:00:00Z') })
    const open = vi.spyOn(window, 'open').mockReturnValue(null)
    const onSelect = renderRow([pr(4762, PrStatus.Merged)], {
      thread: { lastActivityAt: '2026-12-21T11:55:00Z' },
    })
    vi.useRealTimers()

    // its number is in the label, not the line
    expect(screen.queryByText('#4762')).toBeNull()
    const chip = screen.getByLabelText('Pull request #4762')
    const meta = screen.getByText('Claude Code · 5m')
    // the chip sits on the second line, after the age
    expect(meta.compareDocumentPosition(chip)).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING
    )
    // and outside the row's button, so the two don't nest
    expect(chip.closest('button[aria-current]')).toBeNull()

    fireEvent.click(chip)
    expect(open).toHaveBeenCalledWith(
      'https://github.com/pluralsh/console/pull/4762',
      '_blank',
      'noopener,noreferrer'
    )
    expect(onSelect).not.toHaveBeenCalled()

    fireEvent.click(screen.getByText('Docker daemon'))
    expect(onSelect).toHaveBeenCalledOnce()
  })

  it('collapses several pull requests into one chip, whatever their state', () => {
    const onSelect = renderRow([
      pr(1, PrStatus.Open),
      pr(2, PrStatus.Merged),
      pr(3, PrStatus.Closed),
    ])
    expect(screen.getByText('3 PRs')).toBeTruthy()

    fireEvent.click(screen.getByText('3 PRs'))
    expect(onSelect).not.toHaveBeenCalled()
  })

  it('shows no chip for a thread without pull requests', () => {
    renderRow([])
    expect(screen.queryByText(/PR/)).toBeNull()
  })

  it('shows the title over the agent and a short age, with a menu', () => {
    vi.useFakeTimers({ now: new Date('2026-12-21T12:00:00Z') })
    renderRow([], {
      thread: { lastActivityAt: '2026-12-21T11:55:00Z' },
      actions: <button type="button">menu</button>,
    })
    vi.useRealTimers()

    expect(screen.getByText('Docker daemon')).toBeTruthy()
    expect(screen.getByText('Claude Code · 5m')).toBeTruthy()
    expect(screen.getByText('menu').closest('.thread-actions')).toBeTruthy()
    expect(
      screen.getByText('Claude Code · 5m').parentElement?.querySelector('svg')
    ).toBeTruthy()
  })

  it('shows a subagent on one line, with no agent', () => {
    vi.useFakeTimers({ now: new Date('2026-12-21T12:00:00Z') })
    renderRow([], {
      nested: true,
      thread: { lastActivityAt: '2026-12-21T10:00:00Z' },
    })
    vi.useRealTimers()
    expect(screen.getByText('2h')).toBeTruthy()
    expect(screen.queryByText(/Claude Code/)).toBeNull()
    expect(document.querySelector('svg')).toBeNull()
  })
})

describe('DevboxThreadList', () => {
  afterEach(() => localStorage.clear())

  it('groups threads under quiet headers that fold their group', async () => {
    const thread = (id: string, title: string, stage: DevboxThreadStage) => ({
      id,
      title,
      stage,
      kind: DevboxThreadKind.Thread,
      agent: DevboxAgentType.Claude,
    })
    render(
      <MockedProvider mocks={[]}>
        <MemoryRouter>
          <ThemeProvider theme={styledThemeDark}>
            <SimpleToastProvider>
              <DevboxThreadList
                instance={
                  {
                    id: 'box',
                    status: DevboxInstanceStatus.Running,
                    threads: [
                      thread('a', 'Busy', DevboxThreadStage.Running),
                      thread('b', 'Done', DevboxThreadStage.Completed),
                    ],
                  } as unknown as DevboxInstanceFragment
                }
                selectedThreadId={null}
                onSelect={() => {}}
              />
            </SimpleToastProvider>
          </ThemeProvider>
        </MemoryRouter>
      </MockedProvider>
    )

    const running = screen.getByRole('button', { name: /Running/ })
    expect(running.getAttribute('aria-expanded')).toBe('true')
    expect(screen.getByText('Busy')).toBeTruthy()
    // completed starts folded
    expect(
      screen
        .getByRole('button', { name: /Completed/ })
        .getAttribute('aria-expanded')
    ).toBe('false')
    expect(screen.queryByText('Done')).toBeNull()

    fireEvent.click(running)
    expect(running.getAttribute('aria-expanded')).toBe('false')
    await waitFor(() => expect(screen.queryByText('Busy')).toBeNull())
  })

  it('folds the group of the thread being viewed without leaving it', async () => {
    const onSelect = vi.fn()
    render(
      <MockedProvider mocks={[]}>
        <MemoryRouter>
          <ThemeProvider theme={styledThemeDark}>
            <SimpleToastProvider>
              <DevboxThreadList
                instance={
                  {
                    id: 'box',
                    status: DevboxInstanceStatus.Running,
                    threads: [
                      {
                        id: 'done',
                        title: 'Done',
                        stage: DevboxThreadStage.Completed,
                        kind: DevboxThreadKind.Thread,
                        agent: DevboxAgentType.Claude,
                      },
                    ],
                  } as unknown as DevboxInstanceFragment
                }
                selectedThreadId="done"
                onSelect={onSelect}
              />
            </SimpleToastProvider>
          </ThemeProvider>
        </MemoryRouter>
      </MockedProvider>
    )

    // completed starts folded, but opens for the thread being viewed
    const completed = screen.getByRole('button', { name: /Completed/ })
    expect(screen.getByText('Done')).toBeTruthy()

    fireEvent.click(completed)
    expect(completed.getAttribute('aria-expanded')).toBe('false')
    await waitFor(() => expect(screen.queryByText('Done')).toBeNull())
    expect(onSelect).not.toHaveBeenCalled()

    fireEvent.click(completed)
    expect(screen.getByText('Done')).toBeTruthy()
  })

  it('folds subagents under their thread with a +/-', async () => {
    render(
      <MockedProvider mocks={[]}>
        <MemoryRouter>
          <ThemeProvider theme={styledThemeDark}>
            <SimpleToastProvider>
              <DevboxThreadList
                instance={
                  {
                    id: 'box',
                    status: DevboxInstanceStatus.Running,
                    threads: [
                      {
                        id: 'parent',
                        title: 'Parent',
                        stage: DevboxThreadStage.Running,
                        kind: DevboxThreadKind.Thread,
                        agent: DevboxAgentType.Claude,
                      },
                      {
                        id: 'child',
                        title: 'Child',
                        stage: DevboxThreadStage.Running,
                        kind: DevboxThreadKind.Subagent,
                        parent: { id: 'parent' },
                      },
                    ],
                  } as unknown as DevboxInstanceFragment
                }
                selectedThreadId="parent"
                onSelect={() => {}}
              />
            </SimpleToastProvider>
          </ThemeProvider>
        </MemoryRouter>
      </MockedProvider>
    )

    // shown until folded
    expect(screen.getByText('Child')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Hide 1 subagent' }))
    await waitFor(() => expect(screen.queryByText('Child')).toBeNull())
    fireEvent.click(screen.getByRole('button', { name: 'Show 1 subagent' }))
    expect(screen.getByText('Child')).toBeTruthy()
  })
})

describe('DevboxThreadList menus', () => {
  afterEach(() => vi.restoreAllMocks())

  it('gives every top-level thread a menu, with or without subagents', () => {
    const thread = (id: string, extra = {}) => ({
      id,
      title: id,
      stage: DevboxThreadStage.Running,
      kind: DevboxThreadKind.Thread,
      agent: DevboxAgentType.Claude,
      ...extra,
    })
    render(
      <MockedProvider mocks={[]}>
        <MemoryRouter>
          <ThemeProvider theme={styledThemeDark}>
            <SimpleToastProvider>
              <DevboxThreadList
                instance={
                  {
                    id: 'box',
                    status: DevboxInstanceStatus.Running,
                    threads: [
                      thread('Parent'),
                      thread('Child', {
                        kind: DevboxThreadKind.Subagent,
                        parent: { id: 'Parent' },
                      }),
                      thread('Solo'),
                    ],
                  } as unknown as DevboxInstanceFragment
                }
                selectedThreadId={null}
                onSelect={() => {}}
              />
            </SimpleToastProvider>
          </ThemeProvider>
        </MemoryRouter>
      </MockedProvider>
    )

    const menuOf = (title: string) =>
      screen
        .getByRole('button', { name: title })
        .closest('div')
        ?.parentElement?.querySelector('.thread-actions [aria-haspopup]')
    expect(menuOf('Solo')).toBeTruthy()
    expect(menuOf('Parent')).toBeTruthy()
    // subagents get none
    expect(menuOf('Child')).toBeFalsy()
  })
})

describe('ImportThreadModal', () => {
  it('imports the listed native Antigravity conversation into the selected instance', async () => {
    const onImported = vi.fn()
    const onClose = vi.fn()
    const session = {
      agent: DevboxAgentType.Agy,
      sessionId: 'native',
      title: 'Native conversation',
      cwd: '/home/dev/checkout',
    }
    const instanceId = 'box'
    const mocks = [
      {
        request: {
          query: DevboxImportableSessionsDocument,
          variables: { instanceId },
        },
        result: {
          data: { devboxImportableSessions: [{ ...session, updatedAt: null }] },
        },
      },
      {
        request: {
          query: ImportDevboxThreadDocument,
          variables: { instanceId, attributes: session },
        },
        result: { data: { importDevboxThread: { id: 'imported' } } },
      },
    ]
    render(
      <MockedProvider mocks={mocks}>
        <ThemeProvider theme={styledThemeDark}>
          <ImportThreadModal
            instance={{ id: instanceId } as DevboxInstanceFragment}
            onImported={onImported}
            onClose={onClose}
          />
        </ThemeProvider>
      </MockedProvider>
    )
    expect(await screen.findByText('Native conversation')).toBeTruthy()
    expect(
      screen.getByText('Antigravity CLI · /home/dev/checkout')
    ).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Import' }))
    await waitFor(() => expect(onImported).toHaveBeenCalledWith('imported'))
    expect(onClose).toHaveBeenCalledOnce()
  })
})
