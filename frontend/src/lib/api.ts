import { useCallback, useEffect, useRef, useState } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { signInPath } from '@/lib/auth/return-to';
import { usePageRefresh } from '@/lib/next-navigation';

export type ApiErrorKind =
  | 'unauthorized'
  | 'mfa_required'
  | 'forbidden'
  | 'not_found'
  | 'key_unavailable'
  | 'step_up_required'
  | 'organisation_unavailable'
  | 'server_error'
  | 'network_error';

export class ApiError extends Error {
  readonly status: number;
  readonly code?: string | undefined;
  readonly kind: ApiErrorKind;
  readonly data?: unknown;

  constructor(options: {
    message: string;
    status: number;
    kind: ApiErrorKind;
    code?: string | undefined;
    data?: unknown;
  }) {
    super(options.message);
    this.name = 'ApiError';
    this.status = options.status;
    this.kind = options.kind;
    this.code = options.code;
    this.data = options.data;
  }
}

interface ErrorPayload {
  code?: unknown;
  error?: unknown;
  message?: unknown;
  keyStatus?: unknown;
  status?: unknown;
  canSwitch?: unknown;
}

async function readErrorPayload(response: Response): Promise<ErrorPayload | null> {
  try {
    const body: unknown = await response.json();
    if (body && typeof body === 'object') return body as ErrorPayload;
    return null;
  } catch {
    return null;
  }
}

function messageFromPayload(payload: ErrorPayload | null, fallback: string): string {
  if (typeof payload?.error === 'string' && payload.error.trim().length > 0) {
    return payload.error;
  }
  if (typeof payload?.message === 'string' && payload.message.trim().length > 0) {
    return payload.message;
  }
  return fallback;
}

function codeFromPayload(payload: ErrorPayload | null): string | undefined {
  return typeof payload?.code === 'string' ? payload.code : undefined;
}

/**
 * Fetch a Go backend `/api/page-data/...` JSON payload with same-origin
 * session cookies and structured error classification.
 */
export async function fetchPageData<T>(path: string, signal?: AbortSignal): Promise<T> {
  let response: Response;
  try {
    response = await fetch(path, {
      method: 'GET',
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
      signal,
    });
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw err;
    }
    throw new ApiError({
      message: 'We could not reach the service. Check your connection and try again.',
      status: 0,
      kind: 'network_error',
    });
  }

  if (response.ok) {
    return (await response.json()) as T;
  }

  const payload = await readErrorPayload(response);
  const code = codeFromPayload(payload);
  const message = messageFromPayload(payload, `Request failed (${response.status})`);

  if (response.status === 401) {
    if (code === 'STEP_UP_REQUIRED' || code === 'REAUTH_FAILED') {
      throw new ApiError({
        message,
        status: 401,
        code,
        kind: 'step_up_required',
        data: payload,
      });
    }
    throw new ApiError({
      message,
      status: 401,
      code,
      kind: 'unauthorized',
      data: payload,
    });
  }

  if (response.status === 403) {
    if (code === 'STAFF_MFA_REQUIRED') {
      throw new ApiError({
        message,
        status: 403,
        code,
        kind: 'mfa_required',
        data: payload,
      });
    }
    if (code === 'ORGANISATION_UNAVAILABLE') {
      throw new ApiError({
        message,
        status: 403,
        code,
        kind: 'organisation_unavailable',
        data: payload,
      });
    }
    throw new ApiError({
      message,
      status: 403,
      code,
      kind: 'forbidden',
      data: payload,
    });
  }

  if (response.status === 404) {
    throw new ApiError({
      message,
      status: 404,
      code,
      kind: 'not_found',
      data: payload,
    });
  }

  if (response.status === 428) {
    throw new ApiError({
      message,
      status: 428,
      code: code ?? 'STEP_UP_REQUIRED',
      kind: 'step_up_required',
      data: payload,
    });
  }

  if (
    response.status === 423 ||
    (response.status === 503 &&
      (code === 'TENANT_KEY_UNAVAILABLE' ||
        payload?.keyStatus !== undefined ||
        code === undefined))
  ) {
    throw new ApiError({
      message,
      status: response.status,
      code: code ?? 'TENANT_KEY_UNAVAILABLE',
      kind: 'key_unavailable',
      data: payload,
    });
  }

  throw new ApiError({
    message,
    status: response.status,
    code,
    kind: 'server_error',
    data: payload,
  });
}

