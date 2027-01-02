import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { APP_IMAGE_REPOSITORY, WORKER_IMAGE_REPOSITORY } from '@/db/release-job';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const deployWorkflowPath = path.join(root, '.github/workflows/deploy.yml');
const deployScriptPath = path.join(root, 'scripts/eks-deploy.sh');

const APP_DIGEST = 'a'.repeat(64);
const WORKER_DIGEST = 'b'.repeat(64);
const APP_IMAGE = `${APP_IMAGE_REPOSITORY}@sha256:${APP_DIGEST}`;
const WORKER_IMAGE = `${WORKER_IMAGE_REPOSITORY}@sha256:${WORKER_DIGEST}`;
const RELEASE_ID = 'deadbee';

const DRY_RUN_ENV = {
  AWS_ACCOUNT_ID: '123456789012',
  S3_BUCKET_EVIDENCE: 'example-evidence',
  S3_BUCKET_QUARANTINE: 'example-quarantine',
  S3_BUCKET_AUDIT_ANCHORS: 'example-anchors',
  S3_KMS_KEY_ID: 'arn:aws:kms:ap-southeast-2:123456789012:key/example',
};

/**
 * Extracts a job block from a GitHub Actions workflow YAML file by job key.
 * Matches a 2-space-indented job key under `jobs:` until the next 2-space key
 * or EOF, keeping tests dependency-free without adding a YAML package.
 */
function extractJobBlock(workflow: string, jobId: string): string {
  const jobsIdx = workflow.search(/^jobs:\s*$/m);
  expect(jobsIdx, 'missing jobs: section').toBeGreaterThanOrEqual(0);
  const afterJobs = workflow.slice(jobsIdx);
  const startRe = new RegExp(`^  ${jobId}:\\s*$`, 'm');
  const startMatch = startRe.exec(afterJobs);
  expect(startMatch, `missing job "${jobId}"`).not.toBeNull();
  const start = startMatch?.index ?? 0;
  const rest = afterJobs.slice(start + (startMatch?.[0].length ?? 0));
  const nextJobMatch = /\n  [a-zA-Z0-9_-]+:\s*(?:\n|$)/.exec(rest);
  const end = nextJobMatch ? nextJobMatch.index : rest.length;
  return afterJobs.slice(start, start + (startMatch?.[0].length ?? 0) + end);
}

