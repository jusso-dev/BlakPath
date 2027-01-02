import { readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..');

function read(path: string): string {
  return readFileSync(resolve(root, path), 'utf8');
}

type YamlObject = Record<string, unknown>;

const CFN_TAG_MAP: Record<string, string> = {
  '!Ref': 'Ref',
  '!GetAtt': 'Fn::GetAtt',
  '!Sub': 'Fn::Sub',
  '!Join': 'Fn::Join',
  '!Equals': 'Fn::Equals',
  '!Not': 'Fn::Not',
  '!And': 'Fn::And',
  '!Or': 'Fn::Or',
  '!If': 'Fn::If',
  '!Condition': 'Condition',
  '!FindInMap': 'Fn::FindInMap',
  '!Select': 'Fn::Select',
  '!Split': 'Fn::Split',
};

function stripComment(line: string): string {
  let inSingle = false;
  let inDouble = false;
  for (let i = 0; i < line.length; i += 1) {
    const ch = line[i];
    if (ch === "'" && !inDouble) {
      inSingle = !inSingle;
    } else if (ch === '"' && !inSingle && line[i - 1] !== '\\') {
      inDouble = !inDouble;
    } else if (ch === '#' && !inSingle && !inDouble) {
      if (i === 0 || /\s/.test(line[i - 1] ?? '')) {
        return line.slice(0, i).trimEnd();
      }
    }
  }
  return line.trimEnd();
}

function splitTopLevel(input: string, delimiter: string): string[] {
  const parts: string[] = [];
  let current = '';
  let depthSquare = 0;
  let depthCurly = 0;
  let inSingle = false;
  let inDouble = false;

  for (let i = 0; i < input.length; i += 1) {
    const ch = input[i] ?? '';
    if (ch === "'" && !inDouble) {
      inSingle = !inSingle;
      current += ch;
    } else if (ch === '"' && !inSingle && input[i - 1] !== '\\') {
      inDouble = !inDouble;
      current += ch;
    } else if (!inSingle && !inDouble) {
      if (ch === '[') depthSquare += 1;
      else if (ch === ']') depthSquare -= 1;
      else if (ch === '{') depthCurly += 1;
      else if (ch === '}') depthCurly -= 1;

      if (ch === delimiter && depthSquare === 0 && depthCurly === 0) {
        parts.push(current.trim());
        current = '';
        continue;
      }
      current += ch;
    } else {
      current += ch;
    }
  }
  if (current.trim().length > 0) {
    parts.push(current.trim());
  }
  return parts;
}

function findUnquotedColon(text: string): number {
  let inSingle = false;
  let inDouble = false;
  let depthSquare = 0;
  let depthCurly = 0;
  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i] ?? '';
    if (ch === "'" && !inDouble) inSingle = !inSingle;
    else if (ch === '"' && !inSingle && text[i - 1] !== '\\') inDouble = !inDouble;
    else if (!inSingle && !inDouble) {
      if (ch === '[') depthSquare += 1;
      else if (ch === ']') depthSquare -= 1;
      else if (ch === '{') depthCurly += 1;
      else if (ch === '}') depthCurly -= 1;
      else if (
        ch === ':' &&
        depthSquare === 0 &&
        depthCurly === 0 &&
        (i === text.length - 1 || /\s/.test(text[i + 1] ?? ''))
      ) {
        return i;
      }
    }
  }
  return -1;
}

function parseScalar(raw: string): unknown {
  const trimmed = raw.trim();
  if (trimmed === '') return '';

  const tagMatch = trimmed.match(/^(![A-Za-z0-9:_-]+)(?:\s+([\s\S]*))?$/);
  if (tagMatch?.[1]) {
    const tagKey = CFN_TAG_MAP[tagMatch[1]] ?? tagMatch[1];
    const rest = tagMatch[2]?.trim() ?? '';
    return { [tagKey]: rest ? parseScalar(rest) : '' };
  }

  if (trimmed.startsWith('[') && trimmed.endsWith(']')) {
    const inner = trimmed.slice(1, -1).trim();
    if (!inner) return [];
    return splitTopLevel(inner, ',').map((item) => parseScalar(item));
  }

  if (trimmed.startsWith('{') && trimmed.endsWith('}')) {
    const inner = trimmed.slice(1, -1).trim();
    if (!inner) return {};
    const obj: YamlObject = {};
    for (const pair of splitTopLevel(inner, ',')) {
      const idx = findUnquotedColon(pair);
      if (idx === -1) {
        throw new Error(`Invalid flow mapping entry: ${pair}`);
      }
      const key = String(parseScalar(pair.slice(0, idx)));
      const value = parseScalar(pair.slice(idx + 1));
      obj[key] = value;
    }
    return obj;
  }

  if (
    (trimmed.startsWith("'") && trimmed.endsWith("'")) ||
    (trimmed.startsWith('"') && trimmed.endsWith('"'))
  ) {
    if (trimmed.startsWith("'")) {
      return trimmed.slice(1, -1).replace(/''/g, "'");
    }
    return JSON.parse(trimmed) as string;
  }

  if (trimmed === 'true') return true;
  if (trimmed === 'false') return false;
  if (trimmed === 'null' || trimmed === '~') return null;
  if (/^-?\d+(\.\d+)?$/.test(trimmed)) return Number(trimmed);
  return trimmed;
}

