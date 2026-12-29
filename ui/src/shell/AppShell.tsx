/**
 * AppShell — top bar, task-grouped left sidebar (or mobile drawer + bottom tab
 * bar below 1024px/768px), setup banner and the routed page. Section visibility
 * goes through `canSee` (lib/access.ts), which reads the roles from /api/me.
 */
import { useCallback, useEffect, useRef, useState, type CSSProperties, type RefObject } from 'react'
import { Link, NavLink, Outlet, useLocation } from 'react-router'
import { getSystemStatus, listApprovals } from '../api/sse'
import { listMyTenants, switchTenant, type AccessibleTenant } from '../api/invites'
import { ds, toggleTheme, getPreferredTheme, type Theme } from '../lib/designSystem'
import { ICON, Icon } from '../lib/icons'
import { Sidebar, type SidebarGroup, type SidebarItem } from '../lib/layout'
import { canSee, canSeeSetupBanners, useRoles, type Roles } from '../lib/access'
import { useNamespace } from '../lib/namespace'
import { ROUTES } from '../lib/routes'
import { useViewport } from '../lib/viewport'
import { useBuildVersion } from '../lib/version'
import logoLightUrl from '../../../assets/logo.png'
import logoDarkUrl from '../../../assets/logo-dark.png'

/** Polls the number of pending approvals for the nav badge. 0 when approvals are off. */
export function usePendingApprovalCount(): number {
  const [count, setCount] = useState(0)
  useEffect(() => {
    let cancelled = false
    const poll = () => {
      listApprovals('pending')
        .then((a) => { if (!cancelled) setCount(a.length) })
        .catch(() => { if (!cancelled) setCount(0) })
    }
    poll()
    const id = setInterval(poll, 15000)
    return () => { cancelled = true; clearInterval(id) }
  }, [])
  return count
}

export function buildSidebarGroups(pendingApprovals: number, roles: Roles = null): SidebarGroup[] {
  const work: SidebarGroup['items'] = []
  if (canSee(roles, 'home')) work.push({ to: ROUTES.home, label: 'Home', icon: ICON.home, end: true })
  if (canSee(roles, 'agents')) work.push({ to: ROUTES.agents, label: 'Agents', icon: ICON.agent })
  if (canSee(roles, 'runs')) work.push({ to: ROUTES.runs, label: 'Runs', icon: ICON.runs })
  if (canSee(roles, 'workflows')) work.push({ to: ROUTES.workflows, label: 'Workflows', icon: ICON.workflow })
  if (canSee(roles, 'boards')) work.push({ to: ROUTES.boards, label: 'Boards', icon: ICON.message })
  if (canSee(roles, 'approvals')) {
    work.push({
      to: ROUTES.approvals, label: 'Approvals', icon: ICON.approval,
      badge: pendingApprovals, badgeLabel: 'pending',
    })
  }
  if (canSee(roles, 'home')) work.push({ to: ROUTES.myConnections, label: 'Connections', icon: ICON.mcpserver })
  const create: SidebarGroup['items'] = []
  if (canSee(roles, 'build')) create.push({ to: ROUTES.build, label: 'Build', icon: ICON.tool })
  if (canSee(roles, 'evaluate')) create.push({ to: ROUTES.evaluate, label: 'Evaluate', icon: ICON.check })
  const admin: SidebarGroup['items'] = []
  if (canSee(roles, 'operate')) admin.push({ to: ROUTES.operate, label: 'Operate', icon: ICON.chart })
  if (canSee(roles, 'settings')) admin.push({ to: ROUTES.settings, label: 'Settings', icon: ICON.settings })
  return [{ items: work }, { items: create }, { items: admin }].filter((g) => g.items.length > 0)
}

/** Primary 5-tab mobile bottom bar filtered by role access. */
export function buildBottomNavItems(pendingApprovals: number, roles: Roles = null): SidebarItem[] {
  const items: SidebarItem[] = []
  if (canSee(roles, 'home')) items.push({ to: ROUTES.home, label: 'Home', icon: ICON.home, end: true })
  if (canSee(roles, 'agents')) items.push({ to: ROUTES.agents, label: 'Agents', icon: ICON.agent })
  if (canSee(roles, 'runs')) items.push({ to: ROUTES.runs, label: 'Runs', icon: ICON.runs })
  if (canSee(roles, 'boards')) items.push({ to: ROUTES.boards, label: 'Boards', icon: ICON.message })
  if (canSee(roles, 'approvals')) {
    items.push({
      to: ROUTES.approvals, label: 'Approvals', icon: ICON.approval,
      badge: pendingApprovals, badgeLabel: 'pending',
    })
  }
  return items
}

