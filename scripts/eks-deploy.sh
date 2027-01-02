#!/usr/bin/env bash
# The single rollout path, per environment overlay (infra/k8s/overlays/<env>):
#   1. release gate: the release-check Job runs `node release-check.cjs` in the
#      candidate web and worker images with the environment ConfigMap, runtime
#      Secret and migrator URL;
#   2. the release-pinned migrate Job (blakpath-migrate-<RELEASE_ID>) runs
#      `node /app/migrate.cjs` from the app image digest;
#   3. web and worker roll out at the same digests.
# A failed or timed-out step stops the rollout; Deployments are not changed.
#
# Required:
#   IMAGE         app image pinned by digest (…/blakpath/app@sha256:…)
#   WORKER_IMAGE  worker image pinned by digest (…/blakpath/worker@sha256:…)
#   RELEASE_ID    git sha (7–40 hex chars), used as the migrate Job name suffix
#   AWS_ACCOUNT_ID, S3_BUCKET_EVIDENCE, S3_BUCKET_QUARANTINE,
#   S3_BUCKET_AUDIT_ANCHORS, S3_KMS_KEY_ID
#                 private CD values for the overlay tokens (docs/eks-runbook.md)
# Optional:
#   ENVIRONMENT   production (default, namespace blakpath) or staging
#                 (namespace blakpath-staging)
#   DRY_RUN=1     render and kustomize only; do not call kubectl apply
#   SKIP_SMOKE=1  skip post-rollout in-cluster smoke verification (off by default)
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

: "${IMAGE:?IMAGE is required (app image @sha256 digest)}"
: "${WORKER_IMAGE:?WORKER_IMAGE is required (worker image @sha256 digest)}"
: "${RELEASE_ID:?RELEASE_ID is required (git sha)}"
environment="${ENVIRONMENT:-production}"
case "$environment" in
  production) namespace=blakpath ;;
  staging) namespace=blakpath-staging ;;
  *)
    echo "ENVIRONMENT must be production or staging" >&2
    exit 1
    ;;
esac

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cp -R infra/k8s/. "$work/"
# Pins the overlay and its release-check to the digests, fills the overlay
# tokens from the environment, and renders migrate/. Refuses tags and
# missing values.
pnpm exec tsx scripts/render-release.ts "$work" "$environment"

migrate_job="blakpath-migrate-${RELEASE_ID}"
gate_job="blakpath-release-check"

migrate="$(kubectl kustomize "$work/migrate")"
if ! grep -Fq "image: ${IMAGE}" <<<"$migrate"; then
  echo "migrate job image is not the app release digest; rollout blocked" >&2
  exit 1
fi

gate="$(kubectl kustomize "$work/overlays/$environment/release-check")"
rendered="$(kubectl kustomize "$work/overlays/$environment")"
for manifest in gate rendered; do
  for image in "$IMAGE" "$WORKER_IMAGE"; do
    if ! grep -Fq "image: ${image}" <<<"${!manifest}"; then
      echo "refusing rollout: ${manifest} manifests do not pin ${image}" >&2
      exit 1
    fi
  done
done
for manifest in migrate gate rendered; do
  if grep -Eq '__[A-Z0-9_]+__|REPLACE_VIA_OVERLAY|placeholder\.invalid|:unset$' <<<"${!manifest}"; then
    echo "refusing rollout: ${manifest} manifests still hold a placeholder" >&2
    exit 1
  fi
  if grep -E '^  namespace: ' <<<"${!manifest}" | grep -qvFx "  namespace: ${namespace}"; then
    echo "refusing rollout: ${manifest} manifests are not all in ${namespace}" >&2
    exit 1
  fi
done

# Namespace, service accounts, config and secret sync go first so the gate can
# read the ConfigMap and the synced Secrets.
prereqs="$(node -e '
const docs = require("node:fs").readFileSync(0, "utf8").split(/^---$/m);
const early = (doc) =>
  /^kind: (Namespace|ServiceAccount|SecretStore|ExternalSecret)$/m.test(doc) ||
  (/^kind: ConfigMap$/m.test(doc) && /^  name: blakpath-config$/m.test(doc));
process.stdout.write(docs.filter(early).join("---"));
' <<<"$rendered")"

if [[ "${DRY_RUN:-}" == "1" ]]; then
  echo "dry run ok (${environment}): ${gate_job}, ${migrate_job} and deployments pin the release digests"
  exit 0
fi