export interface UsePageDataOptions {
  /** Disable automatic navigation on 401, 403 STAFF_MFA_REQUIRED, or `{ redirect }`. */
  skipRedirect?: boolean;
  /** Optional explicit `returnTo` path for 401 sign-in redirects. */
  returnTo?: string;
}

export interface PageDataState<T> {
  data: T | null;
  loading: boolean;
  error: ApiError | null;
  reload: () => void;
}

function extractRedirect(data: unknown): string | null {
  if (!data || typeof data !== 'object') return null;
  const candidate = (data as { redirect?: unknown }).redirect;
  return typeof candidate === 'string' && candidate.startsWith('/') ? candidate : null;
}

/**
 * Fetches `/api/page-data/...` JSON for a route or layout, handles auth/MFA/
 * redirect responses consistently, and registers `reload()` into
 * `PageRefreshContext` so any child component calling `router.refresh()`
 * automatically re-fetches fresh data from the Go backend.
 */
export function usePageData<T>(
  apiPath: string | null,
  options?: UsePageDataOptions,
): PageDataState<T> {
  const location = useLocation();
  const navigate = useNavigate();
  const { register } = usePageRefresh();
  const [data, setData] = useState<T | null>(null);
  const [loading, setLoading] = useState<boolean>(apiPath !== null);
  const [error, setError] = useState<ApiError | null>(null);
  const [tick, setTick] = useState(0);
  const loadedPathRef = useRef<string | null>(null);

  const skipRedirect = options?.skipRedirect ?? false;
  const explicitReturnTo = options?.returnTo;

  const reload = useCallback(() => {
    setTick((n) => n + 1);
  }, []);

  useEffect(() => {
    return register(reload);
  }, [register, reload]);

  useEffect(() => {
    if (apiPath === null) {
      loadedPathRef.current = null;
      setLoading(false);
      return;
    }

    const controller = new AbortController();
    const isSamePathRefresh = loadedPathRef.current === apiPath;
    if (!isSamePathRefresh) {
      setLoading(true);
      setError(null);
    }

    void fetchPageData<T>(apiPath, controller.signal)
      .then((result) => {
        if (controller.signal.aborted) return;
        const redirectTarget = !skipRedirect ? extractRedirect(result) : null;
        if (redirectTarget) {
          void navigate(redirectTarget, { replace: true });
          return;
        }
        loadedPathRef.current = apiPath;
        setData(result);
        setError(null);
        setLoading(false);
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted) return;
        const apiError =
          err instanceof ApiError
            ? err
            : new ApiError({
                message: err instanceof Error ? err.message : 'Unexpected error',
                status: 0,
                kind: 'network_error',
              });

        if (!skipRedirect) {
          if (apiError.kind === 'unauthorized') {
            const currentPath =
              explicitReturnTo ?? `${location.pathname}${location.search}`;
            void navigate(signInPath(currentPath), { replace: true });
            return;
          }
          if (apiError.kind === 'mfa_required') {
            void navigate('/mfa/enrol', { replace: true });
            return;
          }
        }

        setError(apiError);
        setLoading(false);
      });

    return () => {
      controller.abort();
    };
  }, [
    apiPath,
    tick,
    skipRedirect,
    explicitReturnTo,
    location.pathname,
    location.search,
    navigate,
  ]);

  return { data, loading, error, reload };
}
