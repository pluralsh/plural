import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { notifySocketReconnect } from 'helpers/socketReconnect'

import {
  SUBSCRIPTION_DOWN_GRACE_MS,
  SUBSCRIPTION_SETTLE_MS,
  useSubscriptionRecovery,
} from './useSubscriptionRecovery'

describe('useSubscriptionRecovery', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  const setup = () => {
    const restart = vi.fn()
    const onRecover = vi.fn()
    const hook = renderHook(
      ({ error }: { error?: Error }) =>
        useSubscriptionRecovery({ error, restart }, { onRecover }),
      { initialProps: {} }
    )
    return { restart, onRecover, ...hook }
  }

  it('restarts an errored subscription and clears once it holds', () => {
    const { restart, onRecover, result, rerender } = setup()
    expect(result.current).toBe(false)

    rerender({ error: new Error('socket closed') })
    act(() => vi.advanceTimersByTime(1000))
    expect(restart).toHaveBeenCalledTimes(1)

    // the restarted subscription's error reads clear, but it's not yet trusted
    rerender({})
    expect(onRecover).not.toHaveBeenCalled()
    act(() => vi.advanceTimersByTime(SUBSCRIPTION_SETTLE_MS))
    expect(result.current).toBe(false)
    expect(onRecover).toHaveBeenCalledTimes(1)
  })

  it('backs off while restarts keep failing', () => {
    const { restart, onRecover, result, rerender } = setup()

    rerender({ error: new Error('first') })
    act(() => vi.advanceTimersByTime(1000))
    expect(restart).toHaveBeenCalledTimes(1)

    rerender({})
    rerender({ error: new Error('again') })
    act(() => vi.advanceTimersByTime(1000))
    expect(restart).toHaveBeenCalledTimes(1)
    act(() => vi.advanceTimersByTime(1000))
    expect(restart).toHaveBeenCalledTimes(2)
    expect(onRecover).not.toHaveBeenCalled()

    act(() => vi.advanceTimersByTime(SUBSCRIPTION_DOWN_GRACE_MS))
    expect(result.current).toBe(true)
  })

  it('reports nothing while it recovers within the grace period', () => {
    const { result, rerender } = setup()

    rerender({ error: new Error('socket closed') })
    expect(result.current).toBe(false)
    act(() => vi.advanceTimersByTime(SUBSCRIPTION_DOWN_GRACE_MS - 1))
    expect(result.current).toBe(false)
    act(() => vi.advanceTimersByTime(1))
    expect(result.current).toBe(true)
  })

  it('retries right away with a new grace period when the tab is shown again', () => {
    const visibility = vi.spyOn(document, 'visibilityState', 'get')
    const setVisibility = (state: DocumentVisibilityState) =>
      act(() => {
        visibility.mockReturnValue(state)
        document.dispatchEvent(new Event('visibilitychange'))
      })
    const { restart, result, rerender } = setup()

    setVisibility('hidden')
    rerender({ error: new Error('socket closed') })
    act(() => vi.advanceTimersByTime(SUBSCRIPTION_DOWN_GRACE_MS))
    expect(result.current).toBe(true)
    restart.mockClear()

    setVisibility('visible')
    expect(restart).toHaveBeenCalledTimes(1)
    expect(result.current).toBe(false)
  })

  it('retries right away when the network is back', () => {
    const { restart, rerender } = setup()

    rerender({ error: new Error('offline') })
    act(() => {
      window.dispatchEvent(new Event('online'))
    })
    expect(restart).toHaveBeenCalledTimes(1)
  })

  it('catches up when the socket reconnected without an error', () => {
    const { onRecover, unmount } = setup()

    act(() => notifySocketReconnect())
    expect(onRecover).toHaveBeenCalledTimes(1)

    unmount()
    notifySocketReconnect()
    expect(onRecover).toHaveBeenCalledTimes(1)
  })
})
