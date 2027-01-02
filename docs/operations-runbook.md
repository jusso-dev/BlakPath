# Operational alert runbook

All production logs are structured JSON and must remain in `ap-southeast-2`.
Alert routes are configured by `infra/aws/operational-alerts.example.yaml`.
Never paste applicant data, evidence content, bearer links or secrets into an
incident ticket. For severity classification (SEV1–SEV4), Notifiable Data
Breaches (Commonwealth Part IIIC, NSW/Qld MNDB, Vic OVIC) and cultural harm /
Elder notification procedures, follow
[`incident-response.md`](incident-response.md).

## `queue_job_exhausted`

1. Identify the queue and opaque job id from the log event. Do not inspect or
   export job payloads into third-party systems.
2. Check the named dependency and the immediately preceding retry logs.
3. For `malware-scan`, leave the object quarantined. Never mark evidence clean
   manually. Restoring ClamAV is enough while attempts remain: the job uses 24
   tries and a backoff capped at 10 minutes. Once attempts are exhausted the
   job is copied to `malware-scan-dlq` and the evidence sweep redrives it with
   a fresh job id (`evidence.scan_requeued`). Do not retry the old job id; BullMQ
   keeps it for 7 days. Confirm the dead-letter depth returns to zero.
4. For email/webhook/export, confirm whether the side effect happened before
   retrying. Processors are designed to be idempotent, but the operator must
   verify the external service response. A webhook marked `destination not allowed`
   or `endpoint secret unavailable` will not succeed on retry: correct the
   endpoint URL, or rotate the signing secret from the management API. The
   secret is shown once at creation and once at rotation. Do not copy it into
   the ticket.
   Exports recover on their own: the export maintenance sweep re-enqueues an
   export stuck `processing` for 15 minutes (a dead worker) and marks it
   `failed` after 3 interrupted attempts.
5. Record the remediation and confirm the queue’s failed count returns to its
   expected baseline.

### Webhook deliveries

- Webhook jobs retry on their own schedule (30s, 2m, 10m, 30m, 1h, 2h, 4h, 8h;
  nine attempts over ~16h), so a receiver outage of an hour or more does not
  lose events. Only after the last attempt is the delivery marked `failed`.
- A per-tenant `sweep` job on the `webhook` queue (every
  `WEBHOOK_SWEEP_INTERVAL_MS`, default 15 min) re-queues `pending` deliveries
  untouched for over 1h that have no live job, e.g. when Redis was unavailable
  at emit time. It shares the webhook worker, so it adds no DB pool slots.
- Once the receiver is healthy, a tenant admin (`tenant:configure`) may resend a
  `delivered` or `failed` delivery with
  `POST /api/webhooks/{endpointId}/deliveries/{deliveryId}/redeliver`. The
  request is audited as `integration.redelivery_requested`; a still-`pending`
  delivery is refused because it is already being retried.

### Case letters sent by email

- Sending saves the letter and its email together, with `awaiting_delivery` set in
  `correspondence_messages`. Only a completed delivery clears it. If Redis or the
  email provider is unavailable the letter still shows as sent, and its email waits.
- The per-tenant `sweep` job on the `reminder` queue (every
  `REMINDER_SWEEP_INTERVAL_MS`, default 15 min) queues any left waiting for more
  than 5 minutes and logs `queued letters left waiting`. A letter that failed all
  its attempts is tried again hourly until its link expires.
- Pause and link expiry are checked when the email is delivered. A letter on a
  paused case waits until the case resumes. One whose link has expired is never
  sent, so staff need to draft a new letter.
- An older worker drops these jobs without sending them. During a rollout the
  sweep queues them again. Before rolling back past this release, wait until the
  query below returns 0, and check it again afterwards: the older release does not
  deliver letters that are still waiting.

```sql
SELECT count(*) FROM correspondence_messages WHERE awaiting_delivery;
```

### Invitation emails

- A staff or form invitation keeps its sealed link on the row until its email is
  sent, so a pending invitation that still has `token_seal` has not been emailed.