type Line = { indent: number; content: string; raw: string };

/**
 * Self-contained YAML parser with CloudFormation short-form intrinsic tag
 * support (!Ref, !GetAtt, !Sub, !Join, !Equals, !Not, !And, !Or, etc.).
 */
function parseCloudFormationYaml(source: string): YamlObject {
  const rawLines = source.replace(/\r\n/g, '\n').split('\n');
  const lines: Line[] = [];

  for (const raw of rawLines) {
    const cleaned = stripComment(raw);
    if (cleaned.trim().length === 0) {
      lines.push({ indent: -1, content: '', raw });
      continue;
    }
    const indent = cleaned.length - cleaned.trimStart().length;
    lines.push({ indent, content: cleaned.trimStart(), raw });
  }

  function nextNonEmpty(start: number): number {
    let i = start;
    while (i < lines.length && lines[i]!.indent === -1) i += 1;
    return i;
  }

  function parseBlockScalar(
    startIndex: number,
    parentIndent: number,
    indicator: string,
  ): { value: string; nextIndex: number } {
    const folded = indicator.startsWith('>');
    const chompStrip = indicator.endsWith('-');
    const collected: string[] = [];
    let blockIndent: number | null = null;
    let i = startIndex;

    while (i < lines.length) {
      const raw = lines[i]!.raw;
      if (raw.trim().length === 0) {
        collected.push('');
        i += 1;
        continue;
      }
      const lineIndent = raw.length - raw.trimStart().length;
      if (lineIndent <= parentIndent) {
        break;
      }
      if (blockIndent === null) {
        blockIndent = lineIndent;
      }
      collected.push(raw.slice(Math.min(blockIndent, lineIndent)));
      i += 1;
    }

    while (collected.length > 0 && collected[collected.length - 1] === '') {
      collected.pop();
    }

    const joined = folded
      ? collected.join(' ').replace(/\s+/g, ' ').trim()
      : collected.join('\n');
    const value = chompStrip || folded ? joined : `${joined}\n`;
    return { value, nextIndex: i };
  }

  function consumeMultilineFlow(
    startIndex: number,
    initialText: string,
  ): { text: string; nextIndex: number } {
    let combined = initialText;
    let i = startIndex;

    const balanced = (text: string): boolean => {
      let sq = 0;
      let cu = 0;
      let inSingle = false;
      let inDouble = false;
      for (let k = 0; k < text.length; k += 1) {
        const ch = text[k] ?? '';
        if (ch === "'" && !inDouble) inSingle = !inSingle;
        else if (ch === '"' && !inSingle && text[k - 1] !== '\\') inDouble = !inDouble;
        else if (!inSingle && !inDouble) {
          if (ch === '[') sq += 1;
          else if (ch === ']') sq -= 1;
          else if (ch === '{') cu += 1;
          else if (ch === '}') cu -= 1;
        }
      }
      return sq === 0 && cu === 0;
    };

    while (!balanced(combined) && i < lines.length) {
      const line = lines[i]!;
      if (line.indent !== -1) {
        combined += ` ${line.content}`;
      }
      i += 1;
    }
    return { text: combined, nextIndex: i };
  }

  function parseValue(
    startIndex: number,
    minIndent: number,
  ): { value: unknown; nextIndex: number } {
    const idx = nextNonEmpty(startIndex);
    if (idx >= lines.length) return { value: null, nextIndex: idx };
    const line = lines[idx]!;
    if (line.indent < minIndent) return { value: null, nextIndex: idx };

    if (line.content === '-' || line.content.startsWith('- ')) {
      return parseSequence(idx, line.indent);
    }
    return parseMapping(idx, line.indent);
  }

  function parseSequence(
    startIndex: number,
    seqIndent: number,
  ): { value: unknown[]; nextIndex: number } {
    const result: unknown[] = [];
    let i = startIndex;

    while (i < lines.length) {
      i = nextNonEmpty(i);
      if (i >= lines.length) break;
      const line = lines[i]!;
      if (line.indent !== seqIndent) break;
      if (line.content !== '-' && !line.content.startsWith('- ')) break;

      const rest = line.content === '-' ? '' : line.content.slice(2).trimStart();
      if (rest === '') {
        const nested = parseValue(i + 1, seqIndent + 1);
        result.push(nested.value);
        i = nested.nextIndex;
        continue;
      }

      // Nested inline sequence `- - ...`
      if (rest.startsWith('- ')) {
        const innerIndent = line.indent + 2;
        const synthetic: Line = {
          indent: innerIndent,
          content: rest,
          raw: `${' '.repeat(innerIndent)}${rest}`,
        };
        const saved = lines[i]!;
        lines[i] = synthetic;
        const nested = parseSequence(i, innerIndent);
        lines[i] = saved;
        result.push(nested.value);
        i = nested.nextIndex;
        continue;
      }

      // Tag + block scalar or block node on next line (e.g., `- !Join`)
      const tagOnly = rest.match(/^(![A-Za-z0-9:_-]+)(?:\s+([|>][-+]?))?$/);
      if (tagOnly?.[1]) {
        const tagKey = CFN_TAG_MAP[tagOnly[1]] ?? tagOnly[1];
        if (tagOnly[2]) {
          const scalar = parseBlockScalar(i + 1, seqIndent, tagOnly[2]);
          result.push({ [tagKey]: scalar.value });
          i = scalar.nextIndex;
        } else {
          const nested = parseValue(i + 1, seqIndent + 1);
          result.push({ [tagKey]: nested.value });
          i = nested.nextIndex;
        }
        continue;
      }

      // Inline mapping inside sequence item (`- Key: Value`)
      const colonIdx = findUnquotedColon(rest);
      if (colonIdx !== -1 && !rest.startsWith('{') && !rest.startsWith('[')) {
        const itemIndent = line.indent + 2;
        const saved = lines[i]!;
        lines[i] = {
          indent: itemIndent,
          content: rest,
          raw: `${' '.repeat(itemIndent)}${rest}`,
        };
        const nested = parseMapping(i, itemIndent);
        lines[i] = saved;
        result.push(nested.value);
        i = nested.nextIndex;
        continue;
      }

      const flow = consumeMultilineFlow(i + 1, rest);
      result.push(parseScalar(flow.text));
      i = flow.nextIndex;
    }

    return { value: result, nextIndex: i };
  }

  function parseMapping(
    startIndex: number,
    mapIndent: number,
  ): { value: YamlObject; nextIndex: number } {
    const result: YamlObject = {};
    let i = startIndex;

    while (i < lines.length) {
      i = nextNonEmpty(i);
      if (i >= lines.length) break;
      const line = lines[i]!;
      if (line.indent !== mapIndent) break;
      if (line.content === '-' || line.content.startsWith('- ')) break;

      const colonIdx = findUnquotedColon(line.content);
      if (colonIdx === -1) {
        throw new Error(`Expected mapping key:value at line ${i + 1}: ${line.content}`);
      }

      const rawKey = line.content.slice(0, colonIdx).trim();
      const key = String(parseScalar(rawKey));
      const rest = line.content.slice(colonIdx + 1).trim();

      if (rest === '') {
        const nextIdx = nextNonEmpty(i + 1);
        if (nextIdx < lines.length && lines[nextIdx]!.indent > mapIndent) {
          const nested = parseValue(nextIdx, lines[nextIdx]!.indent);
          result[key] = nested.value;
          i = nested.nextIndex;
        } else if (
          nextIdx < lines.length &&
          lines[nextIdx]!.indent === mapIndent &&
          (lines[nextIdx]!.content === '-' || lines[nextIdx]!.content.startsWith('- '))
        ) {
          const nested = parseSequence(nextIdx, mapIndent);
          result[key] = nested.value;
          i = nested.nextIndex;
        } else {
          result[key] = null;
          i += 1;
        }
        continue;
      }

      if (/^[|>][-+]?$/.test(rest)) {
        const scalar = parseBlockScalar(i + 1, mapIndent, rest);
        result[key] = scalar.value;
        i = scalar.nextIndex;
        continue;
      }

      const tagBlock = rest.match(/^(![A-Za-z0-9:_-]+)(?:\s+([|>][-+]?))?$/);
      if (tagBlock?.[1]) {
        const tagKey = CFN_TAG_MAP[tagBlock[1]] ?? tagBlock[1];
        if (tagBlock[2]) {
          const scalar = parseBlockScalar(i + 1, mapIndent, tagBlock[2]);
          result[key] = { [tagKey]: scalar.value };
          i = scalar.nextIndex;
        } else {
          const nextIdx = nextNonEmpty(i + 1);
          const nested = parseValue(nextIdx, mapIndent + 1);
          result[key] = { [tagKey]: nested.value };
          i = nested.nextIndex;
        }
        continue;
      }

      const flow = consumeMultilineFlow(i + 1, rest);
      result[key] = parseScalar(flow.text);
      i = flow.nextIndex;
    }

    return { value: result, nextIndex: i };
  }

  const parsed = parseValue(0, 0).value;
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error('Expected top-level YAML mapping');
  }
  return parsed as YamlObject;
}

