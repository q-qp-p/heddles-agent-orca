/**
 * Build version display. The version comes from the ui-proxy's /api/version
 * and is shown as plain text; formatVersion makes sure it reads the same
 * wherever it appears.
 */
import { useEffect, useState } from 'react'

/**
 * "dev" or empty stays "dev"; a value that already starts with "v" is kept;
 * a bare semver gets one "v"; anything else (a PR preview such as
 * "0.0.0-pr370-abc") is shown verbatim.
 */
export function formatVersion(raw: string | null | undefined): string {
  const v = (raw ?? '').trim()
  if (v === '' || v === 'dev') return 'dev'
  if (/^v\d/i.test(v)) return `v${v.slice(1)}`
  if (/^\d+\.\d+\.\d+([-+].*)?$/.test(v) && !v.startsWith('0.0.0-')) return `v${v}`
  return v
}

let cached: Promise<string> | null = null

/** Fetches the version once per page load; resolves '' when it is unavailable. */
export function fetchBuildVersion(): Promise<string> {
  cached ??= fetch('/api/version', { cache: 'no-store' })
    .then((r) => (r.ok ? r.json() : null))
    .then((b: { version?: unknown } | null) => (typeof b?.version === 'string' ? b.version : ''))
    .catch(() => '')
  return cached
}

/** The formatted build version, or '' until it is known (and if it never is). */
export function useBuildVersion(): string {
  const [version, setVersion] = useState('')
  useEffect(() => {
    let live = true
    void fetchBuildVersion().then((v) => { if (live && v) setVersion(formatVersion(v)) })
    return () => { live = false }
  }, [])
  return version
}

/** Test hook: forget the cached fetch. */
export function resetBuildVersionCache(): void {
  cached = null
}