- The same `reminder` sweep queues these after 5 minutes and logs
  `queued invitations left waiting`. One that failed all its attempts is tried
  again hourly until it expires.
- It skips cancelled and expired invitations, closed forms, forms the person has
  already opened, and forms on a case whose communications are paused.

## `audit_integrity_failure`

1. Treat this as a **SEV1** security incident and open the response workflow in
   [`incident-response.md`](incident-response.md). Preserve database snapshots
   and relevant logs (see the evidence preservation checklist in
   [`incident-response.md`](incident-response.md#7-evidence-preservation-checklist));
   do not edit, delete or “repair” audit rows.
2. Restrict administrative changes. `chain` is `tenant` or `platform`. A
   platform failure has a null organisation id; a tenant failure carries an
   opaque organisation id. Do not treat the platform chain as a tenant.
3. Compare the last trusted checkpoint and external signed anchors
   (`S3_BUCKET_AUDIT_ANCHORS`) with a restored backup in an isolated account and
   determine the first divergent event.
4. Escalate to the Platform Incident Lead, security owner, and affected
   organisation under [`incident-response.md`](incident-response.md) (including
   the 30-day NDB and cultural harm assessment where personal or CoA records may
   be affected). Resume normal operation only with documented approval.

## `evidence_quarantine_backlog`

The sweep logs `quarantinedCount`, `oldestQuarantinedAgeSeconds`, `dlqDepth`
and `redriven` for one organisation. Page when the oldest age stays at or above
30 minutes, or dead-letter depth stays above zero (`blakpath-oldest-quarantined-age`,
`blakpath-malware-scan-dlq`).

1. Confirm ClamAV is healthy and the worker is running. The sweep runs about
   every five minutes and re-queues quarantined evidence on its own.
2. Do not promote or download quarantined objects. Do not edit the row to
   `clean`.
3. After the scanner recovers, confirm new scan jobs finish `clean` or
   `infected` and the oldest age falls. A `pending` upload older than 24 hours
   is rejected as `expired:pending`; the applicant uploads again.

## `clamav_unavailable`

1. Confirm ClamAV task health, signatures, memory and network reachability.
2. Keep uploads enabled only if the quarantine backlog remains within capacity;
   no unscanned object may be promoted or downloaded.
3. Restore the scanner and watch BullMQ retries drain. Page if two consecutive
   five-minute periods report the signal.
4. The quarantine bucket expires objects after 2 days. An outage longer than
   that loses the affected uploads (records stay quarantined, never promoted);
   ask uploaders to re-submit rather than restoring objects from backup.

## `clamav_signature_age`

The worker logs this about every 15 minutes with `ageHours`. The alarm fires
when that value stays above 48.

1. Check the private mirror pod `blakpath-clamav-mirror` is Ready and that
   freshclam is still writing `/var/lib/clamav`. The scanner pods do not
   download from the public mirrors.
2. Do not restart the scanner to "force" an update unless freshclam is stuck.
   A reload with `ConcurrentDatabaseReload no` already blocks new scans on that
   pod; the other replica keeps serving. A restart drops a Ready endpoint.
3. Leave infected and unscanned objects in quarantine. Stale signatures are not
   a reason to mark evidence clean.
4. Confirm the next `clamav_signature_age` event is at or under 48 hours before
   closing the page.

## `readiness_dependency_down`

1. The load balancer should already have removed the affected web task because
   `/api/ready` returns 503. Liveness is `/api/live`, so the pod goes NotReady
   and is not restarted.
2. Check the coarse `database`, `redis` and `storage` statuses in the same event,
   then use the managed service’s own telemetry. Connection strings never belong
   in logs or tickets. Read `/api/health` from inside the VPC; the public edge
   refuses that report.
3. Restore the dependency, confirm `/api/live` remained healthy and `/api/ready`
   returns 200, then confirm the alarm returns to OK. Cached readiness can lag
   the recovery by about five seconds.

## Error page reference (`request error`)

Staff who hit the branded 500 page see a **Reference** to quote to support.

1. A numeric reference is the Next.js error `digest`. Search the structured logs
   for the `request error` event with that `digest`; it carries the route
   pattern (`routePath`, never the concrete URL), `routeType`, method and the
   correlation/request ids.
2. A reference starting `web-` was raised in the browser and has no server log
   line. Ask for the page and the time it happened instead.
3. A 403 ("Error 403") is an access decision, not an outage: it never produces a
   `request error` event. Check the person's role and membership instead.

## Backup or restore failure

Stop the drill or recovery, preserve its target, and do not promote a partial
restore. Confirm the source recovery point is immutable, open an incident under
[`incident-response.md`](incident-response.md), and repeat into a new isolated
target after correcting the fault. A restore is usable
only after sign-in, tenant records, evidence authorisation and every audit chain
have been verified. Re-establish the client key grant before reading tenant
ciphertext. If the key was deleted, AWS Backup copies of that ciphertext are not
readable ([`key-lifecycle.md`](key-lifecycle.md)).

### `blakpath-backup-job-failed`

`infra/aws/backup-plan.example.yaml` creates alarm `blakpath-backup-job-failed`.
It pages the on-call SNS topic when a backup job for the BlakPath vault fails,
is aborted, or expires. AWS Backup publishes those metrics only for a non-zero
count, so the alarm treats missing data as not breaching.

1. In `ap-southeast-2`, open the failed job. Record the resource ARN, job id and
   status. Do not copy object bodies, query results or applicant data into the
   ticket.
2. Leave the vault lock in place. Do not delete recovery points, shorten
   retention, or remove the lock to clear the alarm.
3. Common causes: the backup role cannot use the RDS or bucket CMK, bucket
   versioning is off, the database is already in another continuous backup plan,
   or the job overlapped an RDS maintenance window.
4. Fix the cause and wait for the next successful job. `list-protected-resources`
   must still include the RDS instance, the evidence bucket and the quarantine
   bucket. A protected resource appears only after a successful job.
5. Keep any restore isolated. Re-apply audited deletions that happened after the
   recovery point before anyone can use the restored data
   (`docs/offboarding.md`). Restored quarantine objects stay unscanned.

### Prove the alarm path

Deploy the stack first. Test-fire the alarm once, confirm the on-call channel
receives it, then reset the state. This checks the notification path. It does
not create a backup job.

```bash
aws cloudwatch set-alarm-state \
  --region ap-southeast-2 \
  --alarm-name blakpath-backup-job-failed \
  --state-value ALARM \
  --state-reason "BlakPath backup alarm test fire"
aws cloudwatch set-alarm-state \
  --region ap-southeast-2 \
  --alarm-name blakpath-backup-job-failed \
  --state-value OK \
  --state-reason "BlakPath backup alarm test fire reset"
```

### Confirm the vault after the first successful jobs

```bash
aws backup describe-backup-vault \
  --region ap-southeast-2 \
  --backup-vault-name blakpath-production
aws backup list-protected-resources --region ap-southeast-2
```

The vault lock is compliance mode, minimum 35 days and maximum 90 days. The
protected-resource list includes the RDS instance ARN and both bucket ARNs.

## Tenant key unavailable

1. Staff see a lock, not a generic 500. Public forms and verify pages say the
   encryption key is unavailable. They do not say the link or certificate is
   missing.
2. That tenant's jobs are delayed, not failed. Do not drain them by marking
   them complete, and do not copy plaintext out by another path.
3. If the client disabled the key or removed the grant, wait for them to
   restore it. The next health probe (within the data-key cache TTL) sets an
   `unavailable` row back to `active` and resumes paused jobs. `disabled` and
   `pending_deletion` stay off until an operator changes the status.
4. Other tenants keep running. A probe network error does not pause them.

## Distributed tracing (Go OTLP and AWS X-Ray)

Both `blakpath-server` and `blakpath-worker` emit lightweight, stdlib-only
OTLP/HTTP JSON traces (`POST /v1/traces`) with W3C Trace Context (`traceparent`)
propagation from `backend/internal/observability/otel.go`.

### Configuration

| Variable                             | Default                                         | Purpose                                                                                                                             |
| ------------------------------------ | ----------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| `OTEL_EXPORTER_OTLP_ENDPOINT`        | _(unset — no-op export)_                        | Collector base URL (for example `http://adot-collector.observability.svc.cluster.local:4318`). `/v1/traces` is appended if omitted. |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | _(falls back to `OTEL_EXPORTER_OTLP_ENDPOINT`)_ | Optional traces-specific override URL.                                                                                              |
| `OTEL_EXPORTER_OTLP_HEADERS`         | _(unset)_                                       | Optional comma-separated `key=value` headers sent with trace export requests. Never log or commit header values.                    |
| `OTEL_SERVICE_NAME`                  | `blakpath-server` / `blakpath-worker`           | Service resource name (`service.name`) reported on exported spans.                                                                  |
| `OTEL_TRACES_ENABLED`                | `true` (exports only when an endpoint is set)   | Set `false` or `0` to disable exporting while keeping local `traceparent` context propagation active.                               |

When `OTEL_EXPORTER_OTLP_ENDPOINT` is unset, both binaries run in zero-network
no-op export mode while still generating and propagating `traceId` values on
request contexts and structured JSON logs. When enabled, spans are queued on a
non-blocking bounded channel (capacity 512, flushed every 5s or 64 spans) so
collector slowness never blocks HTTP handlers or worker jobs, and remaining
spans are flushed on `SIGTERM`/`SIGINT` graceful shutdown.

### Strict PII-free attribute allowlist

Span attributes are enforced by an explicit allowlist in
`backend/internal/observability/otel.go`. Only these operational keys may leave
the process:

- `http.request.method`
- `http.route` (chi route pattern only; query strings are stripped and raw URLs are never recorded)
- `http.response.status_code`
- `blakpath.queue`
- `blakpath.task`
- `blakpath.outcome`
- `blakpath.service`
- `service.name`
- `deployment.environment`
- `error.type`

Any non-allowlisted key (including applicant names, emails, dates of birth,
phone numbers, bearer tokens, or evidence content/filenames) is stripped in the
Go tracer before export. As defence in depth,
`docker/otel-collector-config.yaml` also deletes sensitive attribute keys in its
`attributes/scrub` processor and locks production `awsxray` and `awsemf`
exporters to `region: ap-southeast-2`.

### Verifying traces in `ap-southeast-2` (ADOT + AWS X-Ray)

1. Confirm the in-cluster ADOT collector health extension responds on port
   `13133` from inside the VPC:

```bash
kubectl --context <eks-context> -n observability exec deploy/adot-collector -- \
  wget -qO- http://127.0.0.1:13133/
```

2. Query recent trace summaries in `ap-southeast-2` (never outside Sydney):

```bash
aws xray get-trace-summaries \
  --region ap-southeast-2 \
  --start-time "$(date -u -v-15M +%s)" \
  --end-time "$(date -u +%s)" \
  --filter-expression 'service("blakpath-server") OR service("blakpath-worker")'
```

3. Inspect one sampled trace (`aws xray batch-get-traces --region ap-southeast-2 --trace-ids <trace-id>`)
   and confirm:
   - HTTP spans use parameterised chi route names (e.g. `GET /api/applications/{id}`)
     and never concrete UUIDs or query strings.
   - Worker spans appear as `worker.<taskType>` with `blakpath.queue`,
     `blakpath.task`, and `blakpath.outcome`.
   - Zero applicant PII, email addresses, or evidence filenames/content appear
     in any segment annotation or metadata block.

## Vulnerability reports and incident escalation

Do not report a suspected vulnerability in a public issue, pull request,
discussion or this runbook. Do not paste personal information, evidence or
secrets into an operational ticket. Follow [`SECURITY.md`](../SECURITY.md) for
vulnerability disclosures and [`incident-response.md`](incident-response.md)
for security or privacy incident escalation, evidence preservation, and
Notifiable Data Breaches (NDB) response.
