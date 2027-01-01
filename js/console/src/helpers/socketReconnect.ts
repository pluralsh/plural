const listeners = new Set<() => void>()

// Calls back after the graphql websocket drops and reconnects on its own. Subscriptions carry on without an error
// then, but whatever was published in between was missed.
export function onSocketReconnect(listener: () => void) {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

export const notifySocketReconnect = () =>
  [...listeners].forEach((listener) => listener())
