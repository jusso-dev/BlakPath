import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..');

function read(relativePath: string): string {
  return readFileSync(resolve(root, relativePath), 'utf8');
}

describe('production Go web and worker runtime (#71)', () => {
  const dockerfile = read('Dockerfile');
  const workerDeployment = read('infra/k8s/base/worker-deployment.yaml');
  const autoscaling = read('infra/k8s/base/autoscaling.yaml');
  const securityWorkflow = read('.github/workflows/security.yml');
  const ciWorkflow = read('.github/workflows/ci.yml');

  it('builds the worker image from the minimal runtime stage with no dev tooling', () => {
    const workerStage = dockerfile.slice(dockerfile.indexOf('FROM runtime AS worker'));
    expect(workerStage).toContain('blakpath-worker');
    expect(workerStage).toContain('ENTRYPOINT ["/sbin/tini", "--"]');
    expect(workerStage).toContain('CMD ["/app/blakpath-worker"]');
    expect(workerStage).toContain('CMD ["/app/blakpath-worker", "--healthcheck"]');
    expect(workerStage).not.toContain('pnpm install');
    expect(workerStage).not.toContain('worker/index.ts');
    expect(workerStage).not.toContain('tsx');
  });

  it('keeps worker probes, PDB, and direct tini signal delivery in Kubernetes manifests', () => {
    // Do not override ENTRYPOINT with pnpm/tsx so SIGTERM reaches blakpath-worker via tini.
    expect(workerDeployment).not.toContain('pnpm');
    expect(workerDeployment).not.toContain('tsx');
    expect(workerDeployment).toContain('startupProbe:');
    expect(workerDeployment).toContain('livenessProbe:');
    expect(workerDeployment).toContain("['/app/blakpath-worker', '--healthcheck']");
    expect(workerDeployment).toContain('WORKER_HEARTBEAT_FILE');

    expect(autoscaling).toContain('name: blakpath-worker');
    expect(autoscaling).toContain('app.kubernetes.io/name: blakpath-worker');
  });

  it('scans both web and worker images in security CI and tests Go/Vite in CI', () => {
    expect(securityWorkflow).toContain('target: runner');
    expect(securityWorkflow).toContain('target: worker');
    expect(securityWorkflow).toContain('image-ref: blakpath:ci');
    expect(securityWorkflow).toContain('image-ref: blakpath-worker:ci');

    expect(ciWorkflow).toContain('go test -race -count=1 ./...');
    expect(ciWorkflow).toContain('working-directory: frontend');
  });
});
