// sessionStorage is copied when a tab is duplicated. Keep a browser-owned lock
// for the lifetime of the document that may rotate this session's refresh token.
export function tabSession(storageKey: string) {
  const ownerKey = storageKey + '.owner'
  let release: (() => void) | undefined

  function releaseLock() {
    release?.()
    release = undefined
  }

  let recheckOnRestore = false
  window.addEventListener('pagehide', () => {
    recheckOnRestore = Boolean(release)
    releaseLock()
  })
  window.addEventListener('pageshow', event => {
    if (event.persisted && recheckOnRestore) window.location.reload()
  })

  async function claim(token: string) {
    if (release) return true
    if (!navigator.locks) return false
    // Older sessions have only a refresh token. Copies must derive the same
    // initial owner key. Keep the key stable across subsequent rotations.
    let owner = sessionStorage.getItem(ownerKey)
    if (!owner) {
      const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(token))
      owner = Array.from(new Uint8Array(digest), byte => byte.toString(16).padStart(2, '0')).join('')
    }
    const acquired = await new Promise<boolean>((resolve, reject) => {
      navigator.locks.request(storageKey + '.' + owner, {ifAvailable: true}, lock => {
        if (!lock) {
          resolve(false)
          return
        }
        return new Promise<void>(unlock => {
          release = unlock
          resolve(true)
        })
      }).catch(reject)
    })
    if (acquired) sessionStorage.setItem(ownerKey, owner)
    return acquired
  }

  function store(token: string) {
    if (release) sessionStorage.setItem(storageKey, token)
  }

  function clear() {
    sessionStorage.removeItem(storageKey)
    sessionStorage.removeItem(ownerKey)
    releaseLock()
  }

  async function restore() {
    const token = sessionStorage.getItem(storageKey)
    if (token && await claim(token)) return token
    clear()
    return ''
  }

  return {claim, store, clear, restore}
}
