import { execFileSync, spawnSync } from 'node:child_process';
import {
  cpSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { afterEach, describe, expect, it } from 'vitest';
import { APP_IMAGE_REPOSITORY, WORKER_IMAGE_REPOSITORY } from '@/db/release-job';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const checkScript = path.join(root, 'scripts/check-k8s-overlays.mjs');
const renderScript = path.join(root, 'scripts/render-release.ts');
const tsxBin = path.join(root, 'node_modules/.bin/tsx');

const APP_DIGEST = 'a'.repeat(64);
const WORKER_DIGEST = 'b'.repeat(64);
const APP_IMAGE = `${APP_IMAGE_REPOSITORY}@sha256:${APP_DIGEST}`;
const WORKER_IMAGE = `${WORKER_IMAGE_REPOSITORY}@sha256:${WORKER_DIGEST}`;
const RELEASE_ID = 'deadbee';

const DEPLOY_ENV = {
  AWS_ACCOUNT_ID: '123456789012',
  S3_BUCKET_EVIDENCE: 'example-evidence',
  S3_BUCKET_QUARANTINE: 'example-quarantine',
  S3_BUCKET_AUDIT_ANCHORS: 'example-anchors',
  S3_KMS_KEY_ID: 'arn:aws:kms:ap-southeast-2:123456789012:key/example',
};

const PINNED_DIGEST_RE =
  /^[a-z0-9][a-z0-9._-]*(?::[0-9]+)?(?:\/[a-z0-9][a-z0-9._-]*)*(?::[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?@sha256:[a-f0-9]{64}$/;

const tempDirs: string[] = [];

function makeTempDir(prefix: string): string {
  const dir = mkdtempSync(path.join(tmpdir(), prefix));
  tempDirs.push(dir);
  return dir;
}

function makeFakeRepo(): string {
  const dir = makeTempDir('blakpath-k8s-repo-');
  cpSync(path.join(root, 'infra/k8s'), path.join(dir, 'infra/k8s'), { recursive: true });
  mkdirSync(path.join(dir, 'docs'), { recursive: true });
  cpSync(path.join(root, 'docs/eks-runbook.md'), path.join(dir, 'docs/eks-runbook.md'));
  return dir;
}

function runCheck(args: string[], cwd: string = root) {
  return spawnSync(process.execPath, [checkScript, ...args], {
    cwd,
    encoding: 'utf8',
  });
}

function kustomizeRenderer(): string[] | null {
  if (spawnSync('kustomize', ['version'], { encoding: 'utf8' }).status === 0) {
    return ['kustomize', 'build'];
  }
  if (spawnSync('kubectl', ['version', '--client'], { encoding: 'utf8' }).status === 0) {
    return ['kubectl', 'kustomize'];
  }
  return null;
}

function extractImages(yaml: string): string[] {
  const images: string[] = [];
  for (const line of yaml.split(/\r?\n/)) {
    if (/^\s*#/.test(line)) continue;
    const match = line.match(/^\s*(?:-\s+)?image:\s*(\S+)/);
    if (match?.[1]) {
      images.push(match[1].replace(/^['"]|['"]$/g, ''));
    }
  }
  return images;
}

afterEach(() => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop();
    if (dir) rmSync(dir, { recursive: true, force: true });
  }
});

describe('k8s image digest pinning (#51)', () => {
  it('passes strict digest/placeholder enforcement on committed infra/k8s/', () => {
    const res = runCheck(['--source']);
    expect(res.status, res.stderr).toBe(0);
    expect(res.stdout).toContain('kustomize overlays ok');
  });

  it.each([
    {
      label: 'floating latest tag in base deployment',
      relPath: 'infra/k8s/base/web-deployment.yaml',
      from: 'image: blakpath/app:unset',
      to: `image: blakpath/app:${'latest'}`,
      expectedImage: `blakpath/app:${'latest'}`,
    },
    {
      label: ':main in base job',
      relPath: 'infra/k8s/base/jobs/seed.yaml',
      from: 'image: blakpath/worker:unset',
      to: 'image: blakpath/worker:main',
      expectedImage: 'blakpath/worker:main',
    },
    {
      label: 'short sha tag :7350f7c in migrate template',
      relPath: 'infra/k8s/base/jobs/migrate.yaml',
      from: 'image: __IMAGE__',
      to: 'image: 959038055523.dkr.ecr.ap-southeast-2.amazonaws.com/blakpath/app:7350f7c',
      expectedImage:
        '959038055523.dkr.ecr.ap-southeast-2.amazonaws.com/blakpath/app:7350f7c',
    },
    {
      label: 'floating minor tag :1.4 in third-party base manifest',
      relPath: 'infra/k8s/base/clamav.yaml',
      from: 'image: clamav/clamav-debian:1.4_base@sha256:66ea2d47620f5458702e31d793999b8f05cdd93327336136c36ef6dc52483217',
      to: 'image: clamav/clamav-debian:1.4',
      expectedImage: 'clamav/clamav-debian:1.4',
    },
    {
      label: 'hardcoded mutable tag in cluster manifest',
      relPath: 'infra/k8s/cluster/unpinned-test.yaml',
      from: '',
      to: 'apiVersion: v1\nkind: Pod\nspec:\n  containers:\n    - name: helper\n      image: busybox:1.36\n',
      expectedImage: 'busybox:1.36',
    },
  ])(
    'fails check-k8s-overlays.mjs with exact file+image error for $label',
    ({ relPath, from, to, expectedImage }) => {
      const repo = makeFakeRepo();
      const target = path.join(repo, relPath);
      if (from) {
        const current = readFileSync(target, 'utf8');
        expect(current).toContain(from);
        writeFileSync(target, current.replace(from, to));
      } else {
        writeFileSync(target, to);
      }

      const res = runCheck(['--source'], repo);
      expect(res.status).toBe(1);
      expect(res.stderr).toContain(relPath);
      expect(res.stderr).toContain(expectedImage);
    },
  );

  it('fails check-k8s-overlays.mjs when an overlay kustomization hardcodes a mutable newTag', () => {
    const repo = makeFakeRepo();
    const relPath = 'infra/k8s/overlays/production/kustomization.yaml';
    const target = path.join(repo, relPath);
    const updated = readFileSync(target, 'utf8').replace(
      'newTag: __IMAGE_TAG__',
      'newTag: 7350f7c',
    );
    writeFileSync(target, updated);

    const res = runCheck(['--source'], repo);
    expect(res.status).toBe(1);
    expect(res.stderr).toContain(relPath);
    expect(res.stderr).toContain('7350f7c');
  });

  const renderCmd = kustomizeRenderer();

  it.each(['staging', 'production'] as const)(
    'render-release.ts pins one identical @sha256 digest across web, migrate, and release-check (%s)',
    (environment) => {
      const work = makeTempDir(`blakpath-release-${environment}-`);
      cpSync(path.join(root, 'infra/k8s'), work, { recursive: true });

      const rendered = spawnSync(tsxBin, [renderScript, work, environment], {
        cwd: root,
        encoding: 'utf8',
        env: {
          ...process.env,
          ...DEPLOY_ENV,
          IMAGE: APP_IMAGE,
          WORKER_IMAGE: WORKER_IMAGE,
          RELEASE_ID,
        },
      });
      expect(rendered.status, rendered.stderr).toBe(0);

      const overlayKust = readFileSync(
        path.join(work, 'overlays', environment, 'kustomization.yaml'),
        'utf8',
      );
      const gateKust = readFileSync(
        path.join(work, 'overlays', environment, 'release-check', 'kustomization.yaml'),
        'utf8',
      );
      const migrateJob = readFileSync(
        path.join(work, 'migrate', 'migrate-job.yaml'),
        'utf8',
      );

      for (const kust of [overlayKust, gateKust]) {
        expect(kust).toContain(`digest: sha256:${APP_DIGEST}`);
        expect(kust).toContain(`digest: sha256:${WORKER_DIGEST}`);
        expect(kust).not.toMatch(/\bnewTag\s*:/);
      }
      expect(migrateJob).toContain(`image: ${APP_IMAGE}`);

      if (renderCmd) {
        const [command = '', ...prefix] = renderCmd;
        const webAndWorkerYaml = execFileSync(
          command,
          [...prefix, path.join(work, 'overlays', environment)],
          { cwd: root, encoding: 'utf8' },
        );
        const gateYaml = execFileSync(
          command,
          [...prefix, path.join(work, 'overlays', environment, 'release-check')],
          { cwd: root, encoding: 'utf8' },
        );
        const migrateYaml = execFileSync(
          command,
          [...prefix, path.join(work, 'migrate')],
          { cwd: root, encoding: 'utf8' },
        );

        const webWorkerImages = extractImages(webAndWorkerYaml);
        const gateImages = extractImages(gateYaml);
        const migrateImages = extractImages(migrateYaml);

        expect(webWorkerImages).toContain(APP_IMAGE);
        expect(webWorkerImages).toContain(WORKER_IMAGE);
        expect(gateImages).toEqual([APP_IMAGE, WORKER_IMAGE]);
        expect(migrateImages).toEqual([APP_IMAGE]);

        // Every rendered container image across all three manifests is a pinned @sha256 digest.
        for (const img of [...webWorkerImages, ...gateImages, ...migrateImages]) {
          expect(img, `unpinned image in rendered ${environment} manifests`).toMatch(
            PINNED_DIGEST_RE,
          );
        }
      }
    },
  );

  it.each([
    {
      name: 'mutable floating app tag',
      appImage: `${APP_IMAGE_REPOSITORY}:${'latest'}`,
      workerImage: WORKER_IMAGE,
    },
    {
      name: 'mutable :main worker tag',
      appImage: APP_IMAGE,
      workerImage: `${WORKER_IMAGE_REPOSITORY}:main`,
    },
    {
      name: 'short git sha tag',
      appImage: `${APP_IMAGE_REPOSITORY}:7350f7c`,
      workerImage: WORKER_IMAGE,
    },
  ])('render-release.ts refuses $name', ({ appImage, workerImage }) => {
    const work = makeTempDir('blakpath-release-reject-');
    cpSync(path.join(root, 'infra/k8s'), work, { recursive: true });

    const res = spawnSync(tsxBin, [renderScript, work, 'production'], {
      cwd: root,
      encoding: 'utf8',
      env: {
        ...process.env,
        ...DEPLOY_ENV,
        IMAGE: appImage,
        WORKER_IMAGE: workerImage,
        RELEASE_ID,
      },
    });
    expect(res.status).not.toBe(0);
    expect(res.stderr).toMatch(/sha256 digest/i);
  });
});