/**
 * Hides the mobile bottom tab bar on full-screen composer detail routes so the
 * message composer sits cleanly above the virtual keyboard.
 */
export function shouldHideBottomNav(pathname: string, search = ''): boolean {
  if (/^\/boards\/[^/]+\/[^/]+/.test(pathname)) return true
  if (/^\/agents\/published\/[^/]+\/[^/]+/.test(pathname)) return true
  if (/^\/agents\/details\/[^/]+\/[^/]+/.test(pathname)) {
    const params = new URLSearchParams(search)
    if (params.get('tab') === 'chat') return true
  }
  return false
}

function StateBanner({ onDismiss, isPhone }: { onDismiss: () => void; isPhone: boolean }) {
  return (
    <div role="status" style={isPhone ? { ...s.banner, ...s.bannerPhone } : s.banner}>
      <Icon icon={ICON.warning} size={14} ariaHidden={true} style={isPhone ? { marginTop: 3 } : undefined} />
      <span style={{ flex: 1, minWidth: 0 }}>
        <strong>Costs and chat history are not being saved.</strong> Cost totals will show $0, and
        conversations are lost when the service restarts, until a platform admin connects a state
        store. See <Link to={ROUTES.status} style={s.bannerLink}>System status</Link> for details.
      </span>
      <button
        type="button"
        style={isPhone ? { ...s.bannerDismiss, ...s.bannerDismissPhone } : s.bannerDismiss}
        onClick={onDismiss}
        aria-label="Dismiss this notice"
      >
        <Icon icon={ICON.close} size={14} />
      </button>
    </div>
  )
}

/** Closes a popup on Escape or a click outside it. */
function useDismiss(open: boolean, close: () => void) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!open) return
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') close() }
    const onDown = (e: MouseEvent) => { if (ref.current && !ref.current.contains(e.target as Node)) close() }
    document.addEventListener('keydown', onKey)
    document.addEventListener('mousedown', onDown)
    return () => {
      document.removeEventListener('keydown', onKey)
      document.removeEventListener('mousedown', onDown)
    }
  }, [open, close])
  return ref
}

/**
 * Workspace switcher. The API has no workspace list yet, so the only choice is
 * "All workspaces"; the selection is held in the namespace context that the
 * list views read, so wiring real workspaces later is a data change only.
 */
function WorkspaceSwitcher({ fullWidth = false }: { fullWidth?: boolean }) {
  const { namespace, setNamespace } = useNamespace()
  return (
    <label style={fullWidth ? { ...s.switcher, width: '100%' } : s.switcher}>
      <span style={s.srOnly}>Workspace</span>
      <select
        value={namespace}
        onChange={(e) => setNamespace(e.target.value)}
        style={fullWidth ? { ...s.select, width: '100%', height: 44, fontSize: 16 } : s.select}
        title="Workspaces arrive with multi-tenant support"
      >
        <option value="">All workspaces</option>
        {namespace && <option value={namespace}>{namespace}</option>}
      </select>
    </label>
  )
}

/** Tenant switcher shown in the top bar when the signed-in user belongs to more than one tenant. */
function TenantSwitcher() {
  const { isPhone } = useViewport()
  const [current, setCurrent] = useState('')
  const [tenants, setTenants] = useState<AccessibleTenant[]>([])
  const [switching, setSwitching] = useState(false)

  useEffect(() => {
    let live = true
    listMyTenants()
      .then((res) => {
        if (live) {
          setCurrent(res.current)
          setTenants(res.tenants)
        }
      })
      .catch(() => {})
    return () => { live = false }
  }, [])

  if (tenants.length <= 1) return null

  async function onChange(nextTenant: string) {
    if (!nextTenant || nextTenant === current) return
    setSwitching(true)
    try {
      await switchTenant(nextTenant)
      window.location.reload()
    } catch {
      setSwitching(false)
    }
  }

  return (
    <label style={isPhone ? { ...s.switcher, flex: 1, minWidth: 0 } : s.switcher}>
      <span style={s.srOnly}>Tenant</span>
      <select
        aria-label="Tenant"
        value={current}
        disabled={switching}
        onChange={(e) => void onChange(e.target.value)}
        style={isPhone ? { ...s.select, ...s.selectPhone } : s.select}
        title="Switch active tenant"
      >
        {tenants.map((t) => (
          <option key={t.name} value={t.name}>
            {t.name} ({t.role})
          </option>
        ))}
      </select>
    </label>
  )
}

