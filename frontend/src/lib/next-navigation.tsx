import * as React from 'react';
import {
  useLocation,
  useNavigate,
  useParams as useRouterParams,
  useSearchParams as useRouterSearchParams,
} from 'react-router-dom';

/**
 * Registry of active page-data reload callbacks so `useRouter().refresh()`
 * works identically to Next.js App Router's `router.refresh()` in the SPA.
 *
 * Nested providers chain upward so calling `refresh()` inside a page reloads
 * both the active page and any enclosing layout shell that registered a loader.
 */
export interface PageRefreshContextValue {
  register: (callback: () => void) => () => void;
  refresh: () => void;
}

const noop = () => undefined;

export const PageRefreshContext = React.createContext<PageRefreshContextValue>({
  register: () => noop,
  refresh: noop,
});

export function PageRefreshProvider({
  children,
  onRefresh,
}: {
  children: React.ReactNode;
  onRefresh?: (() => void) | undefined;
}) {
  const parent = React.useContext(PageRefreshContext);
  const listenersRef = React.useRef<Set<() => void>>(new Set());
  const onRefreshRef = React.useRef(onRefresh);
  onRefreshRef.current = onRefresh;

  const register = React.useCallback((callback: () => void) => {
    listenersRef.current.add(callback);
    return () => {
      listenersRef.current.delete(callback);
    };
  }, []);

  const refresh = React.useCallback(() => {
    onRefreshRef.current?.();
    for (const listener of listenersRef.current) {
      listener();
    }
    parent.refresh();
  }, [parent]);

  const value = React.useMemo<PageRefreshContextValue>(
    () => ({ register, refresh }),
    [register, refresh],
  );

  return (
    <PageRefreshContext.Provider value={value}>{children}</PageRefreshContext.Provider>
  );
}

/** Access the active `PageRefreshContext` (`register` and `refresh`). */
export function usePageRefresh(): PageRefreshContextValue {
  return React.useContext(PageRefreshContext);
}

/** Register a reload callback for the lifetime of the calling component. */
export function useRegisterPageRefresh(callback: (() => void) | null | undefined): void {
  const { register } = usePageRefresh();
  const callbackRef = React.useRef(callback);
  callbackRef.current = callback;

  React.useEffect(() => {
    if (!callbackRef.current) return;
    return register(() => {
      callbackRef.current?.();
    });
  }, [register]);
}

export interface NextRouter {
  push: (href: string, options?: { scroll?: boolean }) => void;
  replace: (href: string, options?: { scroll?: boolean }) => void;
  back: () => void;
  forward: () => void;
  refresh: () => void;
  prefetch: (href: string) => void;
}

/**
 * Drop-in `next/navigation` `useRouter()` shim backed by React Router and
 * `PageRefreshContext`.
 */
export function useRouter(): NextRouter {
  const navigate = useNavigate();
  const { refresh } = usePageRefresh();

  return React.useMemo<NextRouter>(
    () => ({
      push(href: string) {
        if (href.startsWith('http://') || href.startsWith('https://')) {
          window.location.assign(href);
          return;
        }
        void navigate(href);
      },
      replace(href: string) {
        if (href.startsWith('http://') || href.startsWith('https://')) {
          window.location.replace(href);
          return;
        }
        void navigate(href, { replace: true });
      },
      back() {
        void navigate(-1);
      },
      forward() {
        void navigate(1);
      },
      refresh() {
        refresh();
      },
      prefetch() {
        // No-op in the SPA: avoids triggering audited page-data reads before navigation.
      },
    }),
    [navigate, refresh],
  );
}

/** Drop-in `next/navigation` `usePathname()` shim. */
export function usePathname(): string {
  return useLocation().pathname;
}

/** Drop-in `next/navigation` `useSearchParams()` shim. */
export function useSearchParams(): URLSearchParams {
  const [searchParams] = useRouterSearchParams();
  return searchParams;
}

/** Drop-in `next/navigation` `useParams()` shim. */
export function useParams<
  T extends Record<string, string | undefined> = Record<string, string | undefined>,
>(): Readonly<Partial<T>> {
  return useRouterParams() as Readonly<Partial<T>>;
}

export class RedirectError extends Error {
  readonly url: string;
  constructor(url: string) {
    super(`NEXT_REDIRECT:${url}`);
    this.name = 'RedirectError';
    this.url = url;
  }
}

/**
 * Drop-in `next/navigation` `redirect()` shim. Navigates in browser contexts
 * and throws a `RedirectError` to abort execution cleanly.
 */
export function redirect(url: string): never {
  if (typeof window !== 'undefined' && typeof window.location?.assign === 'function') {
    window.location.assign(url);
  }
  throw new RedirectError(url);
}
