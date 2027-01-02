import * as React from 'react';
import { Link as RouterLink, type LinkProps as RouterLinkProps } from 'react-router-dom';

export interface UrlObject {
  pathname?: string | null | undefined;
  query?:
    | Record<
        string,
        | string
        | number
        | boolean
        | readonly (string | number | boolean)[]
        | null
        | undefined
      >
    | string
    | null
    | undefined;
  hash?: string | null | undefined;
}

export type NextLinkHref = string | UrlObject;

export interface NextLinkProps extends Omit<RouterLinkProps, 'to' | 'href' | 'prefetch'> {
  href: NextLinkHref;
  /** Next.js-only prop, intentionally stripped in the SPA. */
  prefetch?: boolean | null | undefined;
  /** Next.js-only prop, intentionally stripped in the SPA. */
  shallow?: boolean | undefined;
  /** Next.js-only prop, intentionally stripped in the SPA. */
  scroll?: boolean | undefined;
  /** Next.js-only prop, intentionally stripped in the SPA. */
  locale?: string | false | undefined;
  /** Next.js-only prop, intentionally stripped in the SPA. */
  legacyBehavior?: boolean | undefined;
  /** Next.js-only prop, intentionally stripped in the SPA. */
  passHref?: boolean | undefined;
}

/** Convert a Next.js string or `{ pathname, query, hash }` href into a URL string. */
export function resolveHref(href: NextLinkHref): string {
  if (typeof href === 'string') return href;

  const pathname = href.pathname ?? '';
  let search = '';
  if (typeof href.query === 'string' && href.query.length > 0) {
    search = href.query.startsWith('?') ? href.query : `?${href.query}`;
  } else if (href.query && typeof href.query === 'object') {
    const params = new URLSearchParams();
    for (const [key, value] of Object.entries(href.query)) {
      if (value === null || value === undefined) continue;
      if (Array.isArray(value)) {
        for (const item of value) {
          params.append(key, String(item));
        }
      } else {
        params.set(key, String(value));
      }
    }
    const qs = params.toString();
    if (qs.length > 0) search = `?${qs}`;
  }

  let hash = '';
  if (typeof href.hash === 'string' && href.hash.length > 0) {
    hash = href.hash.startsWith('#') ? href.hash : `#${href.hash}`;
  }

  return `${pathname}${search}${hash}`;
}

function isExternalOrApiHref(to: string): boolean {
  return (
    to.startsWith('http://') ||
    to.startsWith('https://') ||
    to.startsWith('mailto:') ||
    to.startsWith('tel:') ||
    to.startsWith('/api/')
  );
}

/**
 * Drop-in `next/link` shim backed by `react-router-dom`'s `<Link>`.
 * Strips Next-only props (`prefetch`, `shallow`, `scroll`, `locale`, etc.)
 * and falls back to a native `<a>` for external or `/api/*` download URLs.
 */
const Link = React.forwardRef<HTMLAnchorElement, NextLinkProps>(function NextLink(
  {
    href,
    prefetch: _prefetch,
    shallow: _shallow,
    scroll: _scroll,
    locale: _locale,
    legacyBehavior: _legacyBehavior,
    passHref: _passHref,
    replace,
    ...rest
  },
  ref,
) {
  const to = resolveHref(href);

  if (isExternalOrApiHref(to)) {
    const {
      relative: _relative,
      preventScrollReset: _preventScrollReset,
      unstable_viewTransition: _vt,
      viewTransition: _viewTransition,
      state: _state,
      reloadDocument: _reloadDocument,
      discover: _discover,
      ...anchorProps
    } = rest as Record<string, unknown>;
    return (
      <a
        ref={ref}
        href={to}
        {...(anchorProps as React.AnchorHTMLAttributes<HTMLAnchorElement>)}
      />
    );
  }

  return <RouterLink ref={ref} to={to} replace={replace} {...rest} />;
});

Link.displayName = 'NextLink';

export default Link;
export { Link };
