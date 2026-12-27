const pending = 'zeroloop.viewer.return'
const attempted = 'zeroloop.viewer.attempt:'

// Only the UI origin goes to Viewer. Keep the conversation path in this tab.
export async function checkViewerLogin(viewer: string, signal: AbortSignal, canLeave: () => boolean) {
  try {
    const response = await fetch(`${viewer}/v1/session/status`, {
      credentials: 'include', redirect: 'error', cache: 'no-store', referrerPolicy: 'no-referrer',
      signal: AbortSignal.any([signal, AbortSignal.timeout(5000)]),
    })
    if (signal.aborted) return
    const key = attempted + viewer
    if (response.status === 204) {
      sessionStorage.removeItem(key)
      return
    }
    // A failed silent attempt (including blocked third-party cookies) must
    // not bounce the tab back through the IdP on each conversation change.
    if (response.status !== 401 || sessionStorage.getItem(key) || !canLeave()) return
    sessionStorage.setItem(key, '1')
    sessionStorage.setItem(pending, JSON.stringify({ path: location.pathname + location.search + location.hash, at: Date.now() }))
    location.replace(`${viewer}/auth/silent?origin=${encodeURIComponent(location.origin)}`)
  } catch {
    // Older Viewer, unavailable storage or network: keep the manual login link.
  }
}

export function restoreViewerChat() {
  if (location.pathname !== '/app' || location.hash !== '#viewer-login') return
  let path = '/app'
  try {
    const entry = sessionStorage.getItem(pending)
    sessionStorage.removeItem(pending)
    if (entry) {
      const saved = JSON.parse(entry)
      const url = new URL(saved.path, location.origin)
      if (Date.now() - saved.at < 600_000 && url.origin === location.origin &&
        /^\/app\/workspaces\/[^/]+\/agents\/[^/]+\/?$/.test(url.pathname)) {
        path = url.pathname + url.search + url.hash
      }
    }
  } catch {
    // Missing tab state: land on the UI home page.
  }
  history.replaceState(null, '', path)
}