/**
 * User menu. The UI API has no "who am I" endpoint, so no name, tenant or role
 * can be shown yet; the menu offers sign-out via the OIDC logout route.
 */
function UserMenu({ touch = false, version = '' }: { touch?: boolean; version?: string }) {
  const [open, setOpen] = useState(false)
  const close = useCallback(() => setOpen(false), [])
  const ref = useDismiss(open, close)
  return (
    <div ref={ref} style={{ position: 'relative' }}>
      <button
        type="button"
        style={touch ? s.touchIconBtn : s.iconBtn}
        aria-label="Account menu"
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        <span style={s.avatar} aria-hidden="true">U</span>
      </button>
      {open && (
        <div role="menu" style={touch ? { ...s.menu, top: 48 } : s.menu}>
          {version && <div style={s.menuNote} data-testid="menu-version">agent-orca {version}</div>}
          <div style={s.menuNote}>Signed in. Your name and role will appear here once the platform exposes them.</div>
          {/* A full page load: /oauth/logout is served by the API, not the SPA. */}
          <a role="menuitem" href="/oauth/logout" style={touch ? { ...s.menuItem, minHeight: 44, display: 'flex', alignItems: 'center' } : s.menuItem}>Sign out</a>
        </div>
      )}
    </div>
  )
}

/** Slide-over navigation drawer for phone and tablet (< 1024px). */
function MobileNavDrawer({
  groups,
  logoUrl,
  showWorkspaceSwitcher,
  version,
  onClose,
  returnFocusTo,
}: {
  groups: SidebarGroup[]
  logoUrl: string
  showWorkspaceSwitcher: boolean
  /** Formatted build version shown in the footer; '' hides it. */
  version: string
  onClose: () => void
  returnFocusTo: RefObject<HTMLButtonElement | null>
}) {
  const panelRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const first = panelRef.current?.querySelector<HTMLElement>('button, a[href], select, input')
    ;(first ?? panelRef.current)?.focus()
    return () => { returnFocusTo.current?.focus?.() }
  }, [returnFocusTo])

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Escape') {
      e.stopPropagation()
      onClose()
      return
    }
    if (e.key !== 'Tab' || !panelRef.current) return
    const items = Array.from(
      panelRef.current.querySelectorAll<HTMLElement>('a[href], button:not([disabled]), select:not([disabled]), input:not([disabled])'),
    )
    if (items.length === 0) return
    const firstEl = items[0]
    const lastEl = items[items.length - 1]
    if (e.shiftKey && document.activeElement === firstEl) {
      e.preventDefault()
      lastEl.focus()
    } else if (!e.shiftKey && document.activeElement === lastEl) {
      e.preventDefault()
      firstEl.focus()
    }
  }

  return (
    <div
      style={s.drawerScrim}
      onClick={(e) => { if (e.target === e.currentTarget) onClose() }}
    >
      <div
        ref={panelRef}
        id="mobile-nav-drawer"
        role="dialog"
        aria-modal="true"
        aria-label="Navigation"
        tabIndex={-1}
        onKeyDown={onKeyDown}
        style={s.drawerPanel}
      >
        <div style={s.drawerHeader}>
          <Link to={ROUTES.home} onClick={onClose} style={s.drawerLogo} aria-label="agent-orca home">
            <img src={logoUrl} alt="agent-orca logo" style={s.logoImgPhone} />
          </Link>
          <button
            type="button"
            style={s.touchIconBtn}
            onClick={onClose}
            aria-label="Close navigation"
          >
            <Icon icon={ICON.close} size={18} />
          </button>
        </div>
        {showWorkspaceSwitcher && (
          <div style={s.drawerSwitcher}>
            <WorkspaceSwitcher fullWidth />
          </div>
        )}
        <Sidebar
          groups={groups}
          label="Main"
          touch
          onNavigate={onClose}
          style={s.drawerSidebar}
        />
        {version && <div style={s.drawerFooter} data-testid="drawer-version">agent-orca {version}</div>}
      </div>
    </div>
  )
}

