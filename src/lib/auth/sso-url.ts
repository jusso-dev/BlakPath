import { BlockList, isIP } from 'node:net';
import { isProduction } from '@/lib/env';

/**
 * Outbound SSO endpoint URL validation (issuer, authorization_endpoint,
 * token_endpoint, jwks_uri).
 *
 * Refuses non-HTTPS schemes, credentials in userinfo, private/link-local/
 * metadata IP literals, and internal-only hostnames so a misconfigured binding
 * or tampered OIDC discovery document cannot steer server-side fetches to
 * internal networks or cloud metadata endpoints.
 *
 * Loopback HTTP (`localhost` / `127.0.0.1`) is tolerated outside production
 * only for local mock identity providers in development and automated tests.
 */

const BLOCKED_SUFFIXES = [
  'localhost',
  'local',
  'internal',
  'svc.cluster.local',
  'cluster.local',
];

const blockedIps = new BlockList();
blockedIps.addSubnet('0.0.0.0', 8, 'ipv4');
blockedIps.addSubnet('10.0.0.0', 8, 'ipv4');
blockedIps.addSubnet('100.64.0.0', 10, 'ipv4');
blockedIps.addSubnet('127.0.0.0', 8, 'ipv4');
blockedIps.addSubnet('169.254.0.0', 16, 'ipv4');
blockedIps.addSubnet('172.16.0.0', 12, 'ipv4');
blockedIps.addSubnet('192.168.0.0', 16, 'ipv4');
blockedIps.addSubnet('224.0.0.0', 4, 'ipv4');
blockedIps.addSubnet('240.0.0.0', 4, 'ipv4');
blockedIps.addSubnet('::', 96, 'ipv6');
blockedIps.addSubnet('64:ff9b::', 96, 'ipv6');
blockedIps.addSubnet('2002::', 16, 'ipv6');
blockedIps.addSubnet('fc00::', 7, 'ipv6');
blockedIps.addSubnet('fd00::', 8, 'ipv6');
blockedIps.addSubnet('fe80::', 10, 'ipv6');
blockedIps.addSubnet('fec0::', 10, 'ipv6');
blockedIps.addSubnet('ff00::', 8, 'ipv6');

const ENTRA_HOSTS = new Set([
  'login.microsoftonline.com',
  'login.microsoftonline.us',
  'login.chinacloudapi.cn',
  'login.microsoftonline.de',
]);

const MULTI_TENANT_ENTRA_SEGMENTS = new Set(['common', 'organizations', 'consumers']);

function normaliseHost(hostname: string): string {
  let host = hostname.trim().toLowerCase();
  if (host.startsWith('[') && host.endsWith(']')) host = host.slice(1, -1);
  while (host.endsWith('.')) host = host.slice(0, -1);
  return host;
}

function isBlockedIp(address: string): boolean {
  const family = isIP(address);
  if (family !== 4 && family !== 6) return true;
  return blockedIps.check(address, family === 4 ? 'ipv4' : 'ipv6');
}

function isBlockedHostname(host: string): boolean {
  return BLOCKED_SUFFIXES.some(
    (suffix) => host === suffix || host.endsWith(`.${suffix}`),
  );
}

/**
 * Validate an OIDC endpoint URL. Returns a reason string when rejected, or
 * `null` when allowed.
 */
export function ssoEndpointUrlIssue(
  raw: string,
  opts: { allowLoopbackHttp?: boolean } = {},
): string | null {
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    return 'SSO URL must be a valid HTTPS address.';
  }
  if (url.username !== '' || url.password !== '') {
    return 'SSO URL must be a public HTTPS address without credentials.';
  }
  const host = normaliseHost(url.hostname);
  if (!host) return 'SSO URL must be a public HTTPS address.';

  const allowLoopback = opts.allowLoopbackHttp ?? !isProduction();
  const isLoopback = host === 'localhost' || host === '127.0.0.1';
  if (
    allowLoopback &&
    isLoopback &&
    (url.protocol === 'http:' || url.protocol === 'https:')
  ) {
    return null;
  }

  if (url.protocol !== 'https:') {
    return 'SSO URL must use HTTPS.';
  }
  if (isIP(host)) {
    return isBlockedIp(host) ? 'SSO URL must be a public HTTPS address.' : null;
  }
  if (isBlockedHostname(host) || !host.includes('.')) {
    return 'SSO URL must be a public HTTPS address.';
  }
  return null;
}

/** Throws if an SSO issuer or discovery endpoint URL violates SSRF/HTTPS policy. */
export function assertSafeSsoUrl(
  raw: string,
  opts: { allowLoopbackHttp?: boolean } = {},
): void {
  const issue = ssoEndpointUrlIssue(raw, opts);
  if (issue) throw new Error(issue);
}

/**
 * True when an Entra issuer uses a multi-tenant template segment (`/common`,
 * `/organizations`, or `/consumers`) instead of a single tenant identifier.
 */
export function isMultiTenantEntraIssuer(raw: string): boolean {
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    return false;
  }
  const host = normaliseHost(url.hostname);
  if (!ENTRA_HOSTS.has(host)) return false;
  const firstSegment = url.pathname.split('/').find((part) => part.length > 0);
  return (
    firstSegment !== undefined &&
    MULTI_TENANT_ENTRA_SEGMENTS.has(firstSegment.toLowerCase())
  );
}
