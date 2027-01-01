import { onSocketReconnect } from 'helpers/socketReconnect'
import { useEffect, useRef, useState } from 'react'
import { onReturnToTab } from 'utils/visibility'

const MAX_BACKOFF_MS = 30_000
// how long a restarted subscription must go without erroring to count as recovered
export const SUBSCRIPTION_SETTLE_MS = 3_000
// how long a visible tab's subscription may be down before it's reported, so ones that recover by themselves (most
// do, eg after the computer slept) go unnoticed
export const SUBSCRIPTION_DOWN_GRACE_MS = 10_000

// Apollo ends a subscription for good once it errors and keeps reporting that
// error, though the socket itself reconnects. This restarts an errored
// subscription with backoff (right away when the tab is shown again or the
// network is back), and calls onRecover once a restart holds, or the socket
// reconnected without an error, so the caller can catch up on what it missed.
// Returns whether it has been down for long enough to tell the user.
export function useSubscriptionRecovery(
  { error, restart }: { error?: unknown; restart: () => void },
  { skip = false, onRecover }: { skip?: boolean; onRecover?: () => void } = {}
): boolean {
  // set between a restart and it settling, while `error` reads clear
  const [recovering, setRecovering] = useState(false)
  const [overdue, setOverdue] = useState(false)
  const attempts = useRef(0)
  const onRecoverRef = useRef(onRecover)
  useEffect(() => {
    onRecoverRef.current = onRecover
  })

  useEffect(() => {
    if (skip) {
      attempts.current = 0
      return
    }
    if (!error) return
    const delay = Math.min(1000 * 2 ** attempts.current, MAX_BACKOFF_MS)
    attempts.current += 1
    const retry = () => {
      setRecovering(true)
      restart()
    }
    const retryNow = () => {
      attempts.current = 0
      retry()
    }
    const timer = setTimeout(retry, delay)
    const stopListening = onReturnToTab(retryNow)
    window.addEventListener('online', retryNow)
    return () => {
      clearTimeout(timer)
      stopListening()
      window.removeEventListener('online', retryNow)
    }
  }, [error, restart, skip])

  useEffect(() => {
    if (skip || error || !recovering) return
    const timer = setTimeout(() => {
      attempts.current = 0
      setRecovering(false)
      onRecoverRef.current?.()
    }, SUBSCRIPTION_SETTLE_MS)
    return () => clearTimeout(timer)
  }, [error, recovering, skip])

  useEffect(() => {
    if (skip) return
    return onSocketReconnect(() => onRecoverRef.current?.())
  }, [skip])

  const down = !skip && (!!error || recovering)
  useEffect(() => {
    if (!down) return
    let timer: ReturnType<typeof setTimeout>
    const startGrace = () => {
      clearTimeout(timer)
      setOverdue(false)
      timer = setTimeout(() => setOverdue(true), SUBSCRIPTION_DOWN_GRACE_MS)
    }
    startGrace()
    // time spent down in the background doesn't count
    const stopListening = onReturnToTab(startGrace)
    return () => {
      clearTimeout(timer)
      stopListening()
      setOverdue(false)
    }
  }, [down])

  return down && overdue
}