/** Bottom tab bar for primary daily workflows on phone (< 768px). */
function BottomNav({ items }: { items: SidebarItem[] }) {
  if (items.length === 0) return null
  return (
    <nav aria-label="Primary" style={s.bottomNav}>
      {items.map((item) => (
        <NavLink
          key={item.to}
          to={item.to}
          end={item.end}
          style={({ isActive }) => ({
            ...s.bottomTab,
            ...(isActive ? s.bottomTabActive : {}),
          })}
          aria-label={item.badge ? `${item.label}, ${item.badge} ${item.badgeLabel ?? 'new'}` : undefined}
        >
          <span style={s.bottomTabIconWrap}>
            <Icon icon={item.icon} size={18} ariaHidden={true} />
            {item.badge ? <span style={s.bottomBadge}>{item.badge > 99 ? '99+' : item.badge}</span> : null}
          </span>
          <span style={s.bottomTabLabel}>{item.label}</span>
        </NavLink>
      ))}
    </nav>
  )
}

export function AppShell() {
  const pendingApprovals = usePendingApprovalCount()
  const roles = useRoles()
  const { isPhone, isCompact } = useViewport()
  const location = useLocation()
  const [showStateBanner, setShowStateBanner] = useState(false)
  const [showSkip, setShowSkip] = useState(false)
  const [theme, setTheme] = useState<Theme>(() => getPreferredTheme())
  const [drawerOpen, setDrawerOpen] = useState(false)
  const menuBtnRef = useRef<HTMLButtonElement>(null)
  const version = useBuildVersion()

  useEffect(() => {
    getSystemStatus()
      .then((st) => { if (!st.stateConfigured) setShowStateBanner(true) })
      .catch(() => {})
  }, [])

  // Close drawer on route navigation or when expanding back to desktop.
  useEffect(() => {
    setDrawerOpen(false)
  }, [location.pathname, isCompact])

  const logoUrl = theme === 'dark' ? logoDarkUrl : logoLightUrl
  const sidebarGroups = buildSidebarGroups(pendingApprovals, roles)
  const bottomNavItems = buildBottomNavItems(pendingApprovals, roles)
  const showBottomNav = isPhone && !shouldHideBottomNav(location.pathname, location.search)

  return (
    <div className="ao-app-root" style={s.root}>
      <a href="#main-content" style={{ ...s.skip, top: showSkip ? 6 : -40 }}
         onFocus={() => setShowSkip(true)} onBlur={() => setShowSkip(false)}
      >Skip to content</a>
      <header style={isCompact ? { ...s.topbar, ...(isPhone ? s.topbarPhone : s.topbarTablet) } : s.topbar}>
        {isCompact && (
          <button
            ref={menuBtnRef}
            type="button"
            style={s.touchIconBtn}
            onClick={() => setDrawerOpen((v) => !v)}
            aria-label="Open navigation"
            aria-expanded={drawerOpen}
            aria-controls="mobile-nav-drawer"
          >
            <Icon icon={ICON.menu} size={20} />
          </button>
        )}
        <Link to={ROUTES.home} style={isPhone ? s.logoPhone : s.logo} aria-label="agent-orca home">
          <img src={logoUrl} alt="agent-orca logo" style={isPhone ? s.logoImgPhone : s.logoImg} />
        </Link>
        {!isPhone && version && <span style={s.version} data-testid="build-version">{version}</span>}
        <div style={isPhone ? { ...s.topbarRight, ...s.topbarRightPhone } : s.topbarRight}>
          <TenantSwitcher />
          {!isPhone && <WorkspaceSwitcher />}
          <button
            type="button"
            style={isCompact ? s.touchIconBtn : s.iconBtn}
            onClick={() => setTheme(toggleTheme())}
            aria-label={theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'}
            title={theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'}
          >
            <Icon icon={theme === 'dark' ? ICON.moon : ICON.sun} size={isCompact ? 18 : 16} />
          </button>
          <UserMenu touch={isCompact} version={isPhone ? version : ''} />
        </div>
      </header>
      {showStateBanner && canSeeSetupBanners(roles) && (
        <StateBanner isPhone={isPhone} onDismiss={() => setShowStateBanner(false)} />
      )}
      <div style={s.body}>
        {!isCompact && <Sidebar groups={sidebarGroups} />}
        <main id="main-content" tabIndex={-1} style={s.main}>
          <Outlet />
        </main>
      </div>
      {showBottomNav && <BottomNav items={bottomNavItems} />}
      {isCompact && drawerOpen && (
        <MobileNavDrawer
          groups={sidebarGroups}
          logoUrl={logoUrl}
          showWorkspaceSwitcher={isPhone}
          version={isPhone ? version : ''}
          onClose={() => setDrawerOpen(false)}
          returnFocusTo={menuBtnRef}
        />
      )}
    </div>
  )
}

const s: Record<string, CSSProperties> = {
  root: {
    display: 'flex', flexDirection: 'column', background: ds.bg, color: ds.textPrimary,
    fontFamily: 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif', overflow: 'hidden',
  },
  skip: {
    position: 'absolute', top: -40, left: 6, padding: '6px 10px', fontSize: 12, fontWeight: 600,
    color: ds.textPrimary, background: ds.surface, border: '1px solid var(--ds-border)', borderRadius: 4,
    zIndex: 100, transitionProperty: 'top', transitionDuration: '0.15s', transitionTimingFunction: 'ease',
  },
  topbar: {
    height: 52, background: ds.surface, borderBottom: '1px solid var(--ds-border)', display: 'flex',
    alignItems: 'center', padding: '0 20px', gap: 8, flexShrink: 0, zIndex: 10,
  },
  topbarPhone: {
    height: 'auto',
    minHeight: 'calc(52px + env(safe-area-inset-top, 0px))',
    padding: 'env(safe-area-inset-top, 0px) 12px 0',
    gap: 6,
  },
  topbarTablet: {
    height: 'auto',
    minHeight: 'calc(52px + env(safe-area-inset-top, 0px))',
    padding: 'env(safe-area-inset-top, 0px) 16px 0',
  },
  logo: { display: 'flex', alignItems: 'center', marginRight: 16 },
  logoPhone: { display: 'flex', alignItems: 'center', justifyContent: 'center', marginRight: 8, minWidth: 44, minHeight: 44 },
  // The logo is a wide PNG: size by height, keep its aspect ratio.
  logoImg: { height: 28, width: 'auto', flexShrink: 0, objectFit: 'contain' },
  logoImgPhone: { height: 26, width: 'auto', flexShrink: 0, objectFit: 'contain' },
  topbarRight: { marginLeft: 'auto', display: 'flex', alignItems: 'center', gap: 8 },
  topbarRightPhone: { flex: 1, minWidth: 0, justifyContent: 'flex-end' },
  version: {
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace', fontSize: 12, color: ds.textMuted,
    whiteSpace: 'nowrap', flexShrink: 0, marginLeft: -8, marginRight: 8,
  },
  drawerFooter: {
    padding: '10px 16px', borderTop: '1px solid var(--ds-border)', fontSize: 12, color: ds.textMuted,
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace', flexShrink: 0,
  },
  switcher: { display: 'flex', alignItems: 'center' },
  selectPhone: { width: '100%', minWidth: 0, height: 44, fontSize: 16 },
  select: {
    height: 32, borderRadius: 6, border: '1px solid var(--ds-border)', background: ds.bg,
    color: ds.textSecondary, fontSize: 12, padding: '0 8px',
  },
  srOnly: {
    position: 'absolute', width: 1, height: 1, overflow: 'hidden', clip: 'rect(0 0 0 0)', whiteSpace: 'nowrap',
  },
  iconBtn: {
    width: 32, height: 32, borderRadius: 6, display: 'flex', alignItems: 'center', justifyContent: 'center',
    cursor: 'pointer', color: ds.textSecondary, border: 'none', background: 'none',
    transitionProperty: 'background-color, color', transitionDuration: '0.15s', transitionTimingFunction: 'ease',
  },
  touchIconBtn: {
    width: 44, height: 44, minWidth: 44, minHeight: 44, borderRadius: 8, display: 'flex', alignItems: 'center',
    justifyContent: 'center', cursor: 'pointer', color: ds.textSecondary, border: 'none', background: 'none',
    flexShrink: 0,
    transitionProperty: 'background-color, color', transitionDuration: '0.15s', transitionTimingFunction: 'ease',
  },
  avatar: {
    width: 26, height: 26, borderRadius: '50%', background: 'rgba(59,130,246,.2)', color: ds.accent,
    display: 'flex', alignItems: 'center', justifyContent: 'center', fontSize: 12, fontWeight: 700,
  },
  menu: {
    position: 'absolute', right: 0, top: 38, minWidth: 220, background: ds.surface,
    border: '1px solid var(--ds-border)', borderRadius: 8, padding: 6, zIndex: 20,
    boxShadow: '0 8px 24px rgba(0,0,0,.3)',
  },
  menuNote: { padding: '6px 8px', fontSize: 12, color: ds.textMuted, lineHeight: 1.4 },
  menuItem: {
    display: 'block', padding: '7px 8px', borderRadius: 6, fontSize: 13, color: ds.textPrimary,
    textDecoration: 'none',
  },
  banner: {
    display: 'flex', alignItems: 'center', gap: 10, padding: '8px 20px', background: 'rgba(245,158,11,.10)',
    borderBottom: '1px solid var(--ds-border)', fontSize: 13, color: ds.warning, flexShrink: 0,
  },
  bannerPhone: {
    padding: '10px 12px', alignItems: 'flex-start', gap: 8, fontSize: 12,
  },
  bannerLink: { color: 'inherit', textDecoration: 'underline' },
  bannerDismiss: { background: 'transparent', border: 'none', color: 'inherit', cursor: 'pointer', flexShrink: 0 },
  bannerDismissPhone: {
    minWidth: 44, minHeight: 44, display: 'flex', alignItems: 'center', justifyContent: 'center',
    margin: '-8px -8px -8px 0',
  },
  body: { display: 'flex', flex: 1, overflow: 'hidden', minHeight: 0 },
  main: { flex: 1, overflow: 'hidden', display: 'flex', flexDirection: 'column', minWidth: 0 },
  // Slide-over drawer
  drawerScrim: {
    position: 'fixed', inset: 0, background: 'rgba(0,0,0,0.5)', zIndex: 50,
    display: 'flex', justifyContent: 'flex-start',
  },
  drawerPanel: {
    width: 'min(300px, 84vw)', maxWidth: '100%', height: '100%', background: ds.surface,
    borderRight: '1px solid var(--ds-border)', display: 'flex', flexDirection: 'column',
    paddingTop: 'env(safe-area-inset-top, 0px)', paddingBottom: 'env(safe-area-inset-bottom, 0px)',
    boxShadow: '4px 0 24px rgba(0,0,0,.35)', outline: 'none', overflow: 'hidden',
  },
  drawerHeader: {
    display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 12px 6px 16px',
    borderBottom: '1px solid var(--ds-border)', minHeight: 52, flexShrink: 0,
  },
  drawerLogo: { display: 'flex', alignItems: 'center', justifyContent: 'center', minWidth: 44, minHeight: 44 },
  drawerSwitcher: {
    padding: '10px 12px', borderBottom: '1px solid var(--ds-border)', flexShrink: 0,
  },
  drawerSidebar: {
    width: '100%', borderRight: 'none', flex: 1, padding: '10px 10px 16px',
  },
  // Bottom tab bar
  bottomNav: {
    display: 'flex', alignItems: 'stretch', justifyContent: 'space-around',
    minHeight: 'calc(56px + env(safe-area-inset-bottom, 0px))',
    paddingBottom: 'env(safe-area-inset-bottom, 0px)',
    background: ds.surface, borderTop: '1px solid var(--ds-border)', flexShrink: 0, zIndex: 20,
  },
  bottomTab: {
    flex: 1, minWidth: 0, minHeight: 44, display: 'flex', flexDirection: 'column',
    alignItems: 'center', justifyContent: 'center', gap: 3, padding: '6px 2px',
    textDecoration: 'none', color: ds.textSecondary, fontSize: 11, fontWeight: 500,
    borderTop: '2px solid transparent',
    transitionProperty: 'color, border-color', transitionDuration: '0.15s', transitionTimingFunction: 'ease',
  },
  bottomTabActive: {
    color: ds.accent, fontWeight: 600, borderTop: `2px solid ${ds.accent}`,
  },
  bottomTabIconWrap: {
    position: 'relative', display: 'inline-flex', alignItems: 'center', justifyContent: 'center',
  },
  bottomTabLabel: {
    lineHeight: 1.1, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis', maxWidth: '100%',
  },
  bottomBadge: {
    position: 'absolute', top: -6, right: -10, minWidth: 16, height: 16, padding: '0 4px',
    borderRadius: 8, background: ds.warning, color: '#111', fontSize: 10, fontWeight: 700,
    lineHeight: '16px', textAlign: 'center', fontVariantNumeric: 'tabular-nums',
  },
}