describe('continuous delivery pipeline (#57)', () => {
  const workflow = readFileSync(deployWorkflowPath, 'utf8');
  const script = readFileSync(deployScriptPath, 'utf8');

  it('declares OIDC and build provenance attestation permissions', () => {
    expect(workflow).toMatch(/^\s*id-token:\s*write\s*$/m);
    expect(workflow).toMatch(/^\s*attestations:\s*write\s*$/m);
    expect(workflow).toMatch(/^\s*contents:\s*read\s*$/m);
    expect(workflow).toMatch(/^\s*packages:\s*read\s*$/m);
  });

  it('contains zero static AWS keys, KUBECONFIG secrets, or CodeBuild references', () => {
    expect(workflow).not.toContain('AWS_ACCESS_KEY_ID');
    expect(workflow).not.toContain('AWS_SECRET_ACCESS_KEY');
    expect(workflow).not.toContain('secrets.KUBECONFIG');
    expect(workflow).not.toMatch(/codebuild/i);
  });

  it('triggers on semver release tags and manual workflow_dispatch with staging/production inputs', () => {
    expect(workflow).toMatch(/tags:\s*\n\s*-\s*['"]?v\*\.\*\.\*['"]?/);
    expect(workflow).toMatch(/^\s*workflow_dispatch:\s*$/m);
    expect(workflow).toMatch(/^\s*target_environment:\s*$/m);
    expect(workflow).toMatch(/^\s*release_id:\s*$/m);
    expect(workflow).toMatch(/^\s*image_digest:\s*$/m);
    expect(workflow).toMatch(/^\s*worker_image_digest:\s*$/m);
  });

  it('runs every job on GitHub-hosted ubuntu-latest runners', () => {
    const runners = [...workflow.matchAll(/^\s*runs-on:\s*(\S+)/gm)].map((m) => m[1]);
    expect(runners.length).toBeGreaterThanOrEqual(3);
    for (const runner of runners) {
      expect(runner).toBe('ubuntu-latest');
    }
  });

  it('builds, pushes via OIDC to ECR, and attests both web and worker image digests', () => {
    const buildJob = extractJobBlock(workflow, 'build-and-attest');
    expect(buildJob).toMatch(
      /uses:\s*aws-actions\/configure-aws-credentials@[0-9a-f]{40}/,
    );
    expect(buildJob).toContain('role-to-assume: ${{ vars.AWS_DEPLOY_ROLE_ARN }}');
    expect(buildJob).toContain('aws-region: ap-southeast-2');
    expect(buildJob).toMatch(/uses:\s*aws-actions\/amazon-ecr-login@[0-9a-f]{40}/);

    // Both Dockerfile targets built with SBOM and SLSA provenance
    expect(buildJob).toMatch(/target:\s*runner/);
    expect(buildJob).toMatch(/target:\s*worker/);
    expect(buildJob).toMatch(/sbom:\s*true/);
    expect(buildJob).toMatch(/provenance:\s*mode=max/);

    // actions/attest-build-provenance invoked for both app and worker digests
    const attestMatches = [
      ...buildJob.matchAll(/uses:\s*actions\/attest-build-provenance@[0-9a-f]{40}/g),
    ];
    expect(attestMatches.length).toBe(2);
    expect(buildJob).toContain('subject-name: ${{ env.IMAGE_REPOSITORY }}/app');
    expect(buildJob).toContain('subject-digest: ${{ steps.build_app.outputs.digest }}');
    expect(buildJob).toContain('subject-name: ${{ env.IMAGE_REPOSITORY }}/worker');
    expect(buildJob).toContain(
      'subject-digest: ${{ steps.build_worker.outputs.digest }}',
    );
  });

  it('defines staging and approval-gated production rollout jobs using OIDC kubeconfig', () => {
    const stagingJob = extractJobBlock(workflow, 'deploy-staging');
    const prodJob = extractJobBlock(workflow, 'deploy-production');

    expect(stagingJob).toMatch(/^\s*environment:\s*staging\s*$/m);
    expect(stagingJob).toMatch(/^\s*ENVIRONMENT:\s*staging\s*$/m);
    expect(stagingJob).toMatch(
      /uses:\s*aws-actions\/configure-aws-credentials@[0-9a-f]{40}/,
    );
    expect(stagingJob).toContain('aws eks update-kubeconfig');
    expect(stagingJob).toContain('EKS_CLUSTER_NAME');
    expect(stagingJob).toContain('bash scripts/eks-deploy.sh');

    expect(prodJob).toMatch(/^\s*environment:\s*production\s*$/m);
    expect(prodJob).toMatch(/^\s*ENVIRONMENT:\s*production\s*$/m);
    expect(prodJob).toMatch(/needs:\s*\[build-and-attest,\s*deploy-staging\]/);
    expect(prodJob).toMatch(
      /uses:\s*aws-actions\/configure-aws-credentials@[0-9a-f]{40}/,
    );
    expect(prodJob).toContain('aws eks update-kubeconfig');
    expect(prodJob).toContain('EKS_CLUSTER_NAME');
    expect(prodJob).toContain('bash scripts/eks-deploy.sh');
    expect(prodJob).toContain('GITHUB_STEP_SUMMARY');
  });

  it('hardens scripts/eks-deploy.sh with post-rollout smoke checks and automatic rollback', () => {
    expect(script).toContain('/api/ready');
    expect(script).toContain('/api/live');
    expect(script).toContain('/app/blakpath-worker --healthcheck');
    expect(script).toContain('SKIP_SMOKE');
    expect(script).toContain('rollout undo deployment/blakpath-app');
    expect(script).toContain('rollout undo deployment/blakpath-worker');

    const rolloutApply = script.indexOf(
      'kubectl apply -n "$namespace" -f - <<<"$rendered"',
    );
    const smokeCheckCall = script.indexOf('if ! run_smoke_checks; then');
    expect(rolloutApply).toBeGreaterThan(0);
    expect(smokeCheckCall).toBeGreaterThan(rolloutApply);
  });

  it.each(['staging', 'production'] as const)(
    'executes scripts/eks-deploy.sh with DRY_RUN=1 for %s overlay cleanly',
    (environment) => {
      const res = spawnSync('bash', [deployScriptPath], {
        cwd: root,
        encoding: 'utf8',
        env: {
          ...process.env,
          ...DRY_RUN_ENV,
          DRY_RUN: '1',
          ENVIRONMENT: environment,
          IMAGE: APP_IMAGE,
          WORKER_IMAGE: WORKER_IMAGE,
          RELEASE_ID,
        },
      });
      expect(res.status, `stderr:\n${res.stderr}\nstdout:\n${res.stdout}`).toBe(0);
      expect(res.stdout).toContain(`dry run ok (${environment})`);
    },
  );
});
