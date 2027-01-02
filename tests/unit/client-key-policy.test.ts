import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import {
  buildClientKeyPolicy,
  CLIENT_KEY_CRYPTO_ACTIONS,
  CLIENT_KEY_DESCRIBE_ACTION,
} from '@/lib/encryption/client-key-policy';

const ORG = '018f0000-0000-7000-8000-000000000002';
const ACCOUNT = '111122223333';
const ROLE = 'arn:aws:iam::111122223333:role/blakpath-worker';

describe('client key policy', () => {
  it('limits direct calls via aws:PrincipalAccount and scopes S3 SSE-KMS to the tenant prefix', () => {
    const policy = buildClientKeyPolicy({
      organisationId: ORG,
      workloadRoleArns: [ROLE],
      blakPathAccountId: ACCOUNT,
      adminRootArn: `arn:aws:iam::${ACCOUNT}:root`,
    });
    const crypto = policy.Statement.find(
      (statement) => statement.Sid === 'BlakPathEnvelope',
    );
    const describe = policy.Statement.find(
      (statement) => statement.Sid === 'BlakPathDescribe',
    );
    const objectSse = policy.Statement.find(
      (statement) => statement.Sid === 'BlakPathObjectSse',
    );
    expect(crypto?.Action).toEqual([...CLIENT_KEY_CRYPTO_ACTIONS]);
    expect(crypto?.Condition?.StringEquals?.['kms:EncryptionContext:org_id']).toBe(ORG);
    expect(crypto?.Condition?.StringEquals?.['aws:PrincipalAccount']).toBe(ACCOUNT);
    expect(crypto?.Condition?.StringEquals).not.toHaveProperty('aws:SourceAccount');
    expect(crypto?.Condition?.StringEquals).not.toHaveProperty('kms:ViaService');

    expect(describe?.Action).toBe(CLIENT_KEY_DESCRIBE_ACTION);
    expect(describe?.Condition?.StringEquals?.['aws:PrincipalAccount']).toBe(ACCOUNT);
    expect(describe?.Condition?.StringEquals).not.toHaveProperty('aws:SourceAccount');
    expect(describe?.Condition?.StringEquals).not.toHaveProperty(
      'kms:EncryptionContext:org_id',
    );

    expect(objectSse?.Action).toEqual([...CLIENT_KEY_CRYPTO_ACTIONS]);
    expect(objectSse?.Condition?.StringEquals).toEqual({
      'aws:PrincipalAccount': ACCOUNT,
      'kms:ViaService': 's3.ap-southeast-2.amazonaws.com',
    });
    expect(objectSse?.Condition?.StringLike).toEqual({
      'kms:EncryptionContext:aws:s3:arn': [
        `arn:aws:s3:::blakpath-evidence/${ORG}/*`,
        `arn:aws:s3:::blakpath-quarantine/${ORG}/*`,
      ],
    });

    const granted = policy.Statement.filter((statement) =>
      statement.Sid.startsWith('BlakPath'),
    ).flatMap((statement) =>
      typeof statement.Action === 'string' ? [statement.Action] : [...statement.Action],
    );
    expect(granted).not.toContain('kms:*');
    expect(granted).not.toContain('kms:PutKeyPolicy');
    expect(granted).not.toContain('kms:ScheduleKeyDeletion');
  });

  it('pins BlakPathObjectSse to custom bucket ARNs and rejects wildcards or paths', () => {
    const policy = buildClientKeyPolicy({
      organisationId: ORG,
      workloadRoleArns: [ROLE],
      blakPathAccountId: ACCOUNT,
      adminRootArn: `arn:aws:iam::${ACCOUNT}:root`,
      s3BucketArns: [
        'arn:aws:s3:::prod-blakpath-evidence',
        'arn:aws:s3:::prod-blakpath-quarantine',
      ],
    });
    const objectSse = policy.Statement.find(
      (statement) => statement.Sid === 'BlakPathObjectSse',
    );
    expect(objectSse?.Condition?.StringLike).toEqual({
      'kms:EncryptionContext:aws:s3:arn': [
        `arn:aws:s3:::prod-blakpath-evidence/${ORG}/*`,
        `arn:aws:s3:::prod-blakpath-quarantine/${ORG}/*`,
      ],
    });

    for (const badArn of [
      'arn:aws:s3:::*',
      'arn:aws:s3:::blakpath-*',
      'arn:aws:s3:::blakpath-evidence/extra',
    ]) {
      expect(() =>
        buildClientKeyPolicy({
          organisationId: ORG,
          workloadRoleArns: [ROLE],
          blakPathAccountId: ACCOUNT,
          adminRootArn: `arn:aws:iam::${ACCOUNT}:root`,
          s3BucketArns: [badArn],
        }),
      ).toThrow(/Invalid S3 bucket ARN/);
    }
  });
});

describe('key templates', () => {
  const required = [
    'kms:GenerateDataKey',
    'kms:Decrypt',
    'kms:Encrypt',
    'kms:DescribeKey',
    'kms:EncryptionContext:org_id',
    'aws:PrincipalAccount',
    'BlakPathObjectSse',
    'kms:ViaService',
    'kms:EncryptionContext:aws:s3:arn',
  ];

  it('ships the same anchored conditions in CloudFormation and Terraform without aws:SourceAccount', () => {
    const files = [
      'infra/client-kms/cloudformation.yaml',
      'infra/client-kms/main.tf',
      'infra/aws/tenant-cmk/cloudformation.yaml',
      'infra/aws/tenant-cmk/main.tf',
    ];
    for (const file of files) {
      const text = readFileSync(file, 'utf8');
      for (const token of required) expect(text, file).toContain(token);
      expect(text, file).not.toContain('aws:SourceAccount');
      expect(text, file).not.toContain('arn:aws:s3:::*/');
    }
    expect(readFileSync('infra/client-kms/cloudformation.yaml', 'utf8')).toContain(
      'EnableKeyRotation: true',
    );
    expect(readFileSync('infra/client-kms/main.tf', 'utf8')).toContain(
      'enable_key_rotation',
    );
    expect(readFileSync('infra/aws/workload-roles.example.yaml', 'utf8')).toContain(
      'key_validation',
    );
    expect(readFileSync('infra/aws/workload-roles.example.yaml', 'utf8')).toContain(
      'kms:DescribeKey',
    );
  });
});