if ! kubectl config current-context >/dev/null 2>&1; then
  echo "No Kubernetes context. Refusing to deploy." >&2
  exit 1
fi

# Wait for a Job to complete. Prints logs and exits non-zero on failure or timeout.
wait_for_job() {
  local name="$1" timeout="$2" label="$3"
  local deadline=$((SECONDS + timeout)) result=''
  while (( SECONDS < deadline )); do
    result="$(kubectl get job -n "$namespace" "$name" \
      -o jsonpath='{range .status.conditions[*]}{.type}={.status}{"\n"}{end}' 2>/dev/null || true)"
    if grep -q '^Complete=True' <<<"$result"; then
      return 0
    fi
    if grep -q '^Failed=True' <<<"$result"; then
      echo "${label} failed; rollout blocked, deployments were not changed" >&2
      kubectl logs -n "$namespace" "job/${name}" --all-containers --tail=200 >&2 || true
      exit 1
    fi
    sleep 3
  done
  echo "${label} did not finish; rollout blocked, deployments were not changed" >&2
  kubectl get pods -n "$namespace" -l "job-name=${name}" \
    -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.status.phase}{"\n"}{end}' >&2 || true
  kubectl logs -n "$namespace" "job/${name}" --all-containers --tail=200 >&2 || true
  exit 1
}

echo "Applying namespace, config, and secret sync before the release gate"
kubectl apply -f - <<<"$prereqs"

echo "Running ${gate_job} for ${RELEASE_ID}"
kubectl delete job -n "$namespace" "$gate_job" --ignore-not-found
kubectl apply -n "$namespace" -f - <<<"$gate"
wait_for_job "$gate_job" 180 'release:check'

echo "Release gate passed. Running ${migrate_job}"
kubectl apply -n "$namespace" -f - <<<"$migrate"
wait_for_job "$migrate_job" 900 'migrate job'

rollback_deployments() {
  local reason="$1"
  echo "Rollout failed (${reason}); automatically rolling back web and worker in ${namespace}" >&2
  kubectl -n "$namespace" rollout undo deployment/blakpath-app >&2 || true
  kubectl -n "$namespace" rollout undo deployment/blakpath-worker >&2 || true
  kubectl -n "$namespace" rollout status deployment/blakpath-app --timeout=300s >&2 || true
  kubectl -n "$namespace" rollout status deployment/blakpath-worker --timeout=300s >&2 || true
  exit 1
}

run_smoke_checks() {
  local service_url="http://blakpath-app.${namespace}.svc.cluster.local:3000"
  local attempt
  echo "Running post-rollout smoke verification in ${namespace}"
  for attempt in 1 2 3; do
    if kubectl -n "$namespace" exec deployment/blakpath-app -- \
      curl -fsS --max-time 10 "http://127.0.0.1:3000/api/live" >/dev/null \
      && (
        kubectl -n "$namespace" exec deployment/blakpath-app -- \
          curl -fsS --max-time 10 "${service_url}/api/ready" >/dev/null 2>&1 \
        || (
          kubectl -n "$namespace" exec deployment/blakpath-app -- \
            curl -fsS --max-time 10 "http://127.0.0.1:3000/api/ready" >/dev/null \
          && kubectl get --raw "/api/v1/namespaces/${namespace}/services/blakpath-app:3000/proxy/api/ready" >/dev/null
        )
      ) \
      && kubectl -n "$namespace" exec deployment/blakpath-worker -- \
        /app/blakpath-worker --healthcheck; then
      echo "Post-rollout smoke verification passed in ${namespace}"
      return 0
    fi
    echo "Smoke check attempt ${attempt}/3 failed; retrying in 5s" >&2
    sleep 5
  done
  return 1
}

echo "Migrations complete. Rolling web and worker"
kubectl apply -n "$namespace" -f - <<<"$rendered"
if ! kubectl -n "$namespace" rollout status deployment/blakpath-app --timeout=300s; then
  rollback_deployments "blakpath-app rollout timed out or failed"
fi
if ! kubectl -n "$namespace" rollout status deployment/blakpath-worker --timeout=300s; then
  rollback_deployments "blakpath-worker rollout timed out or failed"
fi

if [[ "${SKIP_SMOKE:-}" == "1" ]]; then
  echo "SKIP_SMOKE=1 set; skipping post-rollout smoke verification"
else
  if ! run_smoke_checks; then
    rollback_deployments "post-rollout smoke verification failed"
  fi
fi