type CfnResource = {
  Type: string;
  Properties: YamlObject;
};

type CfnTemplate = {
  AWSTemplateFormatVersion?: string;
  Parameters?: Record<string, YamlObject>;
  Resources: Record<string, CfnResource>;
  Outputs?: Record<string, YamlObject>;
};

function loadCfn(path: string): CfnTemplate {
  return parseCloudFormationYaml(read(path)) as unknown as CfnTemplate;
}

function walkFiles(dir: string, out: string[] = []): string[] {
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry);
    const info = statSync(full);
    if (info.isDirectory()) {
      walkFiles(full, out);
    } else if (info.isFile()) {
      out.push(full);
    }
  }
  return out;
}

describe('AWS IaC templates (#62, #63, #64)', () => {
  describe('storage-and-registry.example.yaml (#62 drift closure)', () => {
    const template = loadCfn('infra/aws/storage-and-registry.example.yaml');
    const resources = template.Resources;

    it('creates dedicated rotating CMKs separate from the default EBS key', () => {
      expect(template.AWSTemplateFormatVersion).toBe('2010-09-09');

      for (const [keyName, aliasName, expectedAlias] of [
        [
          'AppSecretsKmsKey',
          'AppSecretsKmsAlias',
          'alias/blakpath-${Environment}-app-secrets',
        ],
        [
          'EvidenceDefaultKmsKey',
          'EvidenceDefaultKmsAlias',
          'alias/blakpath-${Environment}-evidence',
        ],
      ] as const) {
        const key = resources[keyName];
        const alias = resources[aliasName];
        expect(key?.Type, keyName).toBe('AWS::KMS::Key');
        expect(key?.Properties.EnableKeyRotation, keyName).toBe(true);
        expect(alias?.Type, aliasName).toBe('AWS::KMS::Alias');
        expect(alias?.Properties.AliasName).toEqual({ 'Fn::Sub': expectedAlias });
        expect(alias?.Properties.TargetKeyId).toEqual({ Ref: keyName });
      }

      expect(String(resources.AppSecretsKmsKey?.Properties.Description)).toContain(
        'alias/aws/ebs',
      );
    });

    it('configures AccessLogsBucket as private, encrypted, TLS-only, and expiring after 365 days', () => {
      const bucket = resources.AccessLogsBucket;
      expect(bucket?.Type).toBe('AWS::S3::Bucket');
      expect(bucket?.Properties.PublicAccessBlockConfiguration).toEqual({
        BlockPublicAcls: true,
        BlockPublicPolicy: true,
        IgnorePublicAcls: true,
        RestrictPublicBuckets: true,
      });
      expect(bucket?.Properties.BucketEncryption).toBeDefined();

      const rules = (bucket?.Properties.LifecycleConfiguration as { Rules: YamlObject[] })
        .Rules;
      expect(
        rules.some((r) => r.Status === 'Enabled' && r.ExpirationInDays === 365),
      ).toBe(true);

      const statements = (
        resources.AccessLogsBucketPolicy?.Properties.PolicyDocument as {
          Statement: YamlObject[];
        }
      ).Statement;
      expect(
        statements.some(
          (s) =>
            s.Effect === 'Deny' &&
            (s.Condition as YamlObject | undefined)?.Bool &&
            ((s.Condition as YamlObject).Bool as YamlObject)['aws:SecureTransport'] ===
              false,
        ),
      ).toBe(true);
    });

    it('hardens EvidenceBucket and QuarantineBucket with KMS, logging, policies, and matching lifecycle rules', () => {
      const evidenceLifecycle = JSON.parse(
        read('infra/aws/s3-lifecycle/evidence-bucket.json'),
      ) as {
        Rules: Array<{
          ID: string;
          Status: string;
          Filter: { Prefix?: string; Tag?: { Key: string; Value: string } };
          Expiration?: { Days?: number; ExpiredObjectDeleteMarker?: boolean };
          NoncurrentVersionExpiration?: { NoncurrentDays: number };
          AbortIncompleteMultipartUpload?: { DaysAfterInitiation: number };
        }>;
      };
      const quarantineLifecycle = JSON.parse(
        read('infra/aws/s3-lifecycle/quarantine-bucket.json'),
      ) as typeof evidenceLifecycle;

      const cases = [
        {
          bucketKey: 'EvidenceBucket',
          policyKey: 'EvidenceBucketPolicy',
          logPrefix: 'evidence/',
          expectedLifecycle: evidenceLifecycle.Rules,
        },
        {
          bucketKey: 'QuarantineBucket',
          policyKey: 'QuarantineBucketPolicy',
          logPrefix: 'quarantine/',
          expectedLifecycle: quarantineLifecycle.Rules,
        },
      ] as const;

      for (const tc of cases) {
        const bucket = resources[tc.bucketKey];
        expect(bucket?.Type, tc.bucketKey).toBe('AWS::S3::Bucket');
        expect(bucket?.Properties.PublicAccessBlockConfiguration, tc.bucketKey).toEqual({
          BlockPublicAcls: true,
          BlockPublicPolicy: true,
          IgnorePublicAcls: true,
          RestrictPublicBuckets: true,
        });
        expect(bucket?.Properties.VersioningConfiguration, tc.bucketKey).toEqual({
          Status: 'Enabled',
        });
        expect(bucket?.Properties.OwnershipControls, tc.bucketKey).toEqual({
          Rules: [{ ObjectOwnership: 'BucketOwnerEnforced' }],
        });
        expect(bucket?.Properties.LoggingConfiguration, tc.bucketKey).toEqual({
          DestinationBucketName: { Ref: 'AccessLogsBucket' },
          LogFilePrefix: tc.logPrefix,
        });

        const sseRules = (
          bucket?.Properties.BucketEncryption as {
            ServerSideEncryptionConfiguration: YamlObject[];
          }
        ).ServerSideEncryptionConfiguration;
        expect(sseRules[0]).toEqual({
          ServerSideEncryptionByDefault: {
            SSEAlgorithm: 'aws:kms',
            KMSMasterKeyID: { 'Fn::GetAtt': 'EvidenceDefaultKmsKey.Arn' },
          },
          BucketKeyEnabled: false,
        });

        const cfnRules = (
          bucket?.Properties.LifecycleConfiguration as { Rules: YamlObject[] }
        ).Rules;
        expect(cfnRules.length, tc.bucketKey).toBe(tc.expectedLifecycle.length);
        for (const expected of tc.expectedLifecycle) {
          const match = cfnRules.find((r) => r.Id === expected.ID);
          expect(match, `${tc.bucketKey}:${expected.ID}`).toBeDefined();
          expect(match?.Status).toBe(expected.Status);
          if (expected.Filter.Tag) {
            expect(match?.TagFilters).toEqual([expected.Filter.Tag]);
          }
          if (expected.Expiration?.Days !== undefined) {
            expect(match?.ExpirationInDays).toBe(expected.Expiration.Days);
          }
          if (expected.Expiration?.ExpiredObjectDeleteMarker !== undefined) {
            expect(match?.ExpiredObjectDeleteMarker).toBe(
              expected.Expiration.ExpiredObjectDeleteMarker,
            );
          }
          if (expected.NoncurrentVersionExpiration) {
            expect(match?.NoncurrentVersionExpiration).toEqual(
              expected.NoncurrentVersionExpiration,
            );
          }
          if (expected.AbortIncompleteMultipartUpload) {
            expect(match?.AbortIncompleteMultipartUpload).toEqual(
              expected.AbortIncompleteMultipartUpload,
            );
          }
        }

        const policyStatements = (
          resources[tc.policyKey]?.Properties.PolicyDocument as {
            Statement: YamlObject[];
          }
        ).Statement;
        const deniesTls = policyStatements.some(
          (s) =>
            s.Effect === 'Deny' &&
            ((s.Condition as YamlObject | undefined)?.Bool as YamlObject | undefined)?.[
              'aws:SecureTransport'
            ] === false,
        );
        const deniesNonKms = policyStatements.some(
          (s) =>
            s.Effect === 'Deny' &&
            s.Action === 's3:PutObject' &&
            (
              (s.Condition as YamlObject | undefined)?.StringNotEquals as
                YamlObject | undefined
            )?.['s3:x-amz-server-side-encryption'] === 'aws:kms',
        );
        const deniesMissingSse = policyStatements.some(
          (s) =>
            s.Effect === 'Deny' &&
            s.Action === 's3:PutObject' &&
            ((s.Condition as YamlObject | undefined)?.Null as YamlObject | undefined)?.[
              's3:x-amz-server-side-encryption'
            ] === true,
        );
        expect(deniesTls, tc.policyKey).toBe(true);
        expect(deniesNonKms, tc.policyKey).toBe(true);
        expect(deniesMissingSse, tc.policyKey).toBe(true);
      }
    });

    it('creates immutable, scan-on-push, KMS-encrypted ECR repositories with lifecycle retention', () => {
      for (const [logicalId, repoName] of [
        ['AppEcrRepository', 'blakpath/app'],
        ['WorkerEcrRepository', 'blakpath/worker'],
      ] as const) {
        const repo = resources[logicalId];
        expect(repo?.Type, logicalId).toBe('AWS::ECR::Repository');
        expect(repo?.Properties.RepositoryName).toBe(repoName);
        expect(repo?.Properties.ImageTagMutability).toBe('IMMUTABLE');
        expect(repo?.Properties.ImageScanningConfiguration).toEqual({
          ScanOnPush: true,
        });
        expect(repo?.Properties.EncryptionConfiguration).toEqual({
          EncryptionType: 'KMS',
          KmsKey: { 'Fn::GetAtt': 'AppSecretsKmsKey.Arn' },
        });

        const policyText = (
          repo?.Properties.LifecyclePolicy as { LifecyclePolicyText: string }
        ).LifecyclePolicyText;
        const lifecycle = JSON.parse(policyText) as {
          rules: Array<{
            selection: {
              tagStatus: string;
              countType: string;
              countUnit?: string;
              countNumber: number;
            };
            action: { type: string };
          }>;
        };
        expect(
          lifecycle.rules.some(
            (r) =>
              r.selection.tagStatus === 'untagged' &&
              r.selection.countType === 'sinceImagePushed' &&
              r.selection.countUnit === 'days' &&
              r.selection.countNumber === 14 &&
              r.action.type === 'expire',
          ),
        ).toBe(true);
        expect(
          lifecycle.rules.some(
            (r) =>
              r.selection.tagStatus === 'tagged' &&
              r.selection.countType === 'imageCountMoreThan' &&
              r.selection.countNumber === 30 &&
              r.action.type === 'expire',
          ),
        ).toBe(true);
      }
    });

    it('exports all resource IDs, names, and ARNs for Kustomize overlays', () => {
      for (const key of [
        'AppSecretsKmsKeyArn',
        'EvidenceDefaultKmsKeyId',
        'EvidenceDefaultKmsKeyArn',
        'EvidenceBucketName',
        'QuarantineBucketName',
        'AppEcrRepositoryUri',
        'WorkerEcrRepositoryUri',
        'EcrRegistry',
      ]) {
        expect(template.Outputs?.[key], key).toBeDefined();
      }
    });
  });

  describe('observability-dashboard.example.yaml (#63)', () => {
    const template = loadCfn('infra/aws/observability-dashboard.example.yaml');
    const resources = template.Resources;

    it('configures ApplicationLogGroup with KMS encryption and >= 90 day retention', () => {
      expect(template.AWSTemplateFormatVersion).toBe('2010-09-09');
      const logGroup = resources.ApplicationLogGroup;
      expect(logGroup?.Type).toBe('AWS::Logs::LogGroup');
      expect(logGroup?.Properties.LogGroupName).toEqual({
        'Fn::Sub': '/aws/eks/${ClusterName}/${Environment}/application',
      });
      expect(logGroup?.Properties.KmsKeyId).toEqual({ Ref: 'LogKmsKeyArn' });
      expect(logGroup?.Properties.RetentionInDays).toEqual({ Ref: 'LogRetentionInDays' });

      const retentionParam = template.Parameters?.LogRetentionInDays;
      expect(retentionParam?.Default).toBe(365);
      const allowed = retentionParam?.AllowedValues as number[];
      expect(Math.min(...allowed)).toBeGreaterThanOrEqual(90);
    });

    it('renders a valid JSON dashboard matching backend EMF and operational-alerts metrics', () => {
      const metricsGo = read('backend/internal/observability/metrics.go');
      const processorsGo = read('backend/internal/worker/processors.go');
      const alertsTemplate = loadCfn('infra/aws/operational-alerts.example.yaml');

      expect(metricsGo).toContain('defaultNamespace  = "BlakPath"');
      expect(processorsGo).toContain('WorkerJobDurationMs');
      expect(processorsGo).toContain('WorkerJobsProcessed');
      expect(processorsGo).toContain('WorkerJobsFailed');

      const dashboard = resources.ObservabilityDashboard;
      expect(dashboard?.Type).toBe('AWS::CloudWatch::Dashboard');
      expect(dashboard?.Properties.DashboardName).toEqual({
        'Fn::Sub': 'BlakPath-${Environment}-Overview',
      });

      const rawBody = (dashboard?.Properties.DashboardBody as { 'Fn::Sub': string })[
        'Fn::Sub'
      ];
      const rendered = rawBody
        .replaceAll('${AWS::Region}', 'ap-southeast-2')
        .replaceAll('${Environment}', 'production');
      const parsed = JSON.parse(rendered) as {
        widgets: Array<{
          type: string;
          properties: { title: string; metrics: unknown[] };
        }>;
      };
      expect(parsed.widgets.length).toBeGreaterThanOrEqual(6);

      const serialized = JSON.stringify(parsed);
      // HTTP RED metrics (derived from middleware.go http_request logs)
      for (const metric of ['HttpRequests', 'Http5xxErrors', 'HttpRequestDurationMs']) {
        expect(serialized, metric).toContain(metric);
      }
      expect(serialized).toContain('"stat":"p95"');

      // Worker EMF metrics emitted in namespace BlakPath by backend/internal/worker/processors.go
      for (const metric of [
        'WorkerJobsProcessed',
        'WorkerJobsRetried',
        'WorkerJobsFailed',
        'WorkerJobDurationMs',
      ]) {
        expect(serialized, metric).toContain(metric);
      }

      // Operational-alerts metrics emitted in namespace BlakPath/Operations
      const alertMetrics = [
        'OldestQuarantinedAgeSeconds',
        'QuarantinedEvidenceCount',
        'MalwareScanDlqDepth',
        'ClamAvSignatureAgeHours',
        'KeyHealthStateChanges',
      ];
      const alertsText = JSON.stringify(alertsTemplate.Resources);
      for (const metric of alertMetrics) {
        expect(alertsText, `operational-alerts:${metric}`).toContain(metric);
        expect(serialized, `dashboard:${metric}`).toContain(metric);
      }
    });

    it('creates a 5-minute Synthetics canary probing /api/ready and /sign-in with 2-failure alarm', () => {
      const bucket = resources.CanaryArtifactsBucket;
      expect(bucket?.Type).toBe('AWS::S3::Bucket');
      expect(bucket?.Properties.PublicAccessBlockConfiguration).toEqual({
        BlockPublicAcls: true,
        BlockPublicPolicy: true,
        IgnorePublicAcls: true,
        RestrictPublicBuckets: true,
      });
      const rules = (bucket?.Properties.LifecycleConfiguration as { Rules: YamlObject[] })
        .Rules;
      expect(rules.some((r) => r.ExpirationInDays === 30 && r.Status === 'Enabled')).toBe(
        true,
      );

      const canary = resources.ReadyCanary;
      expect(canary?.Type).toBe('AWS::Synthetics::Canary');
      expect((canary?.Properties.Schedule as YamlObject).Expression).toBe(
        'rate(5 minutes)',
      );
      const script = (canary?.Properties.Code as { Script: string }).Script;
      expect(script).toContain('/api/ready');
      expect(script).toContain('/sign-in');
      expect(script).toContain('statusCode !== 200');

      const alarm = resources.ReadyCanaryAlarm;
      expect(alarm?.Type).toBe('AWS::CloudWatch::Alarm');
      expect(alarm?.Properties.Namespace).toBe('CloudWatchSynthetics');
      expect(alarm?.Properties.MetricName).toBe('SuccessPercent');
      expect(alarm?.Properties.EvaluationPeriods).toBe(2);
      expect(alarm?.Properties.DatapointsToAlarm).toBe(2);
      expect(alarm?.Properties.Threshold).toBe(100);
      expect(alarm?.Properties.ComparisonOperator).toBe('LessThanThreshold');
      expect(alarm?.Properties.AlarmActions).toEqual([{ Ref: 'OnCallTopicArn' }]);
    });
  });

  describe('vpc-endpoints.example.yaml (#64)', () => {
    const raw = read('infra/aws/vpc-endpoints.example.yaml');
    const template = loadCfn('infra/aws/vpc-endpoints.example.yaml');
    const resources = template.Resources;

    it('creates the S3 Gateway endpoint and all required PrivateDnsEnabled Interface endpoints', () => {
      expect(template.AWSTemplateFormatVersion).toBe('2010-09-09');

      const endpoints = Object.values(resources).filter(
        (r) => r.Type === 'AWS::EC2::VPCEndpoint',
      );
      const s3 = endpoints.find(
        (e) =>
          e.Properties.VpcEndpointType === 'Gateway' &&
          (e.Properties.ServiceName as { 'Fn::Sub': string })['Fn::Sub'] ===
            'com.amazonaws.${AWS::Region}.s3',
      );
      expect(s3).toBeDefined();
      expect(s3?.Properties.RouteTableIds).toEqual({ Ref: 'PrivateRouteTableIds' });

      const requiredInterfaces = [
        'kms',
        'secretsmanager',
        'ecr.api',
        'ecr.dkr',
        'logs',
        'sts',
        'email-smtp',
      ];
      for (const service of requiredInterfaces) {
        const ep = endpoints.find(
          (e) =>
            e.Properties.VpcEndpointType === 'Interface' &&
            (e.Properties.ServiceName as { 'Fn::Sub': string })['Fn::Sub'] ===
              `com.amazonaws.\${AWS::Region}.${service}`,
        );
        expect(ep, service).toBeDefined();
        expect(ep?.Properties.PrivateDnsEnabled, service).toBe(true);
        expect(ep?.Properties.SecurityGroupIds, service).toEqual([
          { Ref: 'VpcEndpointsSecurityGroup' },
        ]);
      }
    });

    it('restricts VpcEndpointsSecurityGroup ingress to TCP 443 from PodSecurityGroupId with zero 0.0.0.0/0', () => {
      const sg = resources.VpcEndpointsSecurityGroup;
      expect(sg?.Type).toBe('AWS::EC2::SecurityGroup');
      expect(sg?.Properties.SecurityGroupIngress).toEqual([
        {
          IpProtocol: 'tcp',
          FromPort: 443,
          ToPort: 443,
          SourceSecurityGroupId: { Ref: 'PodSecurityGroupId' },
          Description: 'HTTPS from BlakPath EKS pod security group',
        },
      ]);
      expect(raw).not.toContain('0.0.0.0/0');
      expect(raw).not.toContain('::/0');
    });
  });

  describe('existing companion templates', () => {
    it('keeps eks-api-endpoint.example.yaml private only', () => {
      const endpoint = parseCloudFormationYaml(
        read('infra/aws/eks-api-endpoint.example.yaml'),
      );
      expect(endpoint.resourcesVpcConfig).toEqual({
        endpointPublicAccess: false,
        endpointPrivateAccess: true,
      });
    });

    it('defines SES ConfigurationSet and SNS EventDestination in ses-sending.example.yaml', () => {
      const ses = loadCfn('infra/aws/ses-sending.example.yaml');
      const configSet = Object.values(ses.Resources).find(
        (r) => r.Type === 'AWS::SES::ConfigurationSet',
      );
      const eventDest = Object.values(ses.Resources).find(
        (r) => r.Type === 'AWS::SES::ConfigurationSetEventDestination',
      );
      expect(configSet).toBeDefined();
      expect(eventDest).toBeDefined();

      const dest = eventDest?.Properties.EventDestination as YamlObject;
      expect(dest.Enabled).toBe(true);
      expect(dest.MatchingEventTypes).toEqual(['BOUNCE', 'COMPLAINT']);
      expect(dest.SnsDestination).toBeDefined();
    });

    it('maps key_health_state_change and clamav_signature_age in operational-alerts.example.yaml', () => {
      const alerts = loadCfn('infra/aws/operational-alerts.example.yaml');
      const filters = Object.values(alerts.Resources).filter(
        (r) => r.Type === 'AWS::Logs::MetricFilter',
      );
      expect(
        filters.some((f) =>
          String(f.Properties.FilterPattern).includes('key_health_state_change'),
        ),
      ).toBe(true);
      expect(
        filters.some((f) =>
          String(f.Properties.FilterPattern).includes('clamav_signature_age'),
        ),
      ).toBe(true);
    });
  });

  describe('global infra/aws safety guardrails', () => {
    it('contains zero AWS::CodeBuild or AWS::CodePipeline resources anywhere in infra/aws/', () => {
      const awsFiles = walkFiles(resolve(root, 'infra/aws'));
      expect(awsFiles.length).toBeGreaterThan(0);

      for (const file of awsFiles) {
        const text = readFileSync(file, 'utf8');
        const rel = relative(root, file);
        expect(text, rel).not.toMatch(/AWS::CodeBuild/i);
        expect(text, rel).not.toMatch(/AWS::CodePipeline/i);
      }
    });
  });
});
